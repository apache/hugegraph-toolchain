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

func headroomTolerance(a, b float64, symmetric bool) json.RawMessage {
	if !capacityFinite(a) || !capacityFinite(b) {
		return evRecord("status difference budget", "unknown", nil, nil)
	}
	ref := a
	if symmetric {
		ref = math.Min(a, b)
	}
	delta, budget := math.Abs(a-b), math.Max(1, 0.1*ref)
	status := "passed"
	if delta > budget {
		status = "failed"
	}
	return evRecord("status difference budget reference candidate", status, delta, budget, a, b)
}

func headroomCell(run evidenceObject, physical string, raw json.RawMessage) json.RawMessage {
	phases := asList(evDecode(raw)["phases"])
	wires, _ := evView(raw).list("phases")
	shape := evSame(evListField(phases, "name"), []string{"warmup", "measurement"})
	complete, counts, qualityFailed := shape, shape, false
	missingPressure, pressureFailed := false, false
	driver := []json.RawMessage{}
	for i, v := range phases {
		p := asObject(v)
		windows := asList(p["windows"])
		n := 3
		if i > 0 {
			n = 12
		}
		complete = complete && evNumber(p, "durationMs") == float64(n*10000) && p["phaseEndedEarly"] == false && len(windows) == n
		for j, w := range windows {
			complete = complete && evidenceFields(asObject(w), evidenceObject{"index": float64(j), "startMs": float64(j * 10000), "endMs": float64((j + 1) * 10000)})
		}
		for _, key := range []string{"errors", "dropped", "late", "correct", "records"} {
			value := evAt(p, "totals."+key)
			counts = counts && evInt(value, 0)
			if key != "correct" && key != "records" {
				qualityFailed = qualityFailed || evNumber(p, "totals."+key) > 0
			}
		}
		cpu, elu := evNumber(p, "driverWholePhase.averageCpuCores"), evNumber(p, "driverWholePhase.eventLoopUtilization")
		if math.IsNaN(cpu) || math.IsNaN(elu) {
			missingPressure = true
		} else if cpu > 0.8 || elu > 0.8 {
			pressureFailed = true
		}
		row := newGraphState()
		row.set("phase", p["name"])
		if i < len(wires) {
			if d, e := readGraphState(evView(wires[i])["driverWholePhase"]); e == nil {
				row.assign(d)
			}
		}
		row.set("eluDerivation", "source-bound-recorded-utilization; raw active/idle unavailable")
		driver = append(driver, row.wire())
	}
	qualityFailed = counts && qualityFailed || evNumber(run, "failed") > 0 || evNumber(run, "dropped") > 0 || evNumber(run, "late") > 0
	issues := asList(run["issues"])
	unexplained := issues == nil
	for _, v := range issues {
		reason := asText(v)
		if strings.HasSuffix(reason, ":driver-pressure-observed") {
			pressureFailed = true
		} else {
			unexplained = true
		}
		for _, key := range []string{"request-errors-or-wrong-answers", "dropped-arrivals", "request-budget-exhausted", "cancelled", "no-correct-results"} {
			if strings.HasSuffix(reason, ":"+key) {
				qualityFailed = true
			}
		}
	}
	pressure, quality, coverage := "unknown", "unknown", "unknown"
	if pressureFailed {
		pressure = "failed"
	} else if complete && !missingPressure {
		pressure = "passed"
	}
	if qualityFailed {
		quality = "failed"
	} else if complete && counts && evNumber(run, "correct") >= 1000 && !unexplained {
		quality = "passed"
	}
	if complete {
		coverage = "complete"
	}
	transitions := []json.RawMessage{}
	for _, metric := range []string{"correctResponseMs.p50", "correctResponseMs.p95"} {
		value := func(phase, index int) float64 {
			window := gateItem(gateItem(phases, phase)["windows"], index)
			if !complete || !(evNumber(window, "metrics.correctResponseMs.count") >= 50) {
				return math.NaN()
			}
			return evNumber(window, "metrics."+metric)
		}
		result := newGraphState()
		result.set("metric", metric)
		tolerance := headroomTolerance((value(0, 1)+value(0, 2))/2, (value(1, 0)+value(1, 1))/2, false)
		evView(tolerance).copyTo(result, "status difference budget reference candidate")
		transitions = append(transitions, result.wire())
	}
	return evRecord("runId physicalArmRunId caseId p99 observations qualityStatus pressureStatus transitions wholePhaseDriver correctCompletedInWindowPerSecond originalIssues windowCompleteness", run["id"], physical, run["caseId"], evAt(run, "correctEndToEndMs.p99"), run["correct"], quality, pressure, transitions, driver, run["correctCompletedInWindowPerSecond"], issues, coverage)
}

