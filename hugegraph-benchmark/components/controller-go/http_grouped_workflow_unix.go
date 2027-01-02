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
	"slices"
	"strings"
	"time"
)

func (r httpComponentRequest) policy() (groupedHTTPComponent, error) {
	bad := errors.New("Invalid HTTP component request")
	if len(r.Args) == 0 || r.TimeoutMs <= 0 || r.TimeoutMs > 2147483647 || r.CleanupMs < 0 || r.CleanupMs > 30000 {
		return groupedHTTPComponent{}, bad
	}
	if r.Task != nil && (r.Args[0] != "prepare" || (r.Family != "capacity" && r.Family != "calibration") || r.Component != r.Family+"-workflow.py" || !filepath.IsAbs(r.Task.Directory) || r.Args[len(r.Args)-1] != r.Task.Directory) {
		return groupedHTTPComponent{}, bad
	}
	switch r.Family {
	case "", "runtime":
		if r.TimeoutMs <= 135000 && r.CleanupMs >= 1000 && r.CleanupMs <= 10000 && slices.Contains([]string{"probe", "describe", "verify", "stop"}, r.Args[0]) {
			return runtimeComponent, nil
		}
	case "capacity":
		if r.Component == "capacity-workflow.py" && r.CleanupMs == 30000 && slices.Contains([]string{"prepare", "describe", "status", "stop"}, r.Args[0]) {
			return capacityComponent, nil
		}
	case "calibration":
		switch r.Component {
		case "calibration-workflow.py":
			return calibrationComponent, nil
		case "calibration-plan.mjs", "calibration-evidence.mjs", "engineering-acceptance.mjs", "phase-windows.mjs", "driver-self-cost.mjs", "known-regression-evidence.mjs", "headroom-evidence.mjs", "observer-cost-evidence.mjs", "completion-windows.mjs", "capacity-evidence.mjs":
			if filepath.IsAbs(r.Node) {
				return calibrationComponent, nil
			}
		}
	}
	return groupedHTTPComponent{}, bad
}

