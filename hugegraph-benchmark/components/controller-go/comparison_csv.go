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
	"strconv"
	"strings"
)

// These files are consumed by spreadsheets as well as by earlier hgbench
// readers. Quote every cell; distinguish a signed number from a formula-like
// string, including a quoted round label.
func writeCSVLine(out *strings.Builder, fields ...any) {
	for i, field := range fields {
		if i > 0 {
			out.WriteByte(',')
		}
		var value string
		switch v := field.(type) {
		case string:
			value = v
			if len(v) > 0 && strings.ContainsRune("=+@-", rune(v[0])) {
				value = "'" + v
			}
		case int:
			value = strconv.Itoa(v)
		case float64:
			value = svgNumber(v)
		case *float64:
			if v != nil {
				value = svgNumber(*v)
			}
		case bool:
			value = strconv.FormatBool(v)
		}
		out.WriteByte('"')
		out.WriteString(strings.ReplaceAll(value, `"`, `""`))
		out.WriteByte('"')
	}
	out.WriteByte('\n')
}

type reportEvent struct {
	Kind                 *string
	Message, Association string
}

func roundValue(raw json.RawMessage) any {
	var round any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &round)
	}
	return round
}
func comparisonCSV(cells []chartCell, metrics []chartMetric) (string, string) {
	var summary, runs strings.Builder
	writeCSVLine(&summary, "case", "load", "settingsSha", "group", "metric", "unit", "median", "min", "max", "values", "expectedRuns", "verifiedRuns", "missingRuns", "alignment", "presentInProfile")
	writeCSVLine(&runs, "case", "load", "settingsSha", "group", "input", "round", "run", "metric", "value", "scheduled", "correct", "failed", "dropped", "late", "issues", "events", "sent", "sentPerSecond", "http503Percent", "httpStatusCounts")
	for _, cell := range cells {
		for _, g := range cell.Groups {
			// Evaluate each row once across all exported metric columns.
			values := make([]metricValues, len(g.Runs))
			deliveries := make([]deliveryStats, len(g.Runs))
			for i, r := range g.Runs {
				values[i] = r.values()
				deliveries[i] = r.Diagnostics.delivery(r.Sent)
			}
			for i, m := range metrics {
				s := g.Metrics[m.ID]
				writeCSVLine(&summary, cell.CaseID, cell.LoadID, cell.Fingerprint, g.ID, m.ID, m.Unit, s.Median, s.Min, s.Max, s.Count, g.Expected, len(g.Runs), g.Missing, cell.Alignment, g.Present)
				for j, r := range g.Runs {
					events := make([]string, len(r.Events))
					for k, e := range r.Events {
						events[k] = e.Message
					}
					writeCSVLine(&runs, cell.CaseID, cell.LoadID, cell.Fingerprint, g.ID, r.InputID, roundValue(r.Round), r.ID, m.ID, values[j][i], r.Scheduled, r.Correct, r.Failed, r.Dropped, r.Late, strings.Join(r.Issues, ";"), strings.Join(events, ";"), r.Sent, r.AdmittedPerSecond, deliveries[j].rate, deliveries[j].statuses())
				}
			}
		}
	}
	return summary.String(), runs.String()
}
