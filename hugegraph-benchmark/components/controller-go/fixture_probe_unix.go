// Licensed to the Apache Software Foundation (ASF) under one or more
// contributor license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright ownership.
// The ASF licenses this file to You under the Apache License, Version 2.0
// (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
// http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Probe a trusted component exactly once. Its guardian owns the process group
// and returns bounded stdout without creating experiment state or evidence files.
func probeFixtureCapability(ctx context.Context, dist string, schemas map[string]json.RawMessage, c fixtureComponent, timeout int, node string) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, checkpointFault("CANCELLED", "Cancellation requested", 6)
	}
	plan := processPlan{Command: append(slices.Clone(c.Command), "--describe"), Cwd: filepath.Dir(c.Path), TimeoutMs: int64(timeout), TerminateGraceMs: 250, MaxLogBytes: 1 << 20}
	raw, err := jsJSON(plan)
	if err != nil {
		return nil, err
	}
	result, err := guardedComponent(ctx, "__capability-probe", c.Path, raw)
	if err != nil {
		return nil, err
	}
	if err = fixtureProcessError(result.Error, timeout); err != nil {
		var f *processError
		if errors.As(err, &f) {
			status := 6
			if f.Code == "COMPONENT_START_FAILED" {
				status = 3
			}
			return nil, checkpointFault(f.Code, f.Message, status)
		}
		return nil, err
	}
	var cap json.RawMessage
	err = errProtocolCompatibility
	if json.Valid(result.Captured) && utf8.Valid(result.Captured) && !escapedSurrogate.Match(result.Captured) {
		cap, err = normalizeConfig(schemas, "capabilities", result.Captured)
	}
	if err != nil {
		// The original reader formats invalid JSON and Zod diagnostics; only
		// replay the captured reply, never invoke the executable a second time.
		body, _ := jsJSON(map[string]any{"manifest": c.Manifest, "text": string(result.Captured)})
		if node == "" {
			node = os.Getenv("HGBENCH_NODE")
		}
		if node == "" {
			node = "node"
		}
		err = nodeProgramValue(ctx, node, "capability", []string{filepath.Join(dist, "components.js"), "--read-capability"}, bytes.NewReader(body), &cap)
		return cap, err
	}
	var identity struct{ ID, Version, Kind string }
	if err = json.Unmarshal(cap, &identity); err != nil {
		return nil, err
	}
	if identity.ID != c.Manifest.ID || identity.Version != c.Manifest.Version || identity.Kind != c.Manifest.Kind {
		return nil, checkpointFault("INVALID_CAPABILITIES", "Error: Manifest/capability identity mismatch", 3)
	}
	return cap, nil
}

func doctorNodeVersion(ctx context.Context) string {
	if v := fixtureNodeVersion(ctx); v != "" {
		return v
	}
	program := os.Getenv("HGBENCH_NODE")
	if program == "" {
		program = "node"
	}
	probe, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	value, _, err := adapterOutput(probe, program, []string{"-p", "process.version"}, 256, syscall.SIGTERM)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(value))
}

func fixtureProbeCommand(ctx context.Context, call *componentCall, dist, version string, pretty bool) (int, bool) {
	schemas := installedConfigContracts(dist)
	if call.Path == "components describe" {
		ref := call.Args[0]
		path, err := fixtureCLIPath(ref, ".", fixtureBuiltins(dist))
		var component fixtureComponent
		if err == nil {
			component, err = resolveFixtureComponent(ctx, path)
		}
		if errors.Is(err, errProtocolCompatibility) {
			var data json.RawMessage
			err = boundedNodeValue(ctx, "", "component description", []string{filepath.Join(dist, "plans.js"), "--describe-v1-component", call.Args[0]}, nil, &data, 64<<20)
			if err == nil {
				return output("components.describe", data, pretty), true
			}
		}
		if err != nil {
			return commandOutcome(err), true
		}
		cap, err := probeFixtureCapability(ctx, dist, schemas, component, 5000, "")
		if err != nil {
			return commandOutcome(err), true
		}
		return output("components.describe", orderedObjectJSON(map[string]any{"component": component, "capabilities": cap}, "component capabilities"), pretty), true
	}
	var path string
	for _, opt := range call.Options {
		if opt[0] == "--plan" {
			path, _ = opt[1].(string)
		}
	}
	var raw json.RawMessage
	if path != "" {
		var err error
		raw, err = publicPlanFile(path)
		if err != nil {
			return publicPlanReadError(err)
		}
	}
	observed := doctorNodeVersion(ctx)
	if observed == "" {
		return 0, false
	}
	type check struct {
		Name         string          `json:"name"`
		Observed     string          `json:"observed,omitempty"`
		Status       string          `json:"status"`
		Capabilities json.RawMessage `json:"capabilities,omitempty"`
	}
	checks := []check{{Name: "node", Observed: observed, Status: "pass"}, {Name: "platform", Observed: runtime.GOOS, Status: "pass"}}
	if path != "" {
		plan, ok, issue := checkedExperimentPlan(raw, version, dist)
		if !ok {
			return 0, false
		}
		if issue.Error == nil {
			issue = plan.verifyFiles()
		}
		if issue.Error != nil {
			return commandError(issue.Error.Code, issue.Error.Message, issue.ExitCode), true
		}
		var frozen frozenExperiment
		if err := json.Unmarshal(plan.Raw, &frozen); err != nil {
			return commandOutcome(err), true
		}
		for _, component := range []fixtureComponent{frozen.Executor, frozen.Analyzer} {
			cap, err := probeFixtureCapability(ctx, dist, schemas, component, 5000, "")
			if err != nil {
				return commandOutcome(err), true
			}
			checks = append(checks, check{Name: component.Manifest.ID, Status: "pass", Capabilities: cap})
		}
	}
	return output("doctor", map[string]any{"checks": checks, "scope": "controller-fixture"}, pretty), true
}

func fixtureCapabilitySDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var req struct {
		Component fixtureComponent
		Timeout   int
		Node      string
	}
	if in.Decode(&req) != nil || len(req.Component.Command) == 0 || req.Timeout < 100 || req.Timeout > 7*24*60*60*1000 {
		return commandError("INTERNAL_ERROR", "Invalid capability request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	data, err := probeFixtureCapability(ctx, dist, installedConfigContracts(dist), req.Component, req.Timeout, req.Node)
	if err != nil {
		return commandOutcome(err)
	}
	return output("components.describe", data, false)
}
