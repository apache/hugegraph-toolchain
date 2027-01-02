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
	"fmt"
	"maps"
	"regexp"
	"strings"
)

var partialArmID = regexp.MustCompile(`^hhr-[a-f0-9]{16}-$`)
var partialQuality = regexp.MustCompile(`^(warmup|measurement):(request-errors-or-wrong-answers|dropped-arrivals|request-budget-exhausted|cancelled|no-correct-results)$`)

// A partial run may identify a failure only when it can be reconstructed
// from a distinct, verified physical arm on the original registered grid.
func (p *engineeringPart) partialHeadroom(report evidenceObject) {
	protocol := gateProtocols["driver-headroom"]
	refs := asObject(report["references"])
	if !evidenceFields(report, evidenceObject{"kind": protocol.kind(), "operationVersion": protocol.operation, "plannedPhysicalArms": 12., "plannedCaseCells": 36.}) || evAt(report, "verification.valid") != false || evAt(report, "verification.inputClosureStable") != true || !evSame(evAt(report, "verification.issues"), []string{}) || evAt(report, "registration.verified") != true || refs["sourceSelectionSha256"] != calibrationSourceSelection || refs["assessmentCriteriaSha256"] != headroomCriteria {
		return
	}
	for _, key := range strings.Fields("planLockSha256 executionSpecSha256 assessmentBindingSha256 preDispatchLaunchRecordSha256 controllerStartEvidenceSha256") {
		if !evSHA(refs[key]) {
			return
		}
	}
	arms, grid := asList(report["arms"]), headroomGrid()
	if len(arms) != len(grid) {
		return
	}
	verified, seen := map[string]evidenceObject{}, map[string]bool{}
	wires := []json.RawMessage{}
	missingArms, missingCells := []evidenceObject{}, []evidenceObject{}
	for i, item := range arms {
		point, arm := grid[i], asObject(item)
		wire, _ := jsJSON(arm)
		wires = append(wires, wire)
		run := asText(arm["runId"])
		issues, cells := asList(arm["issues"]), asList(arm["cells"])
		if !evidenceFields(arm, evidenceObject{"cellId": point.ID, "blockId": point.Block, "ratePerSecond": float64(point.Rate), "driverCpus": float64(point.CPUs)}) || !strings.HasSuffix(run, point.ID) || !partialArmID.MatchString(strings.TrimSuffix(run, point.ID)) || issues == nil {
			return
		}
		if arm["valid"] != true {
			if arm["valid"] != false || len(issues) == 0 || (arm["cells"] != nil && (cells == nil || len(cells) != 0)) {
				return
			}
			missingArms = append(missingArms, evidenceObject{"runId": run, "cellId": point.ID, "issues": issues})
			continue
		}
		digest := asText(arm["rawManifestSha256"])
		if len(issues) != 0 || !evSHA(digest) || seen[digest] || len(cells) != len(representativeCases) {
			return
		}
		for n, c := range cells {
			if evAt(c, "caseId") != representativeCases[n] || evAt(c, "physicalArmRunId") != run || evAt(c, "runId") != fmt.Sprintf("r%04d", n+1) || !evInt(evAt(c, "observations"), 0) {
				return
			}
		}
		verified[run], seen[digest] = arm, true
	}
	if len(verified) == len(arms) || report["verifiedPhysicalArms"] != float64(len(verified)) {
		return
	}
	summary := evDecode(assessHeadroom(wires, nil).wire())
	if !evSame(report["cells"], summary["cells"]) || !evSame(report["p99Comparisons"], summary["p99Comparisons"]) {
		return
	}
	source := func(cell evidenceObject) evidenceObject {
		arm := verified[asText(cell["physicalArmRunId"])]
		return evidenceObject{"physicalArmRunId": arm["runId"], "cellId": arm["cellId"], "caseId": cell["caseId"], "runId": cell["runId"], "rawManifestSha256": arm["rawManifestSha256"]}
	}
	failures := []evidenceObject{}
	cells := asList(summary["cells"])
	for _, v := range cells {
		cell := asObject(v)
		if cell["evidenceValid"] != true {
			missingCells = append(missingCells, evidenceObject{"cellId": cell["cellId"], "caseId": cell["caseId"]})
			continue
		}
		failures = append(failures, headroomFailures(cell, source(cell))...)
	}
	for _, v := range asList(summary["p99Comparisons"]) {
		comparison := asObject(v)
		if comparison["status"] != "failed" {
			continue
		}
		key := "driverCpus"
		if comparison["kind"] == "cpu-sensitivity" {
			key = "blockId"
		}
		sources := []evidenceObject{}
		for _, row := range cells {
			c := asObject(row)
			if c["evidenceValid"] == true && c["caseId"] == comparison["caseId"] && c["ratePerSecond"] == comparison["ratePerSecond"] && c[key] == comparison[key] && evNumber(c, "observations") >= 1000 {
				sources = append(sources, source(c))
			}
		}
		if len(sources) == 2 {
			f := maps.Clone(comparison)
			f["criterion"], f["metric"], f["gateIds"], f["sources"] = "p99-consistency", "correctEndToEndMs.p99", []string{"driver-headroom"}, sources
			failures = append(failures, f)
		}
	}
	p.Observed = evidenceObject{"kind": "verified-partial-headroom-negatives", "plannedPhysicalArms": 12, "verifiedPhysicalArms": len(verified), "plannedCaseCells": 36, "verifiedCaseCells": len(cells) - len(missingCells), "missingArms": missingArms, "missingCells": missingCells, "passedGatesGranted": false}
	p.Failures = &failures
	for _, id := range []string{"driver-headroom", "warmup-stability"} {
		state := "unknown"
		if p.observedFailure(id, "") {
			state = "failed"
			p.Status = state
		}
		p.Gates[id] = evidenceObject{"status": state, "reason": "Matched independently verified headroom arm/cell negatives retained; incomplete original denominator grants no passed gate."}
	}
}

