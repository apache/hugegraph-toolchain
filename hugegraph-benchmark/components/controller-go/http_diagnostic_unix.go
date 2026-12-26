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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

type httpDiagnostic struct {
	Route, Input, Out string
	Options           map[string]any
}
type diagnosticSpec struct {
	schema, component, invalid string
	bare                       bool
}

var httpDiagnostics = map[string]diagnosticSpec{
	"http calibration acceptance":       {"acceptance", "engineering-acceptance.mjs", "Unexpected engineering acceptance response", false},
	"http calibration known-regression": {"known-regression", "known-regression-evidence.mjs", "Unexpected known-regression evidence response", false},
	"http calibration driver-headroom":  {"driver-headroom", "headroom-evidence.mjs", "Unexpected driver-headroom evidence response", false},
	"http calibration observer-cost":    {"observer-cost", "observer-cost-evidence.mjs", "Unexpected observer-cost evidence response", false},
	"http calibration windows":          {"phase-windows", "phase-windows.mjs", "Unexpected phase-window component response", true},
	"http calibration driver-cost":      {"driver-cost", "driver-self-cost.mjs", "Unexpected driver-cost component response", true},
	"http capacity windows":             {"completion-windows", "completion-windows.mjs", "Unexpected completion-window component response", true},
}

func (d *httpDiagnostic) prepare(ctx context.Context, dist string, caller httpComponentRequest) (httpComponentRequest, error) {
	spec, ok := httpDiagnostics[d.Route]
	if !ok {
		return caller, errors.New("Unknown HTTP diagnostic")
	}
	node := caller.Node
	if node == "" {
		node = os.Getenv("HGBENCH_NODE")
	}
	if node == "" {
		node = "node"
	}
	r := httpComponentRequest{Diagnostic: d, Component: spec.component, Family: "calibration", Node: node, Public: caller.Public, Pretty: caller.Pretty, TimeoutMs: 330000, CleanupMs: 5000}
	input, err := configAbs(d.Input)
	if err != nil {
		return r, err
	}
	d.Out, err = configAbs(d.Out)
	if err != nil {
		return r, err
	}
	if spec.schema == "acceptance" {
		parent := filepath.Dir(d.Out)
		actual, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return r, presetFileError{artifactIO("realpath", parent, err)}
		}
		d.Out = filepath.Join(actual, filepath.Base(d.Out))
	}
	// CLI parsers and the SDK validate integer options before this request.
	// Completion windows also accept JS Number() strings directly on the CLI.
	number := func(name string, min, max float64) (int, bool) {
		v, ok := optionNumber(d.Options[name])
		return int(v), ok && withinInt(v, min, max)
	}
	switch spec.schema {
	case "phase-windows":
		w, ok := number("windowMs", 1, 300000)
		samples, sok := number("minimumRequestsPerWindow", 1, 100000)
		tail, tok := number("minimumP99Requests", 1000, 100000)
		if !ok || !sok || !tok {
			return r, errors.New("Invalid phase-window options")
		}
		r.Args = []string{"report", "--input", input, "--output", d.Out, "--window-ms", strconv.Itoa(w), "--minimum-requests-per-window", strconv.Itoa(samples), "--minimum-p99-requests", strconv.Itoa(tail)}
	case "completion-windows":
		w, ok := number("windowMs", 1, 300000)
		samples, sok := number("minimumLatencyObservations", 1, 100000)
		if !ok || !sok {
			var policy struct{ WindowMs, MinimumLatencyObservations int }
			err := nodeProgramValue(ctx, node, "completion options", []string{filepath.Join(dist, "http-calibration.js"), "--completion-options", fmt.Sprint(d.Options["windowMs"]), fmt.Sprint(d.Options["minimumLatencyObservations"])}, nil, &policy)
			if err != nil {
				return r, err
			}
			w, samples = policy.WindowMs, policy.MinimumLatencyObservations
		}
		r.Args = []string{"--raw", input, "--window-ms", strconv.Itoa(w), "--minimum-latency-observations", strconv.Itoa(samples), "--out", d.Out}
	case "driver-cost":
		r.Args = []string{"--input", input, "--output", d.Out}
	default:
		timeout, ok := number("timeoutMs", 1000, 86400000)
		maxBytes, bok := number("maxBytes", 1<<20, 8<<30)
		if !ok || !bok {
			return r, errors.New("Invalid diagnostic deadline or byte limit")
		}
		r.TimeoutMs = timeout + 5000
		if spec.schema == "driver-headroom" || spec.schema == "observer-cost" {
			r.Args = []string{"report", "--input", input, "--out", d.Out}
		} else {
			r.Args = []string{"--input", input, "--output", d.Out}
		}
		r.Args = append(r.Args, "--timeout-ms", strconv.Itoa(timeout), "--max-bytes", strconv.Itoa(maxBytes))
	}
	return r, nil
}

