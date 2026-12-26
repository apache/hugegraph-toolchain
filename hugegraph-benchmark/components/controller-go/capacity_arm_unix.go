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
	"slices"
	"strings"
)

var studyPercentiles = []string{"p50", "p95", "p99"}

type capacityMeasurement struct {
	wire            json.RawMessage
	mode            string
	valid, verified bool
	rate            float64
	quantiles       map[string]float64
	issues          []string
}
type capacityRecord struct {
	id, source, status, dir, execution, boot string
	plan                                     viewObject
	input                                    evidenceObject
	start, end                               uint64
	window                                   bool
	executionSHA, terminalSHA, lockSHA       string
	runIDs, rawIDs, issues, reviewIssues     []string
	reverified                               bool
	rows                                     []json.RawMessage
	independent                              bool
	independence                             json.RawMessage
}

func appendIssues(issues []string, values any) []string {
	for _, item := range asList(values) {
		issues = append(issues, asText(item))
	}
	return issues
}
func capacityFinite(x float64) bool { return x >= 0 && !math.IsInf(x, 0) }
func (m *capacityMeasurement) latency(raw, policy evidenceObject) json.RawMessage {
	var count any
	if evInt(raw["count"], 0) {
		count = raw["count"]
	}
	result := newGraphState()
	result.set("count", count)
	result.set("observedNearestRank", evRecord("p50 p95 p99", raw["p50"], raw["p95"], raw["p99"]))
	m.quantiles = map[string]float64{}
	for _, key := range studyPercentiles {
		minimum := evNumber(policy, "analysis.latency.minimumObservations")
		if key == "p99" {
			minimum = evNumber(policy, "tailPolicy.p99MinimumObservations")
		}
		status := "unknown"
		var value any
		n := evidenceNumber(raw, key)
		if count != nil && count.(float64) >= minimum && capacityFinite(n) {
			status, value = "descriptive", n
			m.quantiles[key] = n
		}
		result.set(key, evRecord("status value minimumObservations", status, value, minimum))
	}
	return result.wire()
}
func (m *capacityMeasurement) slo(policy evidenceObject, wire viewObject) json.RawMessage {
	if policy["slo"] == nil {
		return evRecord("status", "not-requested")
	}
	slo := asObject(policy["slo"])
	latency := "unknown"
	if value, ok := m.quantiles[asText(slo["endToEndQuantile"])]; ok {
		latency = "within-threshold"
		if value > evidenceNumber(slo, "maxLatencyMs") {
			latency = "above-threshold"
		}
	}
	return evRecord("status latency errorRate timeoutRate reason capacity policy", "unknown", latency, "unknown", "unknown", "rate-denominator-not-declared-in-frozen-policy", "unknown", wire["slo"])
}

func capacityRatio(a, b float64) any {
	if math.IsNaN(a) || math.IsNaN(b) || b <= 0 {
		return nil
	}
	return a / b
}
func recordedRates(run evidenceObject) json.RawMessage {
	scheduled, sent, failed, dropped := evidenceNumber(run, "scheduled"), evidenceNumber(run, "sent"), evidenceNumber(run, "failed"), evidenceNumber(run, "dropped")
	var timeouts float64
	for _, key := range []string{"timeout", "drain-timeout"} {
		if v, ok := asObject(run["counts"])[key].(float64); ok {
			timeouts += v
		}
	}
	return evRecord("offered admitted sentErrorFraction scheduledErrorOrDropFraction sentTimeoutFraction scheduledTimeoutFraction",
		run["offeredPerSecond"], run["admittedPerSecond"], capacityRatio(failed, sent), capacityRatio(failed+dropped, scheduled), capacityRatio(timeouts, sent), capacityRatio(timeouts, scheduled))
}

