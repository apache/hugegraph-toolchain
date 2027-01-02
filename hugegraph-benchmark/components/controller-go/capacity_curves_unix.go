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
	"slices"
	"strings"
)

func (r *capacityRecord) projection(policy evidenceObject, wire viewObject, single, confirmation bool) (json.RawMessage, []capacitySeries, bool, error) {
	p := r.input
	rows := r.rows
	expected := int(evidenceNumber(p, "expectedArms"))
	if confirmation && (expected != 8 || p["comparison"] != "aa" && p["comparison"] != "forward-embedded") {
		return nil, nil, false, evIssue("CONFIRMATION_ARM_DENOMINATOR")
	}
	if expected < 1 || expected > 8 {
		return nil, nil, false, evIssue("CAPACITY_REPORT_PLAN_SCOPE")
	}
	issues := slices.Concat(r.issues, r.reviewIssues)
	valid, allArms := r.reverified, true
	arms := make([]capacityMeasurement, expected)
	serialized := make([]json.RawMessage, expected)
	for i := range arms {
		arms[i] = r.arm(i, policy, wire, confirmation)
		serialized[i] = arms[i].wire
		allArms = allArms && arms[i].valid
	}
	var reference any
	if r.source != "" {
		reference = r.source
	}
	point := newGraphState()
	r.plan.copyTo(point, "id index caseId")
	s := capacitySeries{id: r.id, caseID: asText(p["caseId"]), mode: asText(p["mode"]), rate: evidenceNumber(p, "ratePerSecond"), count: expected}
	slo := "unknown"
	if policy["slo"] == nil {
		slo = "not-requested"
	}
	if !confirmation {
		if single && expected != 1 || !single && expected != 4 {
			issues = append(issues, "CAPACITY_OBSERVATION_DESIGN_DIFFER")
		}
		if len(rows) != expected {
			issues = append(issues, "CAPACITY_ARM_DENOMINATOR_INCOMPLETE")
		}
		if len(rows) > 0 && !allArms {
			issues = append(issues, "CAPACITY_ARM_MEASUREMENT_INVALID")
		}
		valid = valid && allArms && len(issues) == 0
		s.valid = valid
		r.plan.copyTo(point, "mode ratePerSecond comparisonPlanDigest")
		point.set("executionDirectory", reference)
		point.set("status", r.status)
		point.set("measurementValid", valid)
		point.set("capacityQualified", false)
		point.set("issues", uniqueStudyIssues(issues))
		point.set("expectedArms", expected)
		point.set("arms", serialized)
		throughput, latency, diagnostic := s.aggregate(arms, issues, single, false)
		point.set("throughput", throughput)
		point.set("diagnosticObservedThroughput", diagnostic)
		point.set("latency", latency)
		point.set("slo", slo)
		point.set("headroom", "unknown")
		point.set("warmupStable", nil)
		point.set("observerCost", "unknown")
		point.set("confirmation", "not-implemented")
		s.wire = point.wire()
		return s.wire, []capacitySeries{s}, valid, nil
	}
	if len(rows) != 8 {
		issues = append(issues, "CONFIRMATION_ARM_DENOMINATOR_INCOMPLETE")
	}
	ids := map[string]bool{}
	pairs := map[string]string{}
	for _, raw := range rows {
		row := evView(raw)
		ids[reportInputString(row["runId"])] = true
		key := reportInputString(row["blockId"])
		pairs[key] += reportInputString(row["arm"])
	}
	complete := len(ids) == 8 && len(pairs) == 4
	for _, pair := range pairs {
		complete = complete && (pair == "AB" || pair == "BA")
	}
	if !complete {
		issues = append(issues, "CONFIRMATION_PAIR_IDENTITIES_INCOMPLETE")
	}
	if !r.independent && !slices.ContainsFunc(issues, func(v string) bool { return strings.HasPrefix(v, "CONFIRMATION_") }) {
		issues = append(issues, "CONFIRMATION_INDEPENDENCE_UNKNOWN")
	}
	valid = valid && allArms && len(issues) == 0 && r.independent
	r.plan.copyTo(point, "ratePerSecond comparison modes sourcePoints comparisonPlanDigest")
	point.set("executionDirectory", reference)
	point.set("status", r.status)
	point.set("expectedArms", expected)
	point.set("arms", serialized)
	point.set("measurementValid", valid)
	point.set("confirmationEligible", valid)
	point.set("independence", r.independence)
	point.set("issues", uniqueStudyIssues(issues))
	point.set("capacityQualified", false)
	base := point.wire()
	var series []capacitySeries
	for _, mode := range uniqueStudyIssues([]string{evText(p, "modes.A"), evText(p, "modes.B")}) {
		m := s
		m.mode, m.id, m.evidenceID = mode, r.id+"-"+mode, r.id
		m.count = 4
		if p["comparison"] == "aa" {
			m.count = 8
		}
		subset := []capacityMeasurement{}
		fields := []json.RawMessage{}
		for _, arm := range arms {
			if arm.mode == mode {
				subset = append(subset, arm)
				fields = append(fields, arm.wire)
			}
		}
		m.valid = valid && len(subset) == m.count
		resolution := "unknown"
		if m.valid {
			resolution = "independently-remeasured-descriptive"
		}
		throughput, latency, diagnostic := m.aggregate(subset, nil, false, true)
		row, err := readGraphState(base)
		if err != nil {
			return nil, nil, false, err
		}
		row.set("id", m.id)
		row.set("evidencePointId", m.evidenceID)
		row.set("mode", mode)
		row.set("arms", fields)
		row.set("expectedArms", m.count)
		row.set("measurementValid", m.valid)
		row.set("confirmationEligible", m.valid)
		row.set("throughput", throughput)
		row.set("latency", latency)
		row.set("diagnosticObservedThroughput", diagnostic)
		row.set("slo", slo)
		row.set("confirmation", resolution)
		row.set("headroom", "unknown")
		row.set("warmupStable", nil)
		row.set("observerCost", "unknown")
		m.wire = row.wire()
		series = append(series, m)
	}
	return base, series, valid, nil
}

