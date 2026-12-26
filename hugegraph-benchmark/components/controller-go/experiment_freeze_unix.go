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
	"os/signal"
	"path/filepath"
	"syscall"
)

type fixtureItem struct {
	ID     string          `json:"id"`
	Config json.RawMessage `json:"config"`
}
type fixturePlan struct {
	SchemaVersion int           `json:"schemaVersion"`
	Name          string        `json:"name"`
	Suite         string        `json:"suite"`
	Executor      string        `json:"executor"`
	Analyzer      string        `json:"analyzer"`
	Cases         []fixtureItem `json:"cases"`
	Variants      []fixtureItem `json:"variants"`
	Blocks        int           `json:"blocks"`
	Seed          uint32        `json:"seed"`
	Timeout       int           `json:"componentTimeoutMs"`
}
type fixtureManifest struct {
	ProtocolVersion int      `json:"protocolVersion"`
	ID              string   `json:"id"`
	Version         string   `json:"version"`
	Kind            string   `json:"kind"`
	Command         []string `json:"command"`
	Tracked         []string `json:"trackedFiles"`
}
type fixtureComponent struct {
	Manifest fixtureManifest  `json:"manifest"`
	Path     string           `json:"manifestPath"`
	Command  []string         `json:"command"`
	Files    []controllerFile `json:"files"`
}
type frozenExperiment struct {
	SchemaVersion int              `json:"schemaVersion"`
	Version       string           `json:"toolVersion"`
	Scope         string           `json:"scope"`
	Plan          fixturePlan      `json:"plan"`
	Executor      fixtureComponent `json:"executor"`
	Analyzer      fixtureComponent `json:"analyzer"`
	Digest        string           `json:"digest,omitempty"`
}

func fixtureBuiltins(dist string) map[string]string {
	dir := filepath.Join(filepath.Dir(dist), "components")
	return map[string]string{"builtin:fixture": filepath.Join(dir, "fixture", "component.json"),
		"builtin:descriptive": filepath.Join(dir, "descriptive", "component.json")}
}

func experimentPlanCommand(call *componentCall, dist, version string, pretty bool) (int, bool) {
	if call.Path == "doctor" || call.Path == "components describe" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return fixtureProbeCommand(ctx, call, dist, version, pretty)
	}
	if call.Path == "components list" {
		return output("components.list", fixtureBuiltins(dist), pretty), true
	}
	if call.Path != "plan" {
		return 0, false
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	doc, err := readFixturePlan(ctx, dist, version, call.Args[0], func(step planSourceStep, dest any) error {
		return readFixtureFact(ctx, dist, step, dest)
	})
	if err != nil {
		return commandOutcome(err), true
	}
	var out string
	dry := false
	for _, opt := range call.Options {
		if opt[0] == "--out" {
			out = opt[1].(string)
		}
		if opt[0] == "--dry-run" {
			dry = true
		}
	}
	var saved *string
	if out != "" && !dry {
		path, err := filepath.Abs(out)
		if err != nil {
			return 0, false
		}
		compact, err := jsJSON(doc.Frozen)
		if err != nil {
			return 0, false
		}
		var body bytes.Buffer
		if json.Indent(&body, compact, "", "  ") != nil {
			return 0, false
		}
		body.WriteByte('\n')
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return 0, false
		}
		if err = syncBytes(path, body.Bytes()); err != nil {
			return commandError("INTERNAL_ERROR", err.Error(), 6), true
		}
		saved = &path
	}
	data := map[string]any{"executed": false, "resolvedPlan": doc.Frozen, "digest": doc.Digest, "scope": "controller-fixture", "totalRuns": doc.TotalRuns, "componentTimeoutMs": doc.Timeout, "outputPath": saved}
	// The public envelope has one field order for both native and legacy plan inputs.
	return output("plan", orderedObjectJSON(data, "digest scope totalRuns componentTimeoutMs outputPath resolvedPlan executed"), pretty), true
}

func readFixturePlan(ctx context.Context, dist, version, file string, source planSource) (*compiledFixture, error) {
	raw, err := configFile(file, 8<<20)
	if err == nil {
		raw, err = normalizeConfigFile(installedConfigContracts(dist), "plan", raw, file)
	}
	if errors.Is(err, errProtocolCompatibility) {
		path, _ := jsJSON(file)
		err = source(planSourceStep{Action: "read-plan", Value: path}, &raw)
	}
	if err != nil {
		return nil, err
	}
	absolute, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(absolute)
	aliases := fixtureBuiltins(dist)
	return compileFixture(ctx, raw, version, func(ref json.RawMessage) (json.RawMessage, error) {
		var name string
		if !unpairedJSONSurrogate(ref) && json.Unmarshal(ref, &name) == nil {
			path, err := fixtureCLIPath(name, base, aliases)
			if err == nil {
				return jsJSON(path)
			}
			if !errors.Is(err, errProtocolCompatibility) {
				return nil, err
			}
		}
		var path json.RawMessage
		value := orderedObjectJSON(map[string]any{"ref": ref, "base": base}, "ref base")
		err := source(planSourceStep{Action: "cli-path", Value: value}, &path)
		return path, err
	}, source)
}