func (p *capacityRecord) arm(idx int, policy evidenceObject, policyWire viewObject, confirmation bool) capacityMeasurement {
	var wire viewObject
	var row evidenceObject
	if idx < len(p.rows) {
		wire = evView(p.rows[idx])
		row = evDecode(p.rows[idx])
	}
	mode := asText(p.input["mode"])
	if confirmation {
		name := asText(row["arm"])
		if row == nil {
			if idx%2 == 0 {
				name = "A"
			} else {
				name = "B"
			}
		}
		mode = asText(asObject(p.input["modes"])[name])
	}
	m := capacityMeasurement{mode: mode, rate: math.NaN(), issues: appendIssues([]string{}, row["issues"])}
	summary := wire.child("httpSummary")
	runs, _ := summary.list("runs")
	var run evidenceObject
	var raw viewObject
	if len(runs) == 1 {
		candidate := evDecode(runs[0])
		if evidenceFields(candidate, evidenceObject{"caseId": p.input["caseId"], "model": "open", "repeat": 0.0, "ratePerSecond": p.input["ratePerSecond"]}) {
			run, raw = candidate, evView(runs[0])
		}
	}
	verified, environment, driver, resources := row["rawVerified"] == true, row["runtimeArtifactsConsistent"] == true, row["driverVerified"] == true, row["resourcesVerified"] == true
	evidence := evRecord("raw environment driverLifecycle resources", verified, environment, driver, resources)
	var counts, rates, pressure any
	if run == nil {
		m.issues = append(m.issues, "CAPACITY_HTTP_RUN_MISSING_OR_AMBIGUOUS")
	} else {
		m.rate = evidenceNumber(run, "correctCompletedInWindowPerSecond")
		correct := math.Round(m.rate * evidenceNumber(run, "durationMs") / 1000)
		m.issues = appendIssues(m.issues, run["issues"])
		if correct < evNumber(policy, "analysis.goodput.minimumObservations") {
			m.issues = append(m.issues, "CAPACITY_GOODPUT_OBSERVATIONS_INSUFFICIENT")
		}
		if row["expectedMode"] != mode {
			m.issues = append(m.issues, "CAPACITY_POINT_MODE_DIFFER")
		}
		counts = evRecord("scheduled sent completed correct failed dropped late outcomes correctCompletedInWindow correctCompletedAfterWindow",
			run["scheduled"], run["sent"], run["completed"], run["correct"], run["failed"], run["dropped"], run["late"], raw["counts"], correct, evidenceNumber(run, "correct")-correct)
		rates = recordedRates(run)
		pressure = slices.ContainsFunc(asList(run["issues"]), func(v any) bool { return strings.Contains(asText(v), "driver-pressure") })
	}
	correct := evAt(row, "httpSummary.gates.correctness") == "passed"
	m.verified = run != nil && verified && evAt(row, "httpSummary.gates.sampleAccounting") == "passed" && correct && row["expectedMode"] == mode && capacityFinite(m.rate)
	m.valid = row["status"] == "ok" && verified && environment && driver && resources && len(m.issues) == 0 && correct && run != nil && capacityFinite(m.rate)
	m.issues = uniqueStudyIssues(m.issues)
	if confirmation && row != nil && (mode == "" || row["expectedMode"] != mode) {
		m.issues = append(m.issues, "CONFIRMATION_ARM_MODE_DIFFER")
		m.valid = false
	}
	latency := m.latency(asObject(run["correctEndToEndMs"]), policy)
	status := "missing"
	if row["status"] != nil {
		status = asText(row["status"])
	}
	values := evidenceObject{"runId": row["runId"], "arm": row["arm"], "blockId": row["blockId"], "status": status, "measurementValid": m.valid, "rawCountVerified": m.verified,
		"evidence": evidence, "rawManifestSha256": summary["rawManifestSha256"], "correctCompletedInWindowPerSecond": run["correctCompletedInWindowPerSecond"], "latency": latency, "counts": counts,
		"durationMs": run["durationMs"], "elapsedWithDrainMs": run["elapsedWithDrainMs"], "rates": rates, "driver": raw["driver"], "driverPressureObserved": pressure,
		"headroom": "unknown", "warmupStable": nil, "observerCost": "unknown", "slo": m.slo(policy, policyWire), "issues": m.issues, "capacityQualified": false}
	if confirmation {
		values["mode"] = mode
	}
	m.wire = orderedObjectJSON(values, "runId arm blockId status measurementValid rawCountVerified evidence rawManifestSha256 correctCompletedInWindowPerSecond latency counts durationMs elapsedWithDrainMs rates driver driverPressureObserved headroom warmupStable observerCost slo issues capacityQualified mode")
	return m
}

