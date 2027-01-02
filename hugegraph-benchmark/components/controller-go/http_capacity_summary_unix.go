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

import "encoding/json"

func (p *capacityPolicy) estimate(total capacityStudyBudget, modes, n int) json.RawMessage {
	single := p.Version == 2
	count := evidenceObject{"cases": 11, "modes": modes, "rates": len(p.Rates), "points": n, "pairs": 2 * n, "arms": total.Arms, "httpRuns": total.Arms, "preflightRequests": total.Arms, "postcheckRequests": total.Arms}
	if single {
		count["pairs"] = 0
		count["targetStarts"] = total.Arms
		count["independentObservations"] = n
	}
	e := newGraphState()
	e.set("schemaVersion", 1)
	e.set("confidence", "low")
	e.set("normalEtaMilliseconds", nil)
	e.set("counts", orderedObjectJSON(count, "cases modes rates points pairs arms httpRuns preflightRequests postcheckRequests targetStarts independentObservations"))
	e.set("fixedBaselineMilliseconds", total.Fixed)
	e.set("requiredComparisonSafetyMilliseconds", total.Required)
	e.set("declaredComparisonSafetyMilliseconds", total.Declared)
	e.set("controllerAllowanceMilliseconds", total.Controller)
	if c := p.Continuation; c != nil {
		doc, _ := readGraphState(p.wire.get("continuation"))
		e.set("continuation", orderedObjectJSON(evidenceObject{"mode": doc.get("mode"), "perPointVerificationMaximumMilliseconds": c.MaxVerificationMilliseconds,
			"perPointVerificationCleanupMilliseconds": 10000, "perPointOwnedCleanupCheckMilliseconds": 30000, "perPointDeclaredUnitCheckMilliseconds": 20000,
			"perPointWorkByteReservation": c.MaxVerificationBytes, "reservedForAllPoints": true},
			"mode perPointVerificationMaximumMilliseconds perPointVerificationCleanupMilliseconds perPointOwnedCleanupCheckMilliseconds perPointDeclaredUnitCheckMilliseconds perPointWorkByteReservation reservedForAllPoints"))
	}
	safety := total.Safety
	if single && p.BudgetMode == "total" {
		safety = p.StudyBudgets.MaxTotalMilliseconds
	}
	e.set("safetyUpperBoundMilliseconds", safety)
	if single {
		e.set("stageSumMaximumMilliseconds", total.Safety)
		e.set("budgetMode", p.BudgetMode)
		e.set("totalDeadlineMilliseconds", p.StudyBudgets.MaxTotalMilliseconds)
		e.set("minimumBudgetMilliseconds", total.Minimum)
		e.set("cleanupReserveMilliseconds", 100000)
		e.set("overhead", "Startup, verification, analysis and cleanup are variable; stage maxima are not an ETA")
		e.set("historicalReference", json.RawMessage(`{"status":"unavailable-for-this-configuration","confidence":"low"}`))
	}
	e.set("basis", []string{"Actual child comparison estimates are summed; no fixed timeout is presented as a normal ETA", "Confirmation is a separately frozen future plan and is not included in the exploration budget", "All planned points remain reserved even if later rates will be stopped; no automatic scope reduction"})
	return e.wire()
}

