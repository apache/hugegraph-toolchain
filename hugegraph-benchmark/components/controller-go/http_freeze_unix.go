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
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// The v1 task pins the actual Node executable used by its measurement engine.
// npm supplies process.execPath directly. For a native CLI invocation resolve
// the stock runtime; an operator's script adapter owns its existing interface.
func stockWorkflowProgram() (string, bool) {
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	program, err := exec.LookPath(node)
	if err != nil {
		return "", false
	}
	program, err = filepath.EvalSymlinks(program)
	if err != nil {
		return "", false
	}
	f, err := os.Open(program)
	if err != nil {
		return "", false
	}
	var head [2]byte
	n, err := f.Read(head[:])
	f.Close()
	if err != nil || n != 2 || bytes.Equal(head[:], []byte("#!")) {
		return "", false
	}
	return program, true
}

func httpWorkflowNode(ctx context.Context) (string, bool) {
	program, ok := stockWorkflowProgram()
	if !ok {
		return "", false
	}
	if node := os.Getenv("HGBENCH_NODE"); os.Getenv("HGBENCH_LAUNCHER_NODE_VERSION") != "" && filepath.IsAbs(node) {
		return node, true
	}
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	raw, _, err := adapterOutput(ctx, program, []string{"-p", "process.execPath"}, 65536, syscall.SIGTERM)
	path := strings.TrimSuffix(string(raw), "\n")
	if err != nil || !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
		return "", false
	}
	return path, true
}

func freezeHTTPInput(ctx context.Context, dist, file, dir, node string, input *inspectedConfig, inPlace bool, timeout, grace int) httpPrepareReply {
	if escapedSurrogate.Match(input.Profile) {
		return httpPrepareReply{}
	}
	p := input.config
	if p.SchemaVersion == 0 && json.Unmarshal(input.Profile, &p) != nil {
		return httpPrepareReply{}
	}
	req := httpPrepareRequest{File: file, Directory: dir, Node: node, Profile: input.Profile, TimeoutMs: timeout, TerminateGraceMs: grace, InPlace: inPlace}
	if input.Suite != nil {
		req.SuiteFiles = input.Suite.Files
		req.BundleSHA = input.Suite.SHA
	}
	if !inPlace {
		req.TimeoutMs = int(p.cost().timing().DeadlineMs + 60000)
		req.TerminateGraceMs = 5000
	}
	if p.SchemaVersion == 2 {
		if !inPlace {
			var e struct{ HostIdentityGate bool }
			if json.Unmarshal(p.Executor, &e) != nil {
				return httpPrepareReply{}
			}
			if e.HostIdentityGate {
				req.TimeoutMs += 20000 * int(p.cost().timing().Sessions)
			}
		}
		req.InspectGo = true
	} else if p.SchemaVersion != 1 {
		return httpPrepareReply{}
	}
	return prepareHTTPSnapshot(ctx, dist, req, nil)
}

func completeHTTPPreparation(ctx context.Context, dist string, r httpPrepareReply, inPlace bool) (*httpPrepared, error) {
	switch {
	case r.Error != nil:
		return nil, r.Error
	case r.File != nil:
		return nil, errors.New(loaderFileDiagnostic(r.File))
	case r.Message != "":
		return nil, errors.New(r.Message)
	case r.Data == nil:
		return nil, errors.New("Invalid HTTP preparation response")
	}
	if r.Task != nil {
		// Only the final plan needs the legacy schema or OS diagnostic. The
		// snapshot already exists and cannot be reserved or written a second time.
		out, err := httpRunComponent(ctx, dist, "--finish-snapshot", map[string]any{"directory": r.Data.Directory, "task": r.Task, "inPlace": inPlace, "expected": r.Expected})
		if err != nil {
			return nil, err
		}
		r.Data.Frozen = out["frozen"]
		var id struct{ Digest string }
		if json.Unmarshal(r.Data.Frozen, &id) != nil || !digestPattern.MatchString(id.Digest) {
			return nil, errors.New("Invalid completed HTTP plan")
		}
		r.Data.PlanDigest = id.Digest
	}
	return r.Data, nil
}

func nativeHTTPPlan(ctx context.Context, dist, file, out string, contracts map[string]json.RawMessage) (*httpPrepared, int, bool) {
	input, err := inspectConfig(dist, contracts, file, false)
	if errors.Is(err, errProtocolCompatibility) {
		return nil, 0, false
	}
	if err != nil {
		_, problem := completeHTTPPreparation(ctx, dist, prepareProblem(err), false)
		return nil, commandOutcome(problem), true
	}
	node := ""
	if input.config.SchemaVersion != 2 {
		var ok bool
		node, ok = httpWorkflowNode(ctx)
		if !ok {
			return nil, 0, false
		}
	}
	if ctx.Err() != nil {
		return nil, commandError("INTERNAL_ERROR", "HTTP plan interrupted during preparation", 6), true
	}
	r := freezeHTTPInput(ctx, dist, file, out, node, input, false, 0, 0)
	if !r.Handled {
		return nil, 0, false
	}
	prepared, err := completeHTTPPreparation(ctx, dist, r, false)
	return prepared, commandOutcome(err), true
}

func freezeHTTPRun(ctx context.Context, dist string, r httpRunReceipt, input json.RawMessage) (json.RawMessage, error) {
	var bound inspectedConfig
	if json.Unmarshal(input, &bound) == nil {
		node, ok := "", r.Engine == "go-http-v1"
		if !ok {
			node, ok = httpWorkflowNode(ctx)
		}
		if ok {
			reply := freezeHTTPInput(ctx, dist, r.ProfileFile, r.RawDirectory, node, &bound, true, int(r.MaxExecutionMs-r.CleanupReserveMs), int(r.CleanupReserveMs))
			if reply.Handled {
				prepared, err := completeHTTPPreparation(ctx, dist, reply, true)
				if err != nil {
					return nil, err
				}
				return prepared.Frozen, nil
			}
		}
	}
	if ctx.Err() != nil {
		return nil, errors.New("HTTP run interrupted during preparation")
	}
	legacy, err := httpRunComponent(ctx, dist, "--freeze", map[string]any{"input": input, "file": r.ProfileFile, "directory": r.RawDirectory, "timeoutMs": r.MaxExecutionMs - r.CleanupReserveMs, "terminateGraceMs": r.CleanupReserveMs})
	return legacy["frozen"], err
}
