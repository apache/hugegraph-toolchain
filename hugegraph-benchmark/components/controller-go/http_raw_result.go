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

import "encoding/json"

func (r *runEvidenceReader) analysisResult(profile viewObject, profileRaw json.RawMessage, manifest viewObject, service []json.RawMessage, benchmark json.RawMessage, rows []json.RawMessage, runner rawRunner) (json.RawMessage, error) {
	input := rawSummaryInput{}
	if json.Unmarshal(profile["repeats"], &input.Repeats) != nil {
		return nil, errProtocolCompatibility
	}
	for key, dst := range map[string]*[]string{"cases": &input.Cases, "loads": &input.Loads} {
		var factors []viewObject
		if json.Unmarshal(profile[key], &factors) != nil {
			return nil, errProtocolCompatibility
		}
		for _, f := range factors {
			*dst = append(*dst, reportInputString(f["id"]))
		}
	}
	for _, raw := range rows {
		var m struct {
			CaseID, LoadID    string
			Failed, Correct   int
			Issues            []string
			CorrectResponseMs struct{ P99 *float64 }
		}
		if json.Unmarshal(raw, &m) != nil {
			return nil, errProtocolCompatibility
		}
		input.Rows = append(input.Rows, analysisRow{m.CaseID, m.LoadID, m.Failed, m.Correct, m.CorrectResponseMs.P99, m.Issues})
	}
	summary := summarizeEvidenceRows(input, r.inventory.execution)
	if !summary.Handled {
		return nil, errProtocolCompatibility
	}
	analysis := newGraphState()
	if runner.goHTTP {
		analysis.set("schemaVersion", 2)
		analysis.set("engine", "go-http-v1")
	} else {
		analysis.set("schemaVersion", 1)
	}
	analysis.set("kind", "http-descriptive-analysis")
	analysis.set("rawManifestSha256", r.inventory.SHA256)
	profile.copyTo(analysis, "name target")
	analysis.set("profile", profileRaw)
	analysis.set("serviceChecks", service)
	if benchmark != nil {
		analysis.set("benchmark", benchmark)
	}
	analysis.set("runs", rows)
	analysis.set("repeats", summary.Repeats)
	if r.inventory.execution != "" {
		execution, err := readGraphState(manifest["execution"])
		if err != nil {
			return nil, errProtocolCompatibility
		}
		execution.set("verifiedRuns", len(rows))
		execution.set("unfinishedFiles", manifest["partialFiles"])
		execution.set("missingRuns", summary.Missing)
		analysis.set("execution", execution.wire())
	}
	analysis.set("verdict", summary.Verdict)
	analysis.set("performanceAccepted", false)
	analysis.set("gates", orderedObjectJSON(map[string]any{
		"evidenceIntegrity": "passed", "sampleAccounting": summary.Accounting, "correctness": summary.Correctness, "driverHeadroom": "requires-independent-calibration", "environment": "requires-measurement-window-evidence", "repeatability": "requires-A/A-calibration", "comparability": "not-assessed",
	}, "evidenceIntegrity sampleAccounting correctness driverHeadroom environment repeatability comparability"))
	analysis.set("timing", analysisTiming)
	analysis.set("limits", analysisLimits)
	// Raw extension fields and HTTP status counters must use JSON.stringify's
	// numeric-key order and number spelling even when no JS process is involved.
	return reportInputJSON(analysis.wire())
}

const analysisTiming = "Response = request API invocation to complete body, includes socket/network wait. End-to-end = planned arrival to complete body. Validation and trace writes excluded but consume driver CPU. Timeout/failure durations kept separate. Quantiles use nearest rank."

var analysisLimits = []string{
	"JSON profiles use safe integer number semantics; large numeric graph IDs need a lossless adapter",
	"One local driver, sequential load runs; shared-host resources and task exit are not performance acceptance",
	"Latency distributions describe admitted requests; dropped arrivals remain explicit and have no invented latency",
	"Warmup uses a fixed duration; steady state is not automatically established",
	"No variant switching, paired effect intervals, sustained resource collector or capacity inference yet",
}
