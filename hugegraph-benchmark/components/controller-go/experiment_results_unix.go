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
	"encoding/json"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// Keep the v1 evidence contract: read each listed file and verify its digest
// before exposing either the scorecard or the location of the offline report.
func experimentEvidence(dir string) (map[string]any, *processError, bool) {
	var data map[string]any
	if readBoundedJSON(filepath.Join(dir, "evidence.json"), 8<<20, &data) != nil {
		return nil, nil, false
	}
	_, ok := objectFields(data, []string{"schemaVersion", "experimentId", "files"}, nil)
	_, idOK := data["experimentId"].(string)
	files, listOK := data["files"].([]any)
	if !ok || data["schemaVersion"] != float64(1) || !idOK || !listOK {
		return nil, nil, false
	}
	for _, entry := range files {
		f, ok := objectFields(entry, []string{"path", "sha256", "bytes"}, nil)
		p, pathOK := f["path"].(string)
		sum, sumOK := f["sha256"].(string)
		_, sizeOK := f["bytes"].(float64)
		if !ok || !pathOK || !sumOK || !sizeOK {
			return nil, nil, false
		}
		full := fromDir(dir, p)
		if !strings.HasPrefix(full, dir+string(filepath.Separator)) {
			return nil, &processError{"EVIDENCE_CHANGED", "Evidence integrity check failed: " + p}, true
		}
		actual, _, err := fileDigest(full)
		if err != nil {
			return nil, nil, false
		}
		if actual != sum {
			return nil, &processError{"EVIDENCE_CHANGED", "Evidence integrity check failed: " + p}, true
		}
	}
	return data, nil, true
}

func analysisCard(raw json.RawMessage) (map[string]any, bool) {
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil {
		return nil, false
	}
	_, ok := objectFields(result, []string{"protocolVersion", "kind", "scope", "experimentId", "planDigest", "verdict", "summary", "reportHtml"}, nil)
	digest, _ := result["planDigest"].(string)
	html, _ := result["reportHtml"].(string)
	if !ok || result["protocolVersion"] != float64(1) || result["kind"] != "analysis" || result["scope"] != "controller-fixture" || !fixtureName(result["experimentId"]) || !digestPattern.MatchString(digest) ||
		(result["verdict"] != "descriptive-only" && result["verdict"] != "correctness-failed") || html == "" || len(utf16.Encode([]rune(html))) > 4<<20 {
		return nil, false
	}
	// Keep the original JSON representation of user-defined summary data,
	// including escaped UTF-16 code units in historic analyzer output.
	var payload struct{ Summary json.RawMessage }
	if json.Unmarshal(raw, &payload) != nil {
		return nil, false
	}
	result["summary"] = payload.Summary
	return result, true
}
func experimentResultCommand(call *componentCall, pretty bool) (int, bool) {
	switch call.Path {
	case "results show", "artifacts list", "report":
	default:
		return 0, false
	}
	var id, detail string
	for _, opt := range call.Options {
		if opt[0] == "--experiment" {
			id = opt[1].(string)
		} else if opt[0] == "--detail" {
			detail = opt[1].(string)
		}
	}
	if !experimentID.MatchString(id) {
		return usageError("INVALID_EXPERIMENT_ID", "Invalid experiment ID"), true
	}
	root, err := filepath.Abs(call.Root)
	if err != nil {
		return 0, false
	}
	dir := filepath.Join(root, "experiments", id)
	if call.Path != "artifacts list" {
		state, ok := experimentSnapshot(root, id)
		if !ok {
			return 0, false
		}
		if state["state"] != "completed" {
			return writeCommandError("RESULT_NOT_READY", "Experiment is "+state["state"].(string), 4, state["terminal"] != true), true
		}
	}
	manifest, issue, ok := experimentEvidence(dir)
	if !ok {
		return 0, false
	}
	if issue != nil {
		return commandError(issue.Code, issue.Message, 6), true
	}
	if call.Path == "artifacts list" {
		return output("artifacts.list", manifest, pretty), true
	}
	var raw json.RawMessage
	if readBoundedJSON(filepath.Join(dir, "analysis", "result.json"), 8<<20, &raw) != nil {
		return 0, false
	}
	result, ok := analysisCard(raw)
	if !ok {
		return 0, false
	}
	file := filepath.Join(dir, "report.html")
	if call.Path == "report" {
		return output("report", map[string]string{"path": file}, pretty), true
	}
	if detail == "full" {
		delete(result, "reportHtml")
		return output("results.show", result, pretty), true
	}
	out := map[string]any{"reportPath": file, "fullResult": []string{"hgbench", "--root", root, "results", "show", "--experiment", id, "--detail", "full"}}
	for _, k := range []string{"experimentId", "scope", "verdict", "planDigest"} {
		out[k] = result[k]
	}
	return output("results.show", out, pretty), true
}