func headroomFailures(cell, source evidenceObject) []evidenceObject {
	failures := []evidenceObject{}
	add := func(criterion string, details evidenceObject) {
		details["caseId"], details["criterion"], details["sources"] = cell["caseId"], criterion, []evidenceObject{source}
		gates := []string{"driver-headroom"}
		if criterion == "warmup-transition" {
			gates = append(gates, "warmup-stability")
		}
		details["gateIds"] = gates
		failures = append(failures, details)
	}
	if cell["qualityStatus"] == "failed" {
		symptoms := []string{}
		for _, v := range asList(cell["originalIssues"]) {
			if partialQuality.MatchString(asText(v)) {
				symptoms = append(symptoms, asText(v))
			}
		}
		if len(symptoms) > 0 {
			add("http-quality", evidenceObject{"symptoms": symptoms})
		}
	}
	if cell["pressureStatus"] == "failed" {
		for _, phase := range asList(cell["wholePhaseDriver"]) {
			name := evText(phase, "phase")
			if name != "warmup" && name != "measurement" {
				continue
			}
			for _, metric := range []string{"averageCpuCores", "eventLoopUtilization"} {
				x := evNumber(phase, metric)
				if x > 0.8 && (metric != "eventLoopUtilization" || x <= 1) {
					add("driver-pressure", evidenceObject{"phase": name, "metric": metric, "observed": x, "maximum": 0.8})
				}
			}
		}
	}
	transitions := asList(cell["transitions"])
	if evSame(evListField(transitions, "metric"), []string{"correctResponseMs.p50", "correctResponseMs.p95"}) {
		for _, t := range transitions {
			result := evDecode(headroomTolerance(evNumber(t, "reference"), evNumber(t, "candidate"), false))
			result["metric"] = evText(t, "metric")
			if result["status"] == "failed" && evSame(result, t) {
				add("warmup-transition", result)
			}
		}
	}
	return failures
}
