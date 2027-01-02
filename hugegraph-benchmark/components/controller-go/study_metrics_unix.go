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
	"math"
)

type studyMetrics struct {
	values, inference       *graphState
	quality                 json.RawMessage
	issues                  []string
	passed, failed, unknown int
	minimumMs               float64
}

func metricBindingKey(row evidenceObject) string {
	return asText(row["caseId"]) + "\x00" + asText(row["loadId"]) + "\x00" + evString(row["repeat"])
}

// Bind only data recomputed by the raw verifier. The same completed requests
// supply both the rate numerator and the minimum-observation quality gate.
// A nil report means a planned arm failed before metric collection.
func bindStudyMetrics(plan evidenceObject, report *studyRaw) (*studyMetrics, error) {
	m := &studyMetrics{values: newGraphState(), inference: newGraphState(), issues: []string{}}
	byID := map[string]evidenceObject{}
	if report != nil {
		for _, v := range report.runs {
			r := asObject(v)
			key := metricBindingKey(r)
			if byID[key] != nil {
				return nil, evIssue("HTTP_METRIC_RUN_AMBIGUOUS")
			}
			byID[key] = r
			m.minimumMs += report.stage.observations[asText(r["id"])].elapsedMs
		}
	}
	version := evidenceNumber(plan, "schemaVersion")
	single := version == 3 && plan["comparison"] == "single-observation"
	roles := asObject(plan["metricRoles"])
	quality := []json.RawMessage{}
	for _, item := range asList(plan["metricBindings"]) {
		b := asObject(item)
		id := asText(b["id"])
		kind := asText(b["kind"])
		if version >= 2 {
			role := asText(roles[kind])
			if single {
				role = "descriptive"
			}
			if kind != "latency" && kind != "goodput" || b["role"] != role || !evInt(b["minimumObservations"], 1) {
				return nil, evIssue("HTTP_METRIC_ROLE_BINDING")
			}
		}
		var value, observations any
		if report != nil {
			row := byID[metricBindingKey(b)]
			if row == nil {
				return nil, evIssue("HTTP_METRIC_RUN_AMBIGUOUS")
			}
			value = evAt(row, asText(b["valuePath"]))
			if kind == "latency" {
				observations = evAt(row, asText(b["observations"]))
			} else {
				counts, ok := report.stage.observations[asText(row["id"])]
				observations = float64(counts.successes)
				if !ok || value != observations.(float64)/(evidenceNumber(row, "durationMs")/1000) {
					return nil, evIssue("HTTP_GOODPUT_ACCOUNTING")
				}
			}
			n, ok := value.(float64)
			if !ok || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) || !evInt(observations, 0) {
				return nil, evIssue("HTTP_METRIC_VALUE")
			}
			wire := evRecord("value observations", value, observations)
			m.values.set(id, wire)
			if version == 1 || b["role"] == "inference" {
				m.inference.set(id, wire)
			}
		}
		if version == 1 || (!single && b["role"] != "quality") {
			continue
		}
		status := "passed"
		issues := []string{}
		if report == nil {
			issues = append(issues, "HTTP_QUALITY_METRIC_MISSING")
			status = "unknown"
		} else if observations.(float64) < evidenceNumber(b, "minimumObservations") {
			issues = append(issues, "HTTP_QUALITY_METRIC_OBSERVATIONS_INSUFFICIENT")
			if single {
				status = "unknown"
			} else {
				status = "failed"
			}
		}
		q := evidenceObject{"metricId": id, "caseId": b["caseId"], "loadId": b["loadId"], "valuePath": b["valuePath"], "role": b["role"], "value": value, "observations": observations, "minimumObservations": b["minimumObservations"], "status": status, "issues": issues}
		if single {
			q["observedValue"] = value
			if status == "unknown" {
				q["value"] = nil
			}
		}
		for _, issue := range issues {
			m.issues = append(m.issues, issue+":"+id)
		}
		switch status {
		case "failed":
			m.failed++
		case "unknown":
			m.unknown++
		case "passed":
			m.passed++
		}
		quality = append(quality, orderedObjectJSON(q, "metricId caseId loadId valuePath role value observedValue observations minimumObservations status issues"))
	}
	if version >= 2 {
		status := "passed"
		if m.failed > 0 {
			status = "failed"
		} else if m.unknown > 0 {
			status = "unknown"
		}
		m.quality = evRecord("status metrics issues", status, quality, m.issues)
	}
	return m, nil
}

func (r *studyRaw) clocks() ([]json.RawMessage, error) {
	rows, err := r.raw.list("runs")
	if err != nil {
		return nil, err
	}
	result := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		fields := evView(row)
		c := newGraphState()
		fields.copyTo(c, "id caseId loadId")
		if clock, err := readGraphState(fields["phaseClock"]); err == nil {
			c.assign(clock)
		}
		result = append(result, c.wire())
	}
	return result, nil
}
