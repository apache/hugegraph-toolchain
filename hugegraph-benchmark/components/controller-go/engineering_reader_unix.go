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

import "slices"

func engineeringReader(id string, report, conditions evidenceObject) engineeringPart {
	p := missingEngineeringPart(id, "evidence-not-provided")
	p.Conditions, p.Method = conditions, "new-independent-raw-reader"
	limits := report["limits"]
	if limits == nil {
		limits = report["limitations"]
	}
	p.Limits = engineeringStrings(limits)
	for k, v := range asObject(report["references"]) {
		if k != "inputSha256" && evSHA(v) {
			p.Digests[k] = v
		}
	}
	count := 16
	complete := report["plannedArms"] == 16.
	switch id {
	case "knownRegression":
		complete = complete && report["plannedPairs"] == 8. && report["verifiedArms"] == 16.
	case "observerCost":
		complete = complete && report["plannedCaseRuns"] == 48.
	case "driverHeadroom":
		count = 12
		complete = report["plannedPhysicalArms"] == 12. && report["verifiedPhysicalArms"] == 12. && report["plannedCaseCells"] == 36.
	}
	issues := asList(evAt(report, "verification.issues"))
	complete = complete && report["kind"] == gateProtocols[engineeringProtocols[id]].kind() && evAt(report, "verification.valid") == true && evAt(report, "verification.inputClosureStable") == true && issues != nil && len(issues) == 0
	runs, hashes := []string{}, []string{}
	for _, arm := range asList(report["arms"]) {
		runs = append(runs, evText(arm, "runId"))
		if v := evAt(arm, "rawManifestSha256"); evSHA(v) {
			hashes = append(hashes, asText(v))
		}
		complete = complete && evAt(arm, "valid") == true
	}
	p.Digests["rawManifestSha256s"] = hashes
	p.Verified = complete && len(runs) == count && len(hashes) == count && len(uniqueStudyIssues(runs)) == count
	if !p.Verified {
		p.Limits = append(p.Limits, "Independent raw/lifecycle verification or the complete original arm denominator is unavailable.")
		if id == "driverHeadroom" {
			p.partialHeadroom(report)
		}
		return p
	}
	p.Gates["independent-clean-measurement-windows"] = evidenceObject{"status": "passed", "reason": "Original exact declared-job commands, modes, lifecycle and nonoverlapping arms verified; scoped producer evidence only."}
	switch id {
	case "knownRegression":
		p.knownDetection(report)
	case "driverHeadroom":
		p.completeHeadroom(report)
	case "observerCost":
		p.observerMeasurement(report)
	}
	return p
}
func cleanEngineeringCell(c any, pairs float64) bool {
	return evAt(c, "observedPairs") == pairs && len(asList(evAt(c, "issues"))) == 0 && len(asList(evAt(c, "warnings"))) == 0
}
func (p *engineeringPart) knownDetection(report evidenceObject) {
	cells := asList(evAt(report, "analysis.cells"))
	complete := evidenceFields(asObject(evAt(report, "detection.metric")), evidenceObject{"id": "end-to-end-p99", "relativeBudget": 0.05, "absoluteBudget": 5., "minimumObservations": 1000.}) && len(cells) == 1 && cleanEngineeringCell(cells[0], 8)
	for _, a := range asList(report["arms"]) {
		complete = complete && evInt(evAt(a, "observations"), 1000)
	}
	if complete {
		if report["status"] == "passed" && evAt(report, "detection.status") == "detected" && evNumber(report, "detection.intervals.relative.low") > 0.05 && evNumber(report, "detection.intervals.absolute.low") > 5 {
			p.Status = "passed"
		} else if report["status"] == "failed" {
			p.Status = "failed"
		}
	}
	p.Gates["known-regression-detection"] = evidenceObject{"status": p.Status, "reason": "Only the preregistered forward arithmetic sleep10 E2E-P99 control at 5% AND5ms; no added all-case or1ms requirement."}
}
func (p *engineeringPart) completeHeadroom(report evidenceObject) {
	cells, pairs := asList(report["cells"]), asList(report["p99Comparisons"])
	seen := map[string]bool{}
	complete, checks := len(cells) == 36, len(pairs) == 36
	warm := []string{}
	for _, v := range cells {
		cell := asObject(v)
		name := asText(cell["caseId"])
		seen[asText(cell["cellId"])+":"+name] = true
		complete = complete && cell["evidenceValid"] == true && evNumber(cell, "observations") >= 1000 && slices.Contains(representativeCases, name)
		ts := asList(cell["transitions"])
		checks = checks && cell["qualityStatus"] == "passed" && cell["pressureStatus"] == "passed" && len(ts) == 2
		metrics := []string{}
		for _, t := range ts {
			checks = checks && evAt(t, "status") == "passed"
			metrics = append(metrics, evText(t, "metric"))
		}
		if len(ts) == 2 && slices.Contains(metrics, "correctResponseMs.p50") && slices.Contains(metrics, "correctResponseMs.p95") {
			for _, t := range ts {
				warm = append(warm, engineeringState(evAt(t, "status")))
			}
		} else {
			warm = append(warm, "unknown", "unknown")
		}
	}
	complete = complete && len(seen) == 36
	for _, pair := range pairs {
		checks = checks && evAt(pair, "status") == "passed"
	}
	if report["status"] == "failed" {
		p.Status = "failed"
	} else if complete && checks && report["status"] == "passed" && report["limitedScopeEngineeringAccepted"] == true {
		p.Status = "passed"
	}
	p.Gates["driver-headroom"] = evidenceObject{"status": p.Status, "reason": "Original complete headroom002 criterion bundle, including all preregistered rates; no failed high-rate arm removed."}
	status := "unknown"
	if complete && len(warm) == 72 {
		status = engineeringConsensus(warm)
	}
	p.Gates["warmup-stability"] = evidenceObject{"status": status, "reason": "Existing last-two-warmup/first-two-measurement response-P50/P95 transition checks only; full measurement steady state is unassessed."}
}
func (p *engineeringPart) observerMeasurement(report evidenceObject) {
	groups := asList(report["groups"])
	ok := report["evidenceVerified"] == true && report["scopedCostMeasured"] == true && len(groups) == 2 && evFind(groups, "id", "J") != nil && evFind(groups, "id", "C") != nil
	for _, group := range groups {
		cells := asList(evAt(group, "analysis.cells"))
		ok = ok && evAt(group, "usable") == true && evAt(group, "plannedPairs") == 4. && evAt(group, "plannedMetrics") == 6. && len(cells) == 6
		for _, cell := range cells {
			ok = ok && cleanEngineeringCell(cell, 4) && jsTruthy(evAt(cell, "bootstrapIntervals"))
		}
	}
	if ok {
		p.Status = "passed"
	}
	p.Gates["observer-and-validator-cost"] = evidenceObject{"status": p.Status, "reason": "Three-case conditional costs effectively measured and disclosed; nonzero cost does not fail this gate, and JVM/collector effects are not additive."}
}
