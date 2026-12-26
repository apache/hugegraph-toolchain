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
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
)

// Remove only the explicitly mutable host observations and safety limits
// before comparing every remaining experimental parameter.
func confirmationResourceChanges(before, after evidenceObject) (json.RawMessage, error) {
	changes := []json.RawMessage{}
	for _, field := range []string{
		"settings.budget.wallSeconds", "settings.jvmObservation.parser.timeoutMs", "settings.jvmObservation.parser.maxOutputBytes", "settings.jvmObservation.parser.maxWindows",
		"runtime.driver.wallSeconds", "runtime.collector.durationMs", "runtime.collector.maxSamples", "runtime.collector.maxOutputBytes",
		"environment.hostBootId", "environment.coRunningJobs", "runtime.sourceRoot"} {
		n := strings.LastIndexByte(field, '.')
		path, key := field[:n], field[n+1:]
		a, b := asObject(evAt(before, path)), asObject(evAt(after, path))
		x, hasX := a[key]
		y, hasY := b[key]
		if !hasX && !hasY {
			continue
		}
		if !strings.HasPrefix(field, "environment.") && field != "runtime.sourceRoot" {
			if !evInt(x, -maxJSSafeInteger) || !evInt(y, -maxJSSafeInteger) || y.(float64) < x.(float64) {
				return nil, confirmationFault("RESOURCE_DRIFT", evRecord("field", field))
			}
		}
		if hasX != hasY || !reflect.DeepEqual(x, y) {
			change := newGraphState()
			change.set("field", field)
			if hasX {
				change.set("before", x)
			}
			if hasY {
				change.set("after", y)
			}
			changes = append(changes, change.wire())
		}
		delete(a, key)
		delete(b, key)
	}
	if !reflect.DeepEqual(before, after) {
		return nil, confirmationFault("RESOURCE_DRIFT", evRecord("allowed", "only declared safety-cap increases, runtime sourceRoot, fresh boot/coRunningJobs evidence"))
	}
	return jsJSON(changes)
}

