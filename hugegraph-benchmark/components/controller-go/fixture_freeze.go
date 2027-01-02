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
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Commands read their local alias catalog. The SDK owns its mutable alias
// object and can instead supply the selected path over its existing pipe.
func fixtureCLIPath(ref, base string, aliases map[string]string) (string, error) {
	if objectPrototypeName(ref) {
		return "", errProtocolCompatibility
	}
	if path, ok := aliases[ref]; ok {
		return path, nil
	}
	if filepath.IsAbs(ref) {
		return filepath.Clean(ref), nil
	}
	return filepath.Abs(filepath.Join(base, ref))
}

type compiledFixture struct {
	Frozen             json.RawMessage
	Digest             string
	TotalRuns, Timeout int
}

// The input has already passed the published schema. Keep its JS property
// order and original UTF-16 spellings in the frozen document.
func compileFixture(ctx context.Context, plan json.RawMessage, version string,
	selectPath func(json.RawMessage) (json.RawMessage, error), source planSource) (*compiledFixture, error) {
	var view struct {
		Executor, Analyzer         json.RawMessage
		Cases, Variants            []struct{ ID string }
		Blocks, ComponentTimeoutMs int
	}
	if err := json.Unmarshal(plan, &view); err != nil {
		return nil, err
	}
	for _, field := range []struct {
		name  string
		items []struct{ ID string }
	}{{"cases", view.Cases}, {"variants", view.Variants}} {
		seen := map[string]bool{}
		for _, item := range field.items {
			if seen[item.ID] {
				return nil, invalidConfig("DUPLICATE_ID", field.name+" must have unique IDs")
			}
			seen[item.ID] = true
		}
	}
	doc := newGraphState()
	doc.set("schemaVersion", 1)
	doc.set("toolVersion", version)
	doc.set("scope", "controller-fixture")
	doc.set("plan", plan)
	kindsOK := true
	for _, role := range []struct {
		name string
		ref  json.RawMessage
	}{{"executor", view.Executor}, {"analyzer", view.Analyzer}} {
		path, err := selectPath(role.ref)
		if err != nil {
			return nil, err
		}
		component, err := nativeFixtureDocument(ctx, path)
		if errors.Is(err, errProtocolCompatibility) {
			err = source(planSourceStep{Action: "component", Value: path}, &component)
		}
		if err != nil {
			return nil, err
		}
		var c struct{ Manifest struct{ Kind string } }
		if err = json.Unmarshal(component, &c); err != nil {
			return nil, err
		}
		kindsOK = kindsOK && c.Manifest.Kind == role.name
		doc.set(role.name, component)
	}
	if !kindsOK {
		return nil, invalidConfig("COMPONENT_KIND_MISMATCH", "Executor/analyzer manifest kind does not match its role")
	}
	digest, err := sourceValueDigest(doc.wire(), source)
	if err != nil {
		return nil, err
	}
	doc.set("digest", digest)
	return &compiledFixture{doc.wire(), digest, view.Blocks * len(view.Cases) * len(view.Variants), view.ComponentTimeoutMs}, nil
}

func readFixtureFact(ctx context.Context, dist string, step planSourceStep, dest any) error {
	body, err := jsJSON(step)
	if err != nil {
		return err
	}
	var reply struct{ Value json.RawMessage }
	err = boundedNodeValue(ctx, "", "fixture plan", []string{filepath.Join(dist, "plans.js"), "--fixture-fact"}, bytes.NewReader(body), &reply, 64<<20)
	if err != nil {
		return err
	}
	return json.Unmarshal(reply.Value, dest)
}

func freezeFixtureSDK() int {
	ctx, stop, read := workflowFrames(json.NewDecoder(os.Stdin))
	defer stop()
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	var req struct {
		Plan    json.RawMessage
		Version string
	}
	if err := read(&req); err != nil || len(req.Plan) == 0 || req.Version == "" {
		return 1
	}
	source := func(step planSourceStep, dest any) error {
		_, err := exchangeWorkflowFact(out.Encode, read, step, dest)
		return err
	}
	result, err := compileFixture(ctx, req.Plan, req.Version, func(ref json.RawMessage) (json.RawMessage, error) {
		var path json.RawMessage
		err := source(planSourceStep{Action: "path", Value: ref}, &path)
		return path, err
	}, source)
	var f presetFileError
	if errors.As(err, &f) {
		raw, _ := jsJSON(f.fault)
		err = source(planSourceStep{Action: "file-error", Value: raw}, &struct{}{})
		if err == nil {
			err = errors.New("Missing filesystem diagnostic")
		}
	}
	if err != nil {
		return writeSDKResult(out, nil, err)
	}
	return writeSDKResult(out, result.Frozen, nil)
}