func capacityGroup(caseID, mode, slo string, points []capacitySeries, selection json.RawMessage) (json.RawMessage, error) {
	ids := []string{}
	var best *capacitySeries
	for i := range points {
		p := &points[i]
		if p.caseID != caseID || p.mode != mode {
			continue
		}
		ids = append(ids, p.id)
		if p.valid && (best == nil || p.median > best.median || p.median == best.median && p.rate < best.rate) {
			best = p
		}
	}
	var confirmed, highest json.RawMessage
	result := newGraphState()
	result.set("caseId", caseID)
	result.set("mode", mode)
	if selection != nil {
		result.set("selection", selection)
	}
	result.set("pointIds", ids)
	reason := "no-complete-valid-point"
	if selection != nil {
		reason = "no-complete-independent-valid-confirmation-point; no-exploration-fallback"
		if best != nil {
			confirmed = evRecord("status pointId modePointId ratePerSecond correctRequestsPerSecond armCount aggregation capacityQualified headroom warmupStable observerCost", "descriptive-independent-confirmation", best.evidenceID, best.id, best.rate, best.median, best.count, best.aggregation, false, "unknown", nil, "unknown")
		}
		result.set("confirmedHighest", confirmed)
		highest = confirmed
	} else if best != nil {
		highest = evRecord("status pointId ratePerSecond correctRequestsPerSecond aggregation", "unconfirmed", best.id, best.rate, best.median, best.aggregation)
	}
	if highest == nil {
		highest = evRecord("status pointId correctRequestsPerSecond reason", "unavailable", nil, nil, reason)
	}
	result.set("highestObserved", highest)
	if selection == nil {
		result.set("confirmedHighest", nil)
	}
	result.set("capacityQualified", false)
	result.set("sloCapacity", evRecord("status", slo))
	return result.wire(), nil
}