type headroomKey struct {
	caseID, block string
	rate, cpu     int
}

func assessHeadroom(arms []json.RawMessage, issues []string) *graphState {
	full := len(arms) == 12 && len(issues) == 0
	byCell := map[string]map[string]json.RawMessage{}
	for _, arm := range arms {
		v := evView(arm)
		if string(v["valid"]) != "true" {
			full = false
			continue
		}
		id := reportInputString(v["cellId"])
		rows, _ := v.list("cells")
		byCell[id] = map[string]json.RawMessage{}
		for _, data := range rows {
			byCell[id][reportInputString(evView(data)["caseId"])] = data
		}
	}
	lookup := map[headroomKey]evidenceObject{}
	cells, pairs := []json.RawMessage{}, []json.RawMessage{}
	states := []string{}
	for _, point := range headroomGrid() {
		for _, name := range representativeCases {
			field := evRecord("blockId ratePerSecond driverCpus cellId caseId", point.Block, point.Rate, point.CPUs, point.ID, name)
			row, _ := readGraphState(field)
			data := byCell[point.ID][name]
			if len(data) > 0 {
				values, _ := readGraphState(data)
				row.assign(values)
				body := evDecode(data)
				lookup[headroomKey{name, point.Block, point.Rate, point.CPUs}] = body
				states = append(states, asText(body["qualityStatus"]), asText(body["pressureStatus"]))
				transitions := asList(body["transitions"])
				if evSame(evListField(transitions, "metric"), []string{"correctResponseMs.p50", "correctResponseMs.p95"}) {
					for _, v := range transitions {
						states = append(states, evText(v, "status"))
					}
				} else {
					states = append(states, "unknown")
				}
			} else {
				full = false
			}
			row.set("evidenceValid", len(data) > 0)
			cells = append(cells, row.wire())
		}
	}
	for _, name := range representativeCases {
		for _, rate := range headroomRates {
			value := func(block string, cpu int) float64 {
				v := lookup[headroomKey{name, block, rate, cpu}]
				if !(evNumber(v, "observations") >= 1000) {
					return math.NaN()
				}
				return evNumber(v, "p99")
			}
			compare := func(kind, key string, group any, a, b float64) {
				row := newGraphState()
				row.set("kind", kind)
				row.set("caseId", name)
				row.set("ratePerSecond", rate)
				row.set(key, group)
				diff := evView(headroomTolerance(a, b, true))
				diff.copyTo(row, "status difference budget reference candidate")
				states = append(states, reportInputString(diff["status"]))
				pairs = append(pairs, row.wire())
			}
			for _, block := range headroomBlocks {
				compare("cpu-sensitivity", "blockId", block, value(block, 1), value(block, 2))
			}
			for _, cpu := range []int{1, 2} {
				compare("between-block-repeat", "driverCpus", cpu, value("b01", cpu), value("b02", cpu))
			}
		}
	}
	status := "unknown"
	if slices.Contains(states, "failed") {
		status = "failed"
	} else if full && !slices.ContainsFunc(states, func(s string) bool { return s != "passed" }) {
		status = "passed"
	}
	result, _ := readGraphState(evRecord("status limitedScopeEngineeringAccepted plannedPhysicalArms plannedCaseCells cells p99Comparisons measurementSteadyState statisticalEquivalenceAccepted empiricalFalsePositiveCertification inferenceAccepted performanceAccepted", status, status == "passed", 12, 36, cells, pairs, "unassessed", false, "optional-independent", false, false))
	return result
}
