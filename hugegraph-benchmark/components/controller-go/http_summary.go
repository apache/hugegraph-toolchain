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
	"encoding/json"
	"io"
	"math"
	"os"
)

type summaryReply struct {
	Handled bool           `json:"handled"`
	Data    map[string]any `json:"data,omitempty"`
}

func unavailableReport(reason string) summaryReply {
	return summaryReply{true, map[string]any{"reportAvailable": false, "reason": reason, "performanceAccepted": false}}
}

func summaryRun(value any) (map[string]any, bool) {
	row, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	result := map[string]any{}
	for _, key := range []string{"caseId", "loadId"} {
		v, ok := row[key].(string)
		if !ok {
			return nil, false
		}
		result[key] = v
	}
	for _, key := range []string{"repeat", "scheduled", "correct", "failed", "dropped", "late", "correctCompletedInWindowPerSecond"} {
		n, ok := row[key].(float64)
		if !ok {
			return nil, false
		}
		result[key] = n
	}
	issues, ok := row["issues"].([]any)
	if !ok {
		return nil, false
	}
	for _, issue := range issues {
		if _, ok := issue.(string); !ok {
			return nil, false
		}
	}
	// Preserve older projections when the archive has no HTTP diagnostics.
	if sent, ok := row["sent"].(float64); ok && row["diagnostics"] != nil {
		result["sent"] = sent
		result["admittedPerSecond"] = row["admittedPerSecond"]
		phases, _ := evidenceChild(row, "diagnostics")["phases"].([]any)
		for _, item := range phases {
			phase, _ := item.(map[string]any)
			if phase["name"] != "measurement" {
				continue
			}
			raw, _ := json.Marshal(phase["statusCounts"])
			d := deliveryFromCounts(raw, sent)
			if d.counts != nil {
				result["statusCounts"] = d.counts
				result["http503Percent"] = d.rate
				if d.counts["503"] > 0 {
					result["overloadSignal"] = "HTTP_503"
				}
			}
			break
		}
	}
	result["issues"] = issues
	return result, true
}

func hasExecution(v any) bool {
	switch value := v.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case float64:
		return value != 0
	default:
		return true
	}
}

// A JS library caller can observe negative zero even though the CLI prints
// zero. Delegate that rare case to the same decoder used by historic clients.
func signedZero(value any) bool {
	switch v := value.(type) {
	case float64:
		return v == 0 && math.Signbit(v)
	case map[string]any:
		for _, x := range v {
			if signedZero(x) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if signedZero(x) {
				return true
			}
		}
	}
	return false
}

// An unpaired UTF-16 value or number outside float64 retains the original
// read-only decoder. Ordinary v1/v2/v3 summaries are read directly in Go.
func readHTTPSummary(path string) summaryReply {
	const max = 8 << 20
	f, err := os.Open(path)
	if err != nil {
		return unavailableReport("INPUT_UNREADABLE")
	}
	defer f.Close()
	s, err := f.Stat()
	if err != nil {
		return unavailableReport("INPUT_UNREADABLE")
	}
	if s.Size() > max {
		return unavailableReport("INPUT_TOO_LARGE")
	}
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return unavailableReport("INPUT_UNREADABLE")
	}
	if len(raw) > max {
		return unavailableReport("INPUT_TOO_LARGE")
	}
	var value any
	if err = json.Unmarshal(raw, &value); err != nil {
		if json.Valid(raw) {
			return summaryReply{}
		} // e.g. legacy JSON numbers outside float64.
		return unavailableReport("INPUT_UNREADABLE")
	}
	if escapedSurrogate.Match(raw) || signedZero(value) {
		return summaryReply{}
	}
	report, ok := value.(map[string]any)
	verdict, vOK := report["verdict"].(string)
	gates, gOK := report["gates"].(map[string]any)
	rows, rOK := report["runs"].([]any)
	if !ok || !vOK || !gOK || !rOK {
		return unavailableReport("SCHEMA_INVALID")
	}
	runs := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		selected, ok := summaryRun(row)
		if !ok {
			return unavailableReport("SCHEMA_INVALID")
		}
		runs = append(runs, selected)
	}
	delete(gates, "__proto__") // The v1 record schema omits this key at its boundary.
	out := map[string]any{"reportAvailable": true, "verdict": verdict, "gates": gates, "runs": runs, "performanceAccepted": false}
	if v := report["execution"]; hasExecution(v) {
		out["execution"] = v
	}
	return summaryReply{true, out}
}