func projectCapacity(plan viewObject, records []*capacityRecord, source json.RawMessage) (*graphState, int, error) {
	confirmation := source != nil
	policy := evDecode(plan["policy"])
	policyWire := plan.child("policy")
	single := !confirmation && policy["schemaVersion"] == 2.0
	var modes, caseIDs []string
	_ = json.Unmarshal(plan["modes"], &modes)
	_ = json.Unmarshal(plan.child("suite")["caseIds"], &caseIDs)
	selection, _ := plan.child("selection").list("selections")
	if confirmation {
		if reportInputString(plan["kind"]) != "http-capacity-confirmation-plan" || reportInputString(plan["phase"]) != "confirmation" || len(records) > 66 || len(caseIDs) != 11 || len(uniqueStudyIssues(caseIDs)) != 11 || len(modes) < 1 || len(modes) > 2 || len(selection) != 11*len(modes) {
			return nil, 0, evIssue("CONFIRMATION_REPORT_PLAN_SCOPE")
		}
	} else if reportInputString(plan["kind"]) != "http-capacity-plan" || reportInputString(plan["phase"]) != "exploration" || len(records) < 11 || len(records) > 352 {
		return nil, 0, evIssue("CAPACITY_REPORT_PLAN_SCOPE")
	}
	if single && (string(plan["schemaVersion"]) != "2" || evAt(policy, "exploration.mode") != "single-run" || evAt(policy, "exploration.runs") != 1.0) {
		return nil, 0, evIssue("CAPACITY_REPORT_OBSERVATION_DESIGN")
	}
	points, modePoints, curves := []json.RawMessage{}, []json.RawMessage{}, []json.RawMessage{}
	var series []capacitySeries
	valid := 0
	for _, r := range records {
		row, items, ok, err := r.projection(policy, policyWire, single, confirmation)
		if err != nil {
			return nil, 0, err
		}
		points = append(points, row)
		series = append(series, items...)
		if ok {
			valid++
		}
	}
	slo := "unknown"
	if policy["slo"] == nil {
		slo = "not-requested"
	}
	for _, caseID := range caseIDs {
		for _, mode := range modes {
			var selected json.RawMessage
			if confirmation {
				for _, item := range selection {
					if evidenceFields(evDecode(item), evidenceObject{"caseId": caseID, "mode": mode}) {
						selected = item
						break
					}
				}
				if selected == nil {
					return nil, 0, evIssue("CONFIRMATION_SELECTION_DENOMINATOR")
				}
			}
			group, err := capacityGroup(caseID, mode, slo, series, selected)
			if err != nil {
				return nil, 0, err
			}
			curves = append(curves, group)
		}
	}
	kind, algorithm := "http-capacity-report", "capacity-curves-v1"
	limits := []string{
		"Exploration alone is unconfirmed; task success is not evidence validity",
		"No pooled request quantiles, mixed workload score or summed database QPS",
		"No independent driver headroom, stable warmup or observer-cost acceptance",
		"SLO rate denominators are undeclared; no SLO capacity or attributable upper boundary is established",
		"Per-point paired statistics remain descriptive; no study-wide false-positive certification",
	}
	if single {
		algorithm = "capacity-curves-v2-single-run"
		limits[4] = "One observation per point; no paired inference, confirmation or study-wide certification"
	}
	if confirmation {
		kind, algorithm = "http-capacity-confirmation-report", "capacity-confirmation-v1"
		limits = []string{
			"Only new confirmation arms contribute to the mode-specific descriptive score; exploration never fills failed observations",
			"A/A uses all eight arms; balanced cross-mode comparisons use four actual arms per mode",
			"Independence unknown, original quality failures and missing arms prevent confirmation",
			"No SLO capacity, sustainable limit, driver-headroom acceptance, warmup/observer qualification or statistical certification",
		}
	}
	result := newGraphState()
	result.set("schemaVersion", 1)
	result.set("kind", kind)
	result.set("algorithm", algorithm)
	plan.copyTo(result, "phase planDigest")
	if confirmation {
		result.set("explorationPlanDigest", plan.child("exploration")["planDigest"])
		plan.copyTo(result, "suite modes selection")
	} else {
		plan.copyTo(result, "policySha256 suite modes")
	}
	result.set("plannedPoints", len(records))
	if confirmation {
		result.set("expectedArms", len(records)*8)
	} else {
		result.set("expectedArms", plan["expectedArms"])
	}
	result.set("validPoints", valid)
	result.set("evidenceValid", len(records) > 0 && valid == len(records))
	result.set("points", points)
	if confirmation {
		for _, item := range series {
			modePoints = append(modePoints, item.wire)
		}
		result.set("modePoints", modePoints)
	}
	result.set("curves", curves)
	if confirmation {
		result.set("sourceIndependence", source)
	}
	result.set("engineeringAccepted", false)
	result.set("statisticsCertified", false)
	result.set("performanceAccepted", false)
	result.set("limits", limits)
	return result, valid, nil
}
