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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

type experimentPlan struct {
	Raw        json.RawMessage
	Digest     string
	TotalRuns  int
	Components [][]controllerFile
}

func fixtureName(v any) bool { s, _ := v.(string); return fixtureID.MatchString(s) }
func fixtureItems(v any, low, high int) (int, bool) {
	items, ok := v.([]any)
	if !ok || len(items) < low || len(items) > high {
		return 0, false
	}
	for _, item := range items {
		obj, ok := objectFields(item, []string{"id", "config"}, nil)
		config, gotConfig := obj["config"].(map[string]any)
		if !ok || !fixtureName(obj["id"]) || !gotConfig || !plainConfig(config) {
			return 0, false
		}
	}
	return len(items), true
}
func validFixtureManifest(value any) bool {
	m, ok := objectFields(value, []string{"protocolVersion", "id", "version", "kind", "command", "trackedFiles"}, nil)
	if !ok || m["protocolVersion"] != float64(1) || !fixtureName(m["id"]) || !nonemptyString(m["version"]) || (m["kind"] != "executor" && m["kind"] != "analyzer") {
		return false
	}
	_, cmdOK := stringList(m["command"], 32)
	_, filesOK := stringList(m["trackedFiles"], 32)
	return cmdOK && filesOK
}
func fixtureRunCount(p map[string]any) (int, bool) {
	cases, caseOK := fixtureItems(p["cases"], 1, 32)
	variants, varOK := fixtureItems(p["variants"], 2, 2)
	if !caseOK || !varOK || p["schemaVersion"] != float64(1) || !fixtureName(p["name"]) || p["suite"] != "controller-fixture-v1" || !nonemptyString(p["executor"]) || !nonemptyString(p["analyzer"]) || !withinInt(p["blocks"], 1, 20) || !withinInt(p["seed"], 0, 4294967295) || !withinInt(p["componentTimeoutMs"], 100, 300000) {
		return 0, false
	}
	return cases * variants * int(p["blocks"].(float64)), true
}
func experimentComponent(value any) ([]controllerFile, bool) {
	obj, ok := objectFields(value, []string{"manifest", "manifestPath", "command", "files"}, nil)
	if !ok || !nonemptyString(obj["manifestPath"]) || !validFixtureManifest(obj["manifest"]) {
		return nil, false
	}
	// Freeze emits nonempty argv, even though older component schemas also accept empty string operands.
	if _, ok := stringList(obj["command"], 1<<20); !ok {
		return nil, false
	}
	rows, ok := obj["files"].([]any)
	if !ok || len(rows) == 0 {
		return nil, false
	}
	files := make([]controllerFile, 0, len(rows))
	for _, row := range rows {
		f, ok := objectFields(row, []string{"path", "sha256"}, nil)
		path, _ := f["path"].(string)
		digest, _ := f["sha256"].(string)
		if !ok || path == "" || !digestPattern.MatchString(digest) {
			return nil, false
		}
		files = append(files, controllerFile{path, digest})
	}
	return files, true
}

func parseExperimentPlan(raw json.RawMessage, version string) (experimentPlan, bool, submitReply) {
	var zero experimentPlan
	var value any
	if escapedSurrogate.Match(raw) || json.Unmarshal(raw, &value) != nil {
		return zero, false, submitReply{}
	}
	top, ok := objectFields(value, []string{"schemaVersion", "toolVersion", "scope", "plan", "executor", "analyzer", "digest"}, nil)
	digest, _ := top["digest"].(string)
	if !ok || top["schemaVersion"] != float64(1) || top["toolVersion"] != version || top["scope"] != "controller-fixture" || !digestPattern.MatchString(digest) {
		return zero, false, submitReply{}
	}
	p, ok := objectFields(top["plan"], []string{"schemaVersion", "name", "suite", "executor", "analyzer", "cases", "variants", "blocks", "seed", "componentTimeoutMs"}, nil)
	runs, valid := fixtureRunCount(p)
	if !ok || !valid {
		return zero, false, submitReply{}
	}
	executor, ok := experimentComponent(top["executor"])
	analyzer, otherOK := experimentComponent(top["analyzer"])
	if !ok || !otherOK {
		return zero, false, submitReply{}
	}
	delete(top, "digest")
	canonical, err := jsJSON(top)
	if err != nil {
		return zero, false, submitReply{}
	}
	if fixtureDigest(canonical) != digest {
		return zero, true, submitError("PLAN_DIGEST_MISMATCH", "Frozen plan was modified", 5)
	}
	return experimentPlan{raw, digest, runs, [][]controllerFile{executor, analyzer}}, true, submitReply{}
}

// Historical v1 plans can contain arbitrary JSON keys and JS string code
// units. Use their original schema and canonical digest implementation when
// needed. The validator reads stdin only; all dispatch and file checks remain
// in this process and the normalized bytes are the bytes frozen at submission.
func checkedExperimentPlan(raw json.RawMessage, version, dist string) (experimentPlan, bool, submitReply) {
	return inspectExperimentPlan(raw, version, dist, false)
}

// The public file path enforces its schema; the programmatic SDK historically
// checks the signed content and tracked files before reserving an experiment.
func inspectExperimentPlan(raw json.RawMessage, version, dist string, sdk bool) (experimentPlan, bool, submitReply) {
	if p, handled, issue := parseExperimentPlan(raw, version); handled {
		return p, true, issue
	}
	var zero experimentPlan
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	mode := "--check-v1-fixture"
	if sdk {
		mode = "--check-sdk-fixture"
	}
	cmd := exec.Command(node, filepath.Join(dist, "plans.js"), mode, strconv.Itoa(len(raw)))
	cmd.Stdin = bytes.NewReader(raw)
	result, err := cmd.Output()
	if err != nil || len(result) > max(16<<20, len(raw)+65536) {
		return zero, false, submitReply{}
	}
	var reply struct {
		Plan  json.RawMessage
		Code  string
		Error *workflowFault
	}
	if json.Unmarshal(result, &reply) != nil {
		return zero, false, submitReply{}
	}
	if reply.Error != nil {
		return zero, true, submitError(reply.Error.Code, reply.Error.Message, reply.Error.ExitCode)
	}
	if reply.Code == "PLAN_DIGEST_MISMATCH" {
		return zero, true, submitError(reply.Code, "Frozen plan was modified", 5)
	}
	var doc frozenExperiment
	if len(reply.Plan) == 0 || json.Unmarshal(reply.Plan, &doc) != nil || (!sdk && doc.Version != version) || !digestPattern.MatchString(doc.Digest) {
		return zero, false, submitReply{}
	}
	return experimentPlan{reply.Plan, doc.Digest, doc.Plan.Blocks * len(doc.Plan.Cases) * len(doc.Plan.Variants), [][]controllerFile{doc.Executor.Files, doc.Analyzer.Files}}, true, submitReply{}
}

func (p experimentPlan) verifyFiles() submitReply {
	if err := verifyFixtureFiles(context.Background(), p.Components); err != nil {
		fault := commandFault(err)
		return submitError(fault.Code, fault.Message, fault.ExitCode)
	}
	return submitReply{}
}
