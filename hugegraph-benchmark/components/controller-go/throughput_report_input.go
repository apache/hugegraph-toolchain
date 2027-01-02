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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"unicode/utf8"
)

// These are the captured JSON.parse values. The SHA binds the exact plan bytes
// read here, including whitespace, before any stage or output is inspected.
type throughputReportInput struct {
	State json.RawMessage `json:"state"`
	Plan  json.RawMessage `json:"plan"`
	Title string          `json:"title"`
}

type reportInputProblem struct {
	Message string         `json:"message,omitempty"`
	File    *artifactFault `json:"file,omitempty"`
}

func (e *reportInputProblem) Error() string {
	if e.File != nil {
		return loaderFileDiagnostic(e.File)
	}
	return "Error: " + e.Message
}

func reportInputFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		return raw, nil
	}
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Op == "open" && filesystemCode(pe.Err) != "UNKNOWN" {
		return nil, &reportInputProblem{File: artifactIO("open", path, pe.Err)}
	}
	return nil, errProtocolCompatibility
}

func reportInputJSON(raw []byte) (json.RawMessage, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, errProtocolCompatibility
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return replayJSONValue(dec, raw, 0)
}

// encoding/json matches struct fields case-insensitively. Pick the JS property
// names explicitly when reading archive objects; preserve the original object
// and its extensions separately for report.json.
func decodeReportFields(raw json.RawMessage, names string, dst any) error {
	obj, err := readGraphState(raw)
	if err != nil {
		return errProtocolCompatibility
	}
	selected := newGraphState()
	for _, k := range strings.Fields(names) {
		if i, ok := obj.indices[k]; ok {
			selected.fields = append(selected.fields, obj.fields[i])
		}
	}
	return json.Unmarshal(selected.wire(), dst)
}

func reportInputString(v json.RawMessage) string {
	var s string
	_ = json.Unmarshal(v, &s)
	return s
}

// Inputs have already undergone JSON.parse/stringify normalization. Structural
// equality is independent of object order, as is the v0.2 valueDigest. Only the
// rare isolated UTF-16 case needs JS when the normalized bytes differ.
func reportInputEqual(a, b json.RawMessage) (bool, error) {
	if len(a) == 0 || len(b) == 0 {
		return false, errProtocolCompatibility
	}
	if bytes.Equal(a, b) {
		return true, nil
	}
	if unpairedJSONSurrogate(a) || unpairedJSONSurrogate(b) {
		return false, errProtocolCompatibility
	}
	var l, r any
	if json.Unmarshal(a, &l) != nil || json.Unmarshal(b, &r) != nil {
		return false, errProtocolCompatibility
	}
	return reflect.DeepEqual(l, r), nil
}

func readThroughputReportInput(dir string) (throughputReportInput, error) {
	var in throughputReportInput
	stateRaw, err := reportInputFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return in, err
	}
	if in.State, err = reportInputJSON(stateRaw); err != nil {
		return in, err
	}
	var state map[string]json.RawMessage
	if json.Unmarshal(in.State, &state) != nil || state == nil {
		return in, errProtocolCompatibility
	}
	track := reportInputString(state["track"])
	if (track != "http" && track != "graph") || (reportInputString(state["version"]) != "0.2.0" && reportInputString(state["version"]) != throughputVersion) || reportInputString(state["kind"]) != track+"-throughput-run" {
		return in, &reportInputProblem{Message: "Not an HTTP throughput v0.2 attempt"}
	}
	planRaw, err := reportInputFile(filepath.Join(dir, "plan.json"))
	if err != nil {
		return in, err
	}
	sum := sha256.Sum256(planRaw)
	if reportInputString(state["planSha256"]) != hex.EncodeToString(sum[:]) {
		return in, &reportInputProblem{Message: "Frozen plan digest changed"}
	}
	if in.Plan, err = reportInputJSON(planRaw); err != nil {
		return in, err
	}
	var plan map[string]json.RawMessage
	if json.Unmarshal(in.Plan, &plan) != nil {
		return in, errProtocolCompatibility
	}
	var profile map[string]json.RawMessage
	if json.Unmarshal(plan["profile"], &profile) != nil || profile == nil {
		return in, errProtocolCompatibility
	}
	var dataset map[string]json.RawMessage
	if raw := profile["graph"]; len(raw) > 0 && string(raw) != "null" {
		var g map[string]json.RawMessage
		if json.Unmarshal(raw, &g) != nil || json.Unmarshal(g["dataset"], &dataset) != nil || dataset == nil {
			return in, errProtocolCompatibility
		}
	}
	in.Title = "HTTP"
	if track == "http" {
		source := reportInputString(viewObject(profile).child("benchmark")["traversalSource"])
		if source != reportInputString(viewObject(plan).child("suite")["traversalSource"]) || (source != "" && !validHTTPSource(source)) {
			return in, &reportInputProblem{Message: "Frozen HTTP traversal source mismatch"}
		}
		if source != "" {
			in.Title += " · " + source
		}
	}
	fields := []string{"version", "track", "preset", "cases", "settings", "suite", "encoding"}
	if track == "graph" {
		scale := string(dataset["scaleFactor"])
		if scale != "1" && scale != "10" && scale != "100" {
			return in, &reportInputProblem{Message: "Unknown graph dataset scale"}
		}
		in.Title = "图查询 SF" + scale
		fields = append(fields, "graph", "parameterPools")
	}
	var init any
	if data := plan["targetInitialization"]; len(data) > 0 {
		_ = json.Unmarshal(data, &init)
	}
	if jsTruthy(init) {
		fields = append(fields, "targetInitialization")
	}
	for _, k := range fields {
		same, err := reportInputEqual(state[k], plan[k])
		if err != nil {
			return in, err
		}
		if !same {
			return in, &reportInputProblem{Message: "State/plan mismatch: " + k}
		}
	}
	return in, nil
}

func throughputReportInputSDK(r io.Reader, w io.Writer) error {
	var req struct{ Directory string }
	if err := json.NewDecoder(r).Decode(&req); err != nil {
		return err
	}
	in, err := readThroughputReportInput(req.Directory)
	out := json.NewEncoder(w)
	out.SetEscapeHTML(false)
	var p *reportInputProblem
	switch {
	case err == nil:
		return out.Encode(map[string]any{"input": in})
	case errors.As(err, &p):
		return out.Encode(map[string]any{"error": p})
	case errors.Is(err, errProtocolCompatibility):
		return out.Encode(map[string]bool{"compatible": false})
	default:
		return err
	}
}