// Read the schemas exported by the original SDK. Gate reports retain extension
// fields in wire order; the three bare diagnostic receipts are strict.
func (d *httpDiagnostic) receipt(dist string, envelope json.RawMessage) (json.RawMessage, error) {
	spec := httpDiagnostics[d.Route]
	invalid := calibrationComponent.fault("PROTOCOL", spec.invalid, 6)
	data := envelope
	if !spec.bare {
		var wrapped map[string]json.RawMessage
		_ = json.Unmarshal(data, &wrapped)
		data = wrapped["data"]
		if string(wrapped["ok"]) != "true" || len(data) == 0 || (data[0] != '{' && data[0] != '[') {
			return nil, calibrationComponent.fault("PROTOCOL", "Unexpected calibration component response", 6)
		}
	}
	var catalog struct{ DiagnosticReceipts map[string]json.RawMessage }
	raw, err := os.ReadFile(filepath.Join(dist, "command-catalog.json"))
	if err != nil || json.Unmarshal(raw, &catalog) != nil {
		return nil, errors.New("Cannot read HG-Bench command catalog")
	}
	rule, ok := readConfigRule(catalog.DiagnosticReceipts[spec.schema])
	if !ok {
		return nil, errors.New("Invalid diagnostic receipt contract")
	}
	src, err := readGraphState(runtimeWireValue(data))
	if err != nil {
		return nil, invalid
	}
	known := newGraphState()
	for _, prop := range rule.properties {
		if val := src.get(prop.name); len(val) > 0 {
			known.set(prop.name, val)
		}
		// Only output-path literals are bound at runtime. The catalog records
		// their relative paths (including the directory itself as "").
		switch prop.name {
		case "directory", "reportJson", "reportHtml", "reportLock", "calibrationIndex":
			var member string
			if json.Unmarshal(prop.rule.Const, &member) != nil {
				return nil, invalid
			}
			prop.rule.Const, _ = jsJSON(filepath.Join(d.Out, member))
		}
	}
	checked, ok := rule.normalize(known.wire(), rule.Defs, 0)
	if !ok || spec.bare && len(known.fields) != len(src.fields) {
		return nil, invalid
	}
	result, _ := readGraphState(checked)
	passed := string(result.get("status")) == `"passed"`
	if string(result.get("limitedScopeEngineeringAccepted")) == "true" && !passed ||
		string(result.get("scopedCostMeasured")) == "true" && (!passed || string(result.get("evidenceVerified")) != "true") {
		return nil, invalid
	}
	for _, field := range src.fields {
		var name string
		_ = json.Unmarshal(field.key, &name)
		if name != "__proto__" && known.get(name) == nil {
			result.fields = append(result.fields, field)
		}
	}
	if spec.bare {
		jsonFile := filepath.Join(d.Out, "report.json")
		if spec.schema == "driver-cost" {
			jsonFile = d.Out
		}
		result.set("reportJson", jsonFile)
		if spec.schema == "phase-windows" {
			result.set("reportHtml", filepath.Join(d.Out, "report.html"))
		}
	}
	return runtimeWireValue(result.wire()), nil
}
func (d *httpDiagnostic) next(public bool) []any {
	next := []any{}
	if !public {
		return next
	}
	type asset struct {
		Kind      string `json:"kind"`
		Path      string `json:"path"`
		MediaType string `json:"mediaType"`
	}
	switch d.Route {
	case "http calibration driver-cost":
		next = append(next, asset{"read", d.Out, "application/json"})
	case "http calibration windows":
		next = append(next, asset{"read", filepath.Join(d.Out, "report.json"), "application/json"}, asset{"read", filepath.Join(d.Out, "report.html"), "text/html"})
	}
	return next
}