func capacityMedian(values []float64) float64 {
	slices.Sort(values)
	mid := len(values) / 2
	if len(values)%2 == 1 {
		return values[mid]
	}
	return (values[mid-1] + values[mid]) / 2
}

type capacitySeries struct {
	wire                                      json.RawMessage
	id, evidenceID, caseID, mode, aggregation string
	rate, median                              float64
	count                                     int
	valid                                     bool
}

func (s *capacitySeries) aggregate(arms []capacityMeasurement, issues []string, single, confirmation bool) (json.RawMessage, json.RawMessage, json.RawMessage) {
	metrics := make([]float64, 0, len(arms))
	diagnostic := len(arms) == s.count && s.count > 0
	for _, arm := range arms {
		metrics = append(metrics, arm.rate)
		issues = append(issues, arm.issues...)
		diagnostic = diagnostic && arm.verified && capacityFinite(arm.rate)
	}
	aggregation := "median-of-all-predeclared-arm-correct-completion-rates; no pooling"
	missing := "unavailable-incomplete-or-invalid-point"
	qAgg := "median-of-arm-quantiles; not-a-pooled-request-quantile"
	if single {
		aggregation = "single-observation-correct-completion-rate; unconfirmed"
		qAgg = "single-observation-request-quantile"
	}
	if confirmation {
		aggregation = "median-of-all-independent-confirmation-arms-in-this-mode; no pooling-or-exploration-fallback"
		qAgg = "median-of-mode-specific-arm-quantiles; not-a-pooled-request-quantile"
		missing = "unavailable-incomplete-invalid-or-independence-unknown"
	}
	var median, low, high any
	if (s.valid || diagnostic) && len(metrics) > 0 {
		s.median = capacityMedian(metrics)
		median, low, high = s.median, metrics[0], metrics[len(metrics)-1]
	}
	s.aggregation = aggregation
	const stats = "median minimum maximum aggregation"
	throughput := evRecord(stats, nil, nil, nil, missing)
	if s.valid {
		throughput = evRecord(stats, median, low, high, aggregation)
	}
	var diagnosticOutput json.RawMessage
	if confirmation {
		status := "unavailable"
		var value any
		if diagnostic {
			status, value = "diagnostic-only", median
		}
		diagnosticOutput = evRecord("status qualification median", status, false, value)
	} else if diagnostic {
		diagnosticOutput = evRecord("status qualification median minimum maximum aggregation issues", "diagnostic-only", false, median, low, high, aggregation, uniqueStudyIssues(issues))
	} else {
		diagnosticOutput = evRecord("status qualification median minimum maximum reason", "unavailable", false, nil, nil, nil, "incomplete-or-unverified-raw-correct-counts")
	}
	latency := newGraphState()
	for _, q := range studyPercentiles {
		status := "unknown"
		var value any
		list := []float64{}
		if s.valid {
			for _, arm := range arms {
				if n, ok := arm.quantiles[q]; ok {
					list = append(list, n)
				}
			}
		}
		if len(list) > 0 && len(list) == len(arms) {
			status, value = "descriptive", capacityMedian(list)
		}
		latency.set(q, evRecord("status value aggregation", status, value, qAgg))
	}
	return throughput, latency.wire(), diagnosticOutput
}