func capacityExecutionReply(stdout, stderr []byte, status int) (json.RawMessage, error) {
	raw := bytes.TrimSpace(stdout)
	if !json.Valid(raw) {
		f := capacityComponent.fault("PROTOCOL", "Invalid capacity component JSON", 6)
		f.Details, _ = jsJSON(map[string]json.RawMessage{"diagnostic": diagnosticPrefix(stderr, 2048)})
		return nil, f
	}
	if string(raw) == "null" {
		return nil, capacityComponent.fault("PROTOCOL", "Invalid capacity component envelope", 6)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	data := fields["data"]
	if status != 0 || string(fields["ok"]) != "true" || len(data) == 0 || data[0] != '{' {
		f := capacityComponent.fault("EXECUTION_FAILED", "Capacity component failed; inspect preserved evidence and the original identity", 6)
		f.Details = fields["error"]
		if len(f.Details) == 0 || string(f.Details) == "null" {
			f.Details = data
		}
		return nil, f
	}
	return data, nil
}

// Return the full calibration envelope to SDK callers. Scientific reports
// keep their respective schemas, including older components with bare replies.
func calibrationExecutionReply(stdout, stderr []byte, status int) (json.RawMessage, error) {
	raw := bytes.TrimSpace(stdout)
	if status != 0 {
		if status != 2 && status != 3 {
			status = 6
		}
		f := calibrationComponent.fault("FAILED", "Calibration component failed; inspect its diagnostic and preserved output", status)
		if len(raw) == 0 {
			raw = bytes.TrimSpace(stderr)
		}
		var issue map[string]json.RawMessage
		if json.Valid(raw) {
			f.Details = raw
			if json.Unmarshal(raw, &issue) == nil && len(issue["error"]) > 0 && string(issue["error"]) != "null" {
				f.Details = issue["error"]
			}
		} else {
			f.Details, _ = jsJSON(map[string]json.RawMessage{"diagnostic": diagnosticPrefix(stderr, 2048)})
		}
		return nil, f
	}
	if !json.Valid(raw) {
		return nil, calibrationComponent.fault("PROTOCOL", "Component returned invalid JSON", 6)
	}
	if raw[0] != '{' {
		return nil, calibrationComponent.fault("PROTOCOL", "Component returned invalid envelope", 6)
	}
	return raw, nil
}

func (r httpComponentRequest) execute(ctx context.Context, dist string, p groupedHTTPComponent) (json.RawMessage, error) {
	timeout, cleanup := time.Duration(r.TimeoutMs)*time.Millisecond, time.Duration(r.CleanupMs)*time.Millisecond
	if p.family == "runtime" {
		return runRuntimeComponent(ctx, dist, r.Args, timeout, cleanup)
	}
	if r.Component == "capacity-evidence.mjs" && len(r.Args) > 0 && (r.Args[0] == "report" || r.Args[0] == "report-confirmation") && nativeComponentEnabled(r.Node) {
		return r.nativeCapacityReport(ctx, dist)
	}
	if r.Study != nil && nativeComponentEnabled(r.Node) {
		if r.Component == "calibration-evidence.mjs" {
			return r.nativeCalibrationReport(ctx, dist)
		}
		return r.nativeCalibrationPlan(ctx, dist)
	}
	if r.Diagnostic != nil && nativeComponentEnabled(r.Node) {
		schema := httpDiagnostics[r.Diagnostic.Route].schema
		if protocol, ok := gateProtocols[schema]; ok || schema == "acceptance" {
			return r.nativeGate(ctx, dist, protocol)
		}
		if data, handled, err := r.nativeWindows(ctx, dist); handled {
			return data, err
		}
	}
	path := filepath.Join(filepath.Dir(dist), "components", "http", r.Component)
	program := componentPython()
	args := []string{"-B", path}
	if strings.HasSuffix(r.Component, ".mjs") {
		program = r.Node
		args = []string{path}
	}
	stdout, stderr, status, err := p.run(ctx, program, append(args, r.Args...), timeout, cleanup)
	if err != nil {
		return nil, err
	}
	var data json.RawMessage
	if p.family == "capacity" {
		data, err = capacityExecutionReply(stdout, stderr, status)
	} else {
		data, err = calibrationExecutionReply(stdout, stderr, status)
		if err == nil && r.Diagnostic != nil {
			return r.Diagnostic.receipt(dist, data)
		}
		if err == nil && (r.Public || r.Task != nil || r.Study != nil) {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(data, &fields)
			data = fields["data"]
			if string(fields["ok"]) != "true" || len(data) == 0 || (data[0] != '{' && data[0] != '[') {
				return nil, calibrationComponent.fault("PROTOCOL", "Unexpected calibration component response", 6)
			}
		}
	}
	if err == nil && r.Task != nil {
		receipt, e := r.Task.finish(ctx, p.family, data)
		if e != nil {
			return nil, e
		}
		if !r.Public {
			return jsJSON(receipt)
		}
		if receipt.Pending == "" {
			return receipt.Data, nil
		}
		request, _ := jsJSON(map[string]any{"reply": receipt, "binding": r.Task})
		file := "http-" + p.family + ".js"
		if p.family == "capacity" {
			file = "http-capacity-execution.js"
		}
		var resolved json.RawMessage
		e = nodeValue(ctx, p.family+" task", []string{filepath.Join(dist, file), "--finish-workflow-task"}, bytes.NewReader(request), &resolved)
		return resolved, e
	}
	if err != nil || !r.Public || r.Args[0] != "describe" {
		return data, err
	}
	var catalog struct{ Descriptions map[string]json.RawMessage }
	file, err := os.ReadFile(filepath.Join(dist, "command-catalog.json"))
	if err != nil || json.Unmarshal(file, &catalog) != nil {
		return nil, errors.New("Cannot read HG-Bench command catalog")
	}
	capability, err := readGraphState(catalog.Descriptions["http "+p.family+" planner"])
	if err != nil {
		return nil, err
	}
	key := "executor"
	if p.family == "calibration" {
		key = "workflow"
	}
	capability.set(key, data)
	return capability.wire(), nil
}

func groupedHTTPCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	if _, registered := httpDiagnostics[a.Path]; registered {
		options := a.optionValues()
		out := options["out"].(string)
		delete(options, "out")
		d := httpDiagnostic{Route: a.Path, Input: a.Args[0].(string), Out: out, Options: options}
		return runGroupedCommand(httpComponentRequest{Diagnostic: &d, Public: true, Pretty: pretty})
	}
	switch a.Path {
	case "http calibration plan", "http calibration verify", "http calibration report":
		opts := a.optionValues()
		plan, _ := opts["plan"].(string)
		if a.Path == "http calibration plan" {
			plan = opts["httpPlan"].(string)
		}
		out, _ := opts["out"].(string)
		study := calibrationStudyCall{Action: strings.TrimPrefix(a.Path, "http calibration "), Input: a.Args[0].(string), Plan: plan, Out: out}
		return runGroupedCommand(httpComponentRequest{Study: &study, Public: true, Pretty: pretty})
	}
	if a.Path == "http generator plan" || a.Path == "http generator verify" || a.Path == "http generator report" {
		return generatorCommand(a, dist, contracts, pretty)
	}
	if a.Path == "http capacity confirmation plan" || a.Path == "http capacity confirmation verify" {
		return confirmationWorkflowCommand(a, dist, pretty)
	}
	if a.Path == "http capacity verify" {
		return capacityVerifyCommand(a, dist, contracts, pretty)
	}
	if a.Path == "http capacity plan" {
		return capacityPlanCommand(a, dist, contracts, pretty)
	}
	if a.Path == "http capacity report" || a.Path == "http capacity confirmation report" {
		return capacityReportCommand(a, dist, pretty)
	}
	parts := strings.Fields(a.Path)
	if len(parts) != 3 || parts[0] != "http" || (parts[1] != "capacity" && parts[1] != "calibration") {
		return 0, false
	}
	if py, ok := os.LookupEnv("HGBENCH_PYTHON"); ok && py == "" {
		return 0, false
	}
	family, action := parts[1], parts[2]
	req := httpComponentRequest{Family: family, Component: family + "-workflow.py", Args: []string{action}, TimeoutMs: 330000, CleanupMs: 5000, Public: true, Pretty: pretty}
	if family == "capacity" {
		req.CleanupMs = 30000
	}
	switch action {
	case "prepare":
		return prepareGroupedCommand(a, contracts, req)
	case "status", "stop":
		path := a.Args[0].(string)
		if family == "capacity" && path == "" {
			return usageError("HTTP_CAPACITY_ATTEMPT_REQUIRED", "Use the original prepared attempt directory"), true
		}
		abs, err := configAbs(path)
		if err != nil {
			return 0, false
		}
		req.Args = append(req.Args, "--attempt", abs)
		if action == "stop" {
			req.TimeoutMs = 45000
			if family == "capacity" {
				req.TimeoutMs = 30000
			}
		}
	case "describe":
		if family == "calibration" {
			req.TimeoutMs = 30000
		}
	default:
		return 0, false
	}
	return runGroupedCommand(req)
}
