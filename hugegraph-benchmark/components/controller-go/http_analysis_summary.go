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
	"math"
	"slices"
)

type analysisRow struct {
	CaseID, LoadID  string
	Failed, Correct int
	P99             *float64
	Issues          []string
}

type repeatSpread struct {
	CaseID         string      `json:"caseId"`
	LoadID         string      `json:"loadId"`
	Runs           int         `json:"independentRuns"`
	Range          *[2]float64 `json:"p99RangeMs"`
	Interpretation string      `json:"interpretation"`
}
type missingHTTPRun struct {
	CaseID string `json:"caseId"`
	LoadID string `json:"loadId"`
	Repeat int    `json:"repeat"`
}
type analysisSummary struct {
	Handled     bool             `json:"handled"`
	Repeats     []repeatSpread   `json:"repeats"`
	Missing     []missingHTTPRun `json:"missingRuns"`
	Verdict     string           `json:"verdict"`
	Accounting  string           `json:"sampleAccounting"`
	Correctness string           `json:"correctness"`
}

// V1, v2 and v3 publish the observed p99 range across independent runs.
// Preserve the original repeat/case/load order for an unfinished suffix.
func summarizeRawHTTP(raw json.RawMessage, execution string) analysisSummary {
	var input rawSummaryInput
	if json.Unmarshal(raw, &input) != nil || escapedSurrogate.Match(raw) {
		return analysisSummary{}
	}
	return summarizeEvidenceRows(input, execution)
}

type rawSummaryInput struct {
	Cases, Loads []string
	Repeats      int
	Rows         []analysisRow
}

func summarizeEvidenceRows(input rawSummaryInput, execution string) analysisSummary {
	// The file reader has already checked the protocol's 5120-run limit.
	if len(input.Cases) == 0 || len(input.Loads) == 0 || input.Repeats < 1 || len(input.Cases) > 5120/len(input.Loads) || input.Repeats > 5120/(len(input.Cases)*len(input.Loads)) {
		return analysisSummary{}
	}
	if slices.Contains(input.Cases, "") || slices.Contains(input.Loads, "") {
		return analysisSummary{}
	}
	result := analysisSummary{Handled: true, Repeats: []repeatSpread{}, Missing: []missingHTTPRun{}, Verdict: "descriptive-only", Accounting: "passed", Correctness: "passed"}
	if execution == "partial" {
		result.Verdict = "partial"
		result.Accounting = "partial"
		result.Correctness = "unknown"
	}
	groups := map[[2]string]*repeatSpread{}
	for _, row := range input.Rows {
		if row.Failed != 0 || row.Correct == 0 || slices.Contains(row.Issues, "warmup:request-errors-or-wrong-answers") {
			result.Correctness = "failed"
		}
		if len(row.Issues) > 0 && execution != "partial" {
			result.Verdict = "quality-issues"
		}
		key := [2]string{row.CaseID, row.LoadID}
		g := groups[key]
		if g == nil {
			g = &repeatSpread{}
			groups[key] = g
		}
		g.Runs++
		if row.P99 != nil {
			v := *row.P99
			if g.Range == nil {
				g.Range = &[2]float64{v, v}
			} else {
				g.Range[0] = math.Min(g.Range[0], v)
				g.Range[1] = math.Max(g.Range[1], v)
			}
		}
	}
	for _, c := range input.Cases {
		for _, l := range input.Loads {
			item := repeatSpread{CaseID: c, LoadID: l, Interpretation: "Observed run spread; no confidence interval, A/A acceptance or A/B inference"}
			if g := groups[[2]string{c, l}]; g != nil {
				item.Runs, item.Range = g.Runs, g.Range
			}
			result.Repeats = append(result.Repeats, item)
		}
	}
	if execution != "" {
		groupCount := len(result.Repeats)
		for i := len(input.Rows); i < groupCount*input.Repeats; i++ {
			g := result.Repeats[i%groupCount]
			result.Missing = append(result.Missing, missingHTTPRun{g.CaseID, g.LoadID, i / groupCount})
		}
	}
	return result
}
