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
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Keep the field order and both range issues emitted by the public option schema.
func capacityBoundIssues(field string, n float64, low, high int64) []json.RawMessage {
	path := []string{field}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		received := "NaN"
		if math.IsInf(n, 1) {
			received = "Infinity"
		} else if math.IsInf(n, -1) {
			received = "-Infinity"
		}
		return []json.RawMessage{orderedObjectJSON(map[string]any{"expected": "number", "code": "invalid_type", "received": received, "path": path, "message": "Invalid input: expected number, received " + received}, "expected code received path message")}
	}
	if math.Trunc(n) != n {
		return []json.RawMessage{orderedObjectJSON(map[string]any{"expected": "int", "format": "safeint", "code": "invalid_type", "path": path, "message": "Invalid input: expected int, received number"}, "expected format code path message")}
	}
	var issues []json.RawMessage
	for _, bounds := range []struct {
		min, max int64
		origin   string
	}{{-maxSafeCLIInteger, maxSafeCLIInteger, "int"}, {low, high, "number"}} {
		if n >= float64(bounds.min) && n <= float64(bounds.max) {
			continue
		}
		limit, label, code, operator, size := bounds.max, "maximum", "too_big", "<=", "big"
		if n < float64(bounds.min) {
			limit, label, code, operator, size = bounds.min, "minimum", "too_small", ">=", "small"
		}
		value := map[string]any{"code": code, label: limit, "origin": bounds.origin, "inclusive": true, "path": path, "message": fmt.Sprintf("Too %s: expected %s to be %s%d", size, bounds.origin, operator, limit)}
		order := "origin code " + label + " inclusive path message"
		if bounds.origin == "int" {
			value["note"] = "Integers must be within the safe integer range."
			order = "code " + label + " note origin inclusive path message"
		}
		issues = append(issues, orderedObjectJSON(value, order))
	}
	return issues
}

func capacityReportCommand(a componentAction, dist string, pretty bool) (int, bool) {
	opts := a.optionValues()
	timeout := cliNumber(opts["timeoutMs"].(string))
	capBytes := cliNumber(opts["maxBytes"].(string))
	issues := append(capacityBoundIssues("timeoutMs", timeout, 1000, 86400000), capacityBoundIssues("maxBytes", capBytes, 1<<20, 8<<30)...)
	if len(issues) > 0 {
		details, _ := jsJSON(issues)
		return detailedCommandError("HTTP_CAPACITY_REPORT_OPTIONS", "Specify an explicit report deadline (1000..86400000 ms) and output cap (1 MiB..8 GiB)", 2, false, details), true
	}
	plan, pErr := configAbs(opts["plan"].(string))
	input, iErr := configAbs(a.Args[0].(string))
	out, oErr := configAbs(opts["out"].(string))
	if pErr != nil || iErr != nil || oErr != nil {
		return 0, false
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(out))
	if err != nil {
		err = publicFilesystemError("realpath", filepath.Dir(out), err)
		if errors.Is(err, errProtocolCompatibility) {
			return 0, false
		}
		return commandOutcome(err), true
	}
	directory := filepath.Join(parent, filepath.Base(out))
	confirmation := a.Path == "http capacity confirmation report"
	action, cleanup := "report", 5000
	if confirmation {
		action, cleanup = "report-confirmation", 10000
	}
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	// Keep the public CLI as the direct owner. The confirmation reporter
	// needs its full grace period to reap both nested verifier groups.
	req := httpComponentRequest{
		Component: "capacity-evidence.mjs", Node: node, Public: true,
		Args: []string{action, "--plan", plan, "--input", input, "--out", directory,
			"--timeout-ms", strconv.FormatInt(int64(timeout), 10), "--max-bytes", strconv.FormatInt(int64(capBytes), 10)},
		TimeoutMs: int(timeout) + 10000, CleanupMs: cleanup,
	}
	data, err := req.execute(context.Background(), dist, calibrationComponent)
	if err != nil {
		var fault *workflowFault
		if errors.As(err, &fault) && len(fault.Details) > 0 {
			fault.Details = runtimeWireValue(fault.Details)
		}
		return commandOutcome(err), true
	}
	result, err := capacityReportReceipt(data, directory, confirmation)
	if err != nil {
		return commandOutcome(err), true
	}
	return output(strings.ReplaceAll(a.Path, " ", "."), result, pretty), true
}

func capacityReportReceipt(raw json.RawMessage, directory string, confirmation bool) (json.RawMessage, error) {
	var fields map[string]any
	lo, hi := float64(11), float64(352)
	if confirmation {
		lo, hi = 0, 66
	}
	invalid := capacityComponent.fault("REPORT_PROTOCOL", "Unexpected capacity report response", 6)
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 7 {
		return nil, invalid
	}
	digest, _ := fields["planDigest"].(string)
	if fields["directory"] != directory || !digestPattern.MatchString(digest) ||
		!withinInt(fields["points"], lo, hi) || !withinInt(fields["validPoints"], 0, fields["points"].(float64)) ||
		fields["engineeringAccepted"] != false || fields["statisticsCertified"] != false || fields["performanceAccepted"] != false {
		return nil, invalid
	}
	// Match the declared receipt order, independently of the provider's key order.
	result := &graphState{indices: map[string]int{}}
	for _, key := range []string{"directory", "planDigest", "points", "validPoints", "engineeringAccepted", "statisticsCertified", "performanceAccepted"} {
		result.set(key, fields[key])
	}
	result.set("reportJson", filepath.Join(directory, "report.json"))
	result.set("reportHtml", filepath.Join(directory, "report.html"))
	return result.wire(), nil
}