func (v *confirmationInputs) resources() error {
	a, b := evidenceObject{}, evidenceObject{}
	for _, role := range presetSourceRoles {
		data, err := confirmationFile(filepath.Join(v.source.root, "project", role+".json"))
		if err != nil {
			return err
		}
		src := v.project.Sources[role]
		if role == "build" {
			if !bytes.Equal(data, src.Raw) {
				return confirmationFault("BUILD_DRIFT", nil)
			}
			continue
		}
		next := src.data.raw
		if role == "settings" {
			next = v.settings
		}
		a[role], b[role] = evDecode(data), evDecode(next)
	}
	var err error
	v.changes, err = confirmationResourceChanges(a, b)
	return err
}
func (v *confirmationInputs) summary(selection json.RawMessage, points []json.RawMessage) (json.RawMessage, error) {
	request, binding, plan := evView(v.request), evView(v.binding), evView(v.source.plan)
	budgets := v.admission.Budgets
	study := budgets.Study
	n := int64(len(points))
	declared := n * budgets.Point.MaxTotalMilliseconds
	controller := n*budgets.Controller.PerPointMilliseconds + budgets.Controller.TotalMilliseconds
	safety := declared + controller
	evidence := n*budgets.Point.MaxTotalEvidenceBytes + study.MaxPlanBytes + temporaryCapacityPointBytes
	var baseline, settled, required int64
	for _, point := range points {
		var data struct {
			Estimate struct {
				FixedBaselineMilliseconds    struct{ Total, IncludingSettleTotal int64 }
				SafetyUpperBoundMilliseconds int64
			}
		}
		if err := json.Unmarshal(point, &data); err != nil {
			return nil, err
		}
		baseline += data.Estimate.FixedBaselineMilliseconds.Total
		settled += data.Estimate.FixedBaselineMilliseconds.IncludingSettleTotal
		required += data.Estimate.SafetyUpperBoundMilliseconds
	}
	minimum, ceiling := safety, safety
	v2 := v.admission.SchemaVersion == 2
	if v2 && v.admission.BudgetMode == "total" {
		minimum = settled + 160000
		ceiling = study.MaxTotalMilliseconds
	}
	if minimum > study.MaxTotalMilliseconds {
		return nil, confirmationFault("STUDY_TIME_BUDGET", evRecord("required changedParameters", minimum, []string{}))
	}
	if evidence > study.MaxEvidenceBytes {
		return nil, confirmationFault("STUDY_EVIDENCE_BUDGET", evRecord("evidence changedParameters", evidence, []string{}))
	}
	var resources json.RawMessage
	if n > 0 {
		policy := plan.child("policy")
		limits := evRecord("http pointBudgets analysis", policy["http"], request.child("budgets")["point"], policy["analysis"])
		var err error
		resources, err = capacityResources(v.project.Target, v.project.Sources["runtime"].data.raw, limits, v.binding, points)
		if err != nil {
			return nil, err
		}
	}
	bound, err := prettyHTTPDocument(v.binding)
	if err != nil {
		return nil, err
	}
	payload := newGraphState()
	payload.set("schemaVersion", v.admission.SchemaVersion)
	payload.set("kind", "http-capacity-confirmation-plan")
	if v2 {
		payload.set("budgetMode", v.admission.BudgetMode)
		payload.set("totalDeadlineMilliseconds", study.MaxTotalMilliseconds)
		payload.set("cleanupReserveMilliseconds", 100000)
		payload.set("minimumBudgetMilliseconds", minimum)
	}
	payload.set("phase", "confirmation")
	payload.set("id", request["id"])
	payload.set("scope", "all-eleven-single-case")
	binding.copyTo(payload, "exploration requestSha256 projectSha256")
	payload.set("bindingSha256", evidenceSHA(bound))
	plan.copyTo(payload, "suite modes policy")
	payload.set("selection", selection)
	payload.set("points", points)
	payload.set("pointCount", n)
	payload.set("expectedArms", n*8)
	payload.set("sourceSnapshots", binding["sourceSnapshots"])
	payload.set("resourceChanges", v.changes)
	payload.set("resources", resources)
	modes, _ := plan.list("modes")
	rows, _ := evView(selection).list("selections")
	counts := evRecord("cases modes selectionRows comparisons pairs arms", 11, len(modes), len(rows), n, n*4, n*8)
	e := newGraphState()
	e.set("schemaVersion", 1)
	e.set("confidence", "low")
	e.set("normalEtaMilliseconds", nil)
	e.set("counts", counts)
	e.set("fixedBaselineMilliseconds", evRecord("total", baseline))
	e.set("requiredComparisonSafetyMilliseconds", required)
	e.set("declaredComparisonSafetyMilliseconds", declared)
	e.set("controllerAllowanceMilliseconds", controller)
	e.set("safetyUpperBoundMilliseconds", ceiling)
	if v2 {
		e.set("stageSumMaximumMilliseconds", safety)
		e.set("budgetMode", v.admission.BudgetMode)
		e.set("totalDeadlineMilliseconds", study.MaxTotalMilliseconds)
		e.set("minimumBudgetMilliseconds", minimum)
		e.set("cleanupReserveMilliseconds", 100000)
		e.set("overhead", "Startup, verification, analysis and cleanup are variable; stage maxima are not an ETA")
		e.set("historicalReference", evRecord("status confidence", "unavailable-for-this-configuration", "low"))
	}
	e.set("sourceReviewMaximumMilliseconds", request.child("sourceReview")["maxMilliseconds"])
	e.set("basis", []string{"Actual four-pair child comparisons; no unknown startup overhead is an ETA", "Every selected comparison remains reserved; no parameter is silently reduced"})
	payload.set("estimate", e.wire())
	budgetDoc, err := readGraphState(request["budgets"])
	if err != nil {
		return nil, err
	}
	budgetDoc.set("reservedEvidenceBytes", evidence)
	budgetDoc.set("temporaryPointBytes", temporaryCapacityPointBytes)
	payload.set("budgets", budgetDoc.wire())
	payload.set("scoreContract", evRecord("aggregation candidate withoutSlo withSlo", "median-of-all-independent-confirmation-arm-correct-completion-rates; no exploration fallback", "a safe adjacent confirmation point may exceed the exploratory candidate", "independently confirmed highest observed correct throughput, no unconditional capacity claim", "SLO status must be independently proven under the inherited policy; unknown remains unknown"))
	for _, flag := range []string{"executionReady", "executed", "engineeringAccepted", "statisticsCertified", "performanceAccepted"} {
		payload.set(flag, false)
	}
	digest, err := canonicalImportDigest(payload.wire())
	if err != nil {
		return nil, err
	}
	payload.set("planDigest", digest)
	return payload.wire(), nil
}