func (p *capacityPolicy) stopRules() json.RawMessage {
	r := newGraphState()
	if p.Continuation != nil {
		r.set("implementation", "verified-case-range-v1")
		r.set("legacyWhenAbsent", "whole-study-stop")
		r.set("localStopScope", "case-all-selected-modes")
		r.set("confirmation", "whole-study-stop")
		r.set("verificationBudget", p.wire.get("continuation"))
		r.set("ownedCleanup", "exact recorded CIDs absent on the same observed Docker daemon and socket before advancing")
		r.set("targetCapacityUpperBound", "unknown")
	}
	r.set("order", "case-then-mode-then-strictly-increasing-rate; sequential points and arms")
	r.set("globalStop", []string{"cancellation", "unknown-submission-identity", "cleanup-or-ownership-failure", "source-runtime-or-plan-lock-drift", "whole-study-budget-exhaustion"})
	if p.Continuation == nil {
		r.set("localStopScope", "case-and-mode")
	}
	r.set("localStopPrerequisites", "Complete sealed evidence, valid environment/runtime and explained original quality symptoms; task failed alone is insufficient")
	r.set("localStop", []string{"driver-pressure: higher rates unexecuted; target capacity unknown", "predeclared SLO failure only if supplied; no invented SLO"})
	r.set("invalidBoundary", []string{"wrong-answer", "decode-or-validator-error", "unattributed-timeout-or-transport-error"})
	r.set("unexecuted", "Retain every planned point and arm in the denominator with a reason; compare modes only on shared actual points")
	r.set("retry", "Never resubmit a dispatched point; a new attempt requires a new frozen plan")
	return r.wire()
}
func (s *capacityStudy) summary(binding json.RawMessage, points []json.RawMessage, budget capacityStudyBudget) (json.RawMessage, error) {
	p := s.policy
	doc, err := readGraphState(binding)
	if err != nil {
		return nil, err
	}
	encoded, err := prettyHTTPDocument(binding)
	if err != nil {
		return nil, err
	}
	plan := newGraphState()
	plan.set("schemaVersion", p.Version)
	plan.set("kind", "http-capacity-plan")
	plan.set("id", asText(s.project.project.values["id"])+"-"+p.ID)
	plan.set("phase", "exploration")
	if p.Version == 2 {
		plan.set("budgetMode", p.BudgetMode)
		plan.set("totalDeadlineMilliseconds", p.StudyBudgets.MaxTotalMilliseconds)
		plan.set("cleanupReserveMilliseconds", 100000)
		plan.set("minimumBudgetMilliseconds", budget.Minimum)
	}
	plan.set("scope", p.wire.get("scope"))
	plan.set("policy", p.wire.wire())
	plan.set("policySha256", doc.get("policySha256"))
	plan.set("projectSha256", doc.get("projectSha256"))
	plan.set("bindingSha256", evidenceSHA(encoded))
	plan.set("sourceSnapshots", doc.get("sourceSnapshots"))
	plan.set("suite", doc.get("suite"))
	modes := s.modes()
	plan.set("modes", modes)
	plan.set("points", points)
	plan.set("pointCount", len(points))
	plan.set("expectedArms", budget.Arms)
	confirmation, err := readGraphState(p.wire.get("confirmation"))
	if err != nil {
		return nil, err
	}
	confirmation.set("implemented", false)
	confirmation.set("plannedPoints", []any{})
	confirmation.set("budgetIncluded", false)
	confirmation.set("rule", "Freeze a separate confirmation plan before new observations; candidate and eligible adjacent tested rates, four balanced independent pairs per point")
	mode := "A/A in the selected mode"
	if len(modes) > 1 {
		mode = "New forward-embedded balanced comparison at shared safe observed rates; confirm distinct per-mode extrema separately"
	}
	confirmation.set("modeComparison", mode)
	plan.set("confirmation", confirmation.wire())
	plan.set("stopRules", p.stopRules())
	plan.set("estimate", p.estimate(budget, len(modes), len(points)))
	plan.set("budgets", orderedObjectJSON(evidenceObject{
		"point": p.wire.get("pointBudgets"), "controller": p.wire.get("controllerBudgets"), "study": p.wire.get("studyBudgets"),
		"reservedEvidenceBytes": budget.Evidence, "temporaryPointBytes": temporaryCapacityPointBytes, "maxWorkingPlanBytes": p.StudyBudgets.MaxPlanBytes + temporaryCapacityPointBytes,
	}, "point controller study reservedEvidenceBytes temporaryPointBytes maxWorkingPlanBytes"))
	resources, err := capacityResources(s.project.Target, s.project.Sources["runtime"].data.raw, p.wire.wire(), binding, points)
	if err != nil {
		return nil, err
	}
	plan.set("resources", resources)
	plan.set("engineeringGates", json.RawMessage(`{"driverHeadroom":"pending-independent-calibration","warmupStability":"unknown","observerCost":"pending-independent-calibration","correctCompleteEvidence":"pending-execution","p99":"minimum-1000-correct-observations-or-unknown"}`))
	scope := "Existing child P50/goodput analysis is descriptive per point; no study-wide certification"
	comparison := "Independent per-mode A/A observations are not a balanced cross-mode A/B comparison"
	if p.Version == 2 {
		scope = "One observation per point; descriptive latency/throughput only, no paired inference or confirmation"
		comparison = "Separate per-mode observations select candidates; independent confirmation retains balanced comparisons"
	}
	plan.set("scoreContract", orderedObjectJSON(evidenceObject{
		"perCaseVector": true, "mixedWorkload": false, "withoutSlo": "curve and independently confirmed highest observed correct throughput; no unconditional capacity claim",
		"withSlo":          "Passing confirmed point is a lower bound; an attributable target SLO-failing higher point with driver headroom can bound an interval",
		"statisticalScope": scope, "exploratoryModeComparison": comparison, "engineeringAcceptanceIndependentOfOptionalStatisticsCertification": true,
	}, "perCaseVector mixedWorkload withoutSlo withSlo statisticalScope exploratoryModeComparison engineeringAcceptanceIndependentOfOptionalStatisticsCertification"))
	for _, name := range []string{"executionReady", "executed", "engineeringAccepted", "statisticsCertified", "performanceAccepted"} {
		plan.set(name, false)
	}
	digest, err := canonicalImportDigest(plan.wire())
	if err != nil {
		return nil, err
	}
	plan.set("planDigest", digest)
	return plan.wire(), nil
}
