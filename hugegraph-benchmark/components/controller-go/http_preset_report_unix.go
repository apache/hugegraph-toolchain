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
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

//go:embed preset_report.html.tmpl
var presetReportTemplate string
var presetHTMLEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;")

type presetReportRequest struct{ Execution, PlanDirectory, OutputDirectory, Node string }

func publishPresetReport(ctx context.Context, output string, verified *presetVerified, paired json.RawMessage) (json.RawMessage, error) {
	plan, _ := readGraphState(verified.Plan)
	definition, _ := readGraphState(verified.Definition)
	workload, _ := readGraphState(definition.get("workload"))
	analysis, _ := readGraphState(definition.get("analysis"))
	latency, _ := readGraphState(analysis.get("latency"))
	props := map[string]any{"schemaVersion": 1, "kind": "http-preset-report", "preset": plan.get("preset"), "scope": definition.get("scope"), "actualCaseIds": workload.get("caseIds"), "actualCoverage": "subset", "primaryLatency": latency.get("quantile"), "descriptiveLatency": []string{"p95"}, "reliableP99Claimed": false, "smallDifferenceClaimed": false, "comparison": paired, "statisticsAccepted": false, "performanceAccepted": false, "limitations": definition.get("limitations")}
	header := runtimeWireValue(orderedObjectJSON(props, "schemaVersion kind preset scope actualCaseIds actualCoverage primaryLatency descriptiveLatency reliableP99Claimed smallDifferenceClaimed comparison statisticsAccepted performanceAccepted limitations"))
	pretty, err := prettyHTTPDocument(header)
	if err != nil {
		return nil, err
	}
	if err := writePresetBytes(filepath.Join(output, "preset-report.json"), pretty); err != nil {
		return nil, err
	}
	_, page, _ := strings.Cut(presetReportTemplate, "-->\n")
	html := strings.Replace(strings.TrimSuffix(page, "\n"), "{{PRESET_HEADER}}", presetHTMLEscape.Replace(string(bytes.TrimSuffix(pretty, []byte{'\n'}))), 1)
	report := filepath.Join(output, "report.html")
	if err := writePresetBytes(report, []byte(html)); err != nil {
		return nil, err
	}
	files, err := presetInventory(ctx, output)
	if err != nil {
		return nil, err
	}
	lock := orderedObjectJSON(map[string]any{"schemaVersion": 1, "kind": "http-preset-report-lock", "files": files}, "schemaVersion kind files")
	if err := savePresetJSON(filepath.Join(output, "evidence.lock.json"), lock); err != nil {
		return nil, err
	}
	response := map[string]any{"directory": output, "report": report, "scope": definition.get("scope"), "statisticsAccepted": false, "performanceAccepted": false}
	var fields map[string]json.RawMessage
	if json.Unmarshal(paired, &fields) == nil && fields["valid"] != nil {
		response["valid"] = fields["valid"]
	}
	return orderedObjectJSON(response, "directory report valid scope statisticsAccepted performanceAccepted"), nil
}

func (r presetReportRequest) report(ctx context.Context, dist string, contracts map[string]json.RawMessage) (json.RawMessage, error) {
	verified, err := verifyPreset(ctx, dist, r.PlanDirectory, r.Node, contracts)
	if err != nil {
		return nil, err
	}
	dir, err := configAbs(r.OutputDirectory)
	if err != nil {
		return nil, err
	}
	execution, err := configAbs(r.Execution)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, checkpointFault("HTTP_PRESET_OUTPUT_EXISTS", "Choose a new report directory with an existing parent", 4)
	}
	q := comparisonRequest{Component: "paired-evidence.mjs", Node: r.Node, Args: []string{"--execution", execution, "--plan", filepath.Join(verified.Root, "comparison"), "--out", filepath.Join(dir, "comparison")}}
	paired, err := q.data(ctx, dist)
	var data json.RawMessage
	if err == nil {
		data, err = publishPresetReport(ctx, dir, verified, paired)
	}
	if err == nil {
		return data, nil
	}
	if errors.Is(err, errProtocolCompatibility) {
		err = errors.New("Report files changed or could not be read during publication")
	}
	message := err.Error()
	var f *workflowFault
	if errors.As(err, &f) || !strings.HasPrefix(message, "Error: ") {
		message = "Error: " + message
	}
	failure := orderedObjectJSON(map[string]any{"error": message, "partialPreserved": true, "performanceAccepted": false}, "error partialPreserved performanceAccepted")
	if e := savePresetJSON(filepath.Join(dir, "failure.json"), failure); e != nil {
		return nil, e
	}
	return nil, err
}

func presetReportSDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var r presetReportRequest
	if in.Decode(&r) != nil {
		return commandError("INTERNAL_ERROR", "Invalid preset report request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	data, err := r.report(ctx, dist, installedConfigContracts(dist))
	return presetSDKResult("http.preset.report", data, err)
}
func presetReportCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	opts := a.optionValues()
	r := presetReportRequest{a.Args[0].(string), opts["plan"].(string), opts["out"].(string), os.Getenv("HGBENCH_NODE")}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := r.report(ctx, dist, contracts)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandOutcome(err), true
	}
	return output("http.preset.report", runtimeWireValue(result), pretty), true
}
