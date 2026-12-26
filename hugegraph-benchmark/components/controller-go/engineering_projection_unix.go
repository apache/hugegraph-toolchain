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
	"slices"
	"strings"
)

var engineeringIDs = []string{"aa005", "repeatabilityAa", "knownRegression", "driverHeadroom", "observerCost"}
var engineeringProtocols = map[string]string{"knownRegression": "known-regression", "driverHeadroom": "driver-headroom", "observerCost": "observer-cost"}
var engineeringCases = []string{"scalar-add", "structured-one", "rows-0016", "rows-0256", "rows-4096", "string-0001k", "string-0016k", "string-0064k", "string-0256k", "string-1024k", "string-unicode"}
var engineeringGates = []string{"repeatability-aa", "independent-clean-measurement-windows", "driver-headroom", "observer-and-validator-cost", "known-regression-detection", "warmup-stability", "formal-parameter-freeze"}
var engineeringLimits = []string{
	"Historical A/A005 uses its immutable prior replay chain; current A/A evidence uses a new independent raw rebuild. Neither path changes the original policy.",
	"Three-case driver/warmup and observer evidence does not establish coverage of the other eight cases or 80rps.",
	"Forward evidence does not establish embedded-mode driver headroom or target capacity.",
	"Declared job checks do not prove whole-host exclusivity; d6, background services and VM interference remain disclosed.",
	"JVM/collector conditional costs are not additive; validation and trace remain enabled and their counterfactual cost is unknown.",
	"No fine phase-to-host/JVM clock attribution, statistical certification or performance qualification is granted.",
}

type engineeringPart struct {
	ID         string                    `json:"id"`
	Verified   bool                      `json:"rawVerified"`
	Method     string                    `json:"verificationMethod"`
	Status     string                    `json:"status"`
	Scope      evidenceObject            `json:"scope"`
	Gates      map[string]evidenceObject `json:"gates"`
	Digests    evidenceObject            `json:"evidenceDigests"`
	Conditions evidenceObject            `json:"conditions"`
	Limits     []string                  `json:"limits"`
	Observed   evidenceObject            `json:"observedEvidence,omitempty"`
	Failures   *[]evidenceObject         `json:"observedFailures,omitempty"`
}

func engineeringStrings(v any) []string {
	if out, ok := v.([]string); ok {
		return out
	}
	out := []string{}
	if obj := asObject(v); obj != nil {
		return []string{evString(obj)}
	}
	for _, s := range asList(v) {
		out = append(out, evString(s))
	}
	return out
}
func engineeringState(v any) string {
	if v == "passed" || v == "failed" {
		return asText(v)
	}
	return "unknown"
}

// A verified negative survives missing peers. A positive requires every
// contributing source to cover the requested condition.
func engineeringConsensus(states []string) string {
	if slices.Contains(states, "failed") {
		return "failed"
	}
	if len(states) > 0 && !slices.ContainsFunc(states, func(s string) bool { return s != "passed" }) {
		return "passed"
	}
	return "unknown"
}
func missingEngineeringPart(id, reason string) engineeringPart {
	scope := evidenceObject{"kind": "three-representative-cases", "caseIds": representativeCases, "modes": []string{"forward"}, "ratesPerSecond": []int{10}, "maxInFlight": 4, "warmupMs": 30000, "durationMs": 120000}
	switch id {
	case "aa005":
		scope["kind"], scope["caseIds"] = "full-eleven-aa", engineeringCases
	case "repeatabilityAa":
		scope = evidenceObject{"kind": "current-aa-unavailable", "caseIds": []string{}, "modes": []string{}, "ratesPerSecond": []int{}, "maxInFlight": nil, "warmupMs": nil, "durationMs": nil}
	case "knownRegression":
		scope["kind"], scope["caseIds"], scope["ratesPerSecond"] = "fixed-positive-method-control", []string{"arithmetic-control"}, []int{20}
		scope["warmupMs"], scope["durationMs"] = 10000, 60000
	case "driverHeadroom":
		scope["ratesPerSecond"] = []int{10, 20, 40}
	}
	return engineeringPart{ID: id, Method: "not-verified", Status: "unknown", Scope: scope, Gates: map[string]evidenceObject{}, Digests: evidenceObject{}, Limits: []string{reason}}
}
func (p engineeringPart) observedFailure(gate, caseID string) bool {
	if p.Failures == nil {
		return false
	}
	for _, f := range *p.Failures {
		if (caseID == "" || f["caseId"] == caseID) && slices.Contains(engineeringStrings(f["gateIds"]), gate) {
			return true
		}
	}
	return false
}
func (p engineeringPart) caseState(gate, caseID string) string {
	state := engineeringState(p.Gates[gate]["status"])
	if p.Verified || state == "failed" && p.observedFailure(gate, caseID) {
		return state
	}
	return "unknown"
}
func engineeringIndex(parts []engineeringPart) evidenceObject {
	return evidenceObject{"schemaVersion": 1, "kind": "http-calibration-evidence-index", "policyId": "engineering-v1", "fullElevenCaseIds": engineeringCases, "contributions": parts, "limits": engineeringLimits}
}
func engineeringProjection(parts []engineeringPart, comparison evidenceObject) (evidenceObject, evidenceObject) {
	gates, cases := []evidenceObject{}, []evidenceObject{}
	all, caseStates, modes := []string{}, []string{}, []string{}
	for _, p := range parts {
		if p.Verified {
			modes = append(modes, engineeringStrings(p.Scope["modes"])...)
		}
	}
	slices.Sort(modes)
	for _, id := range engineeringGates {
		sources, states, reasons, limits := []string{}, []string{}, []string{}, []string{}
		scopes, digests := []evidenceObject{}, []evidenceObject{}
		for _, p := range parts {
			g, ok := p.Gates[id]
			if !ok {
				continue
			}
			sources = append(sources, p.ID)
			scopes = append(scopes, p.Scope)
			digests = append(digests, p.Digests)
			limits = append(limits, p.Limits...)
			reason, ok := g["reason"].(string)
			if !ok {
				reason = "Existing reader contribution"
			}
			reasons = append(reasons, reason)
			state := engineeringState(g["status"])
			if !p.Verified && state != "failed" {
				state = "unknown"
			}
			states = append(states, state)
		}
		status, reason := engineeringConsensus(states), strings.Join(reasons, " ")
		if len(sources) == 0 {
			reason = "Verified contribution unavailable."
		}
		if id == "formal-parameter-freeze" {
			status = engineeringState(comparison["status"])
			reason = "Exact comparison/index freeze is distinct from calibrated scope coverage."
		}
		all = append(all, status)
		gates = append(gates, evidenceObject{"id": id, "status": status, "evidenceSources": sources, "scope": scopes, "reason": reason, "evidenceDigests": digests, "limits": uniqueStudyIssues(limits)})
	}
	for _, name := range engineeringCases {
		checks := []evidenceObject{}
		states := []string{}
		for i, id := range engineeringGates {
			coverage := "only listed original modes/rates/resources"
			bySource := []string{}
			for _, p := range parts {
				if _, ok := p.Gates[id]; ok && (id == "known-regression-detection" || slices.Contains(engineeringStrings(p.Scope["caseIds"]), name)) {
					bySource = append(bySource, p.caseState(id, name))
				}
			}
			status := engineeringConsensus(bySource)
			switch id {
			case "formal-parameter-freeze":
				status = all[i]
				coverage = "exact-plan-freeze-only"
			case "known-regression-detection":
				coverage = "fixed-method-control; no per-case target claim"
			}
			states = append(states, status)
			checks = append(checks, evidenceObject{"id": id, "status": status, "coverage": coverage})
		}
		limits := []string{}
		if !slices.Contains(representativeCases, name) {
			limits = append(limits, "No three-representative-case headroom/warmup or observer result establishes this case.")
		}
		status := engineeringConsensus(states)
		caseStates = append(caseStates, status)
		cases = append(cases, evidenceObject{"id": name, "status": status, "gateCoverage": checks, "limits": limits})
	}
	full := "unknown"
	if engineeringConsensus(caseStates) == "passed" && comparison["status"] == "passed" && len(asList(comparison["mismatches"])) == 0 && len(asList(comparison["unknownConditions"])) == 0 {
		full = "passed"
	}
	status := engineeringConsensus(all)
	if status == "passed" && full != "passed" {
		status = "unknown"
	}
	return evidenceObject{"policyId": "engineering-v1", "status": status, "accepted": status == "passed", "gates": gates}, evidenceObject{"cases": cases, "fullElevenStatus": full, "modes": slices.Compact(modes), "higherRates": "unknown", "embeddedMode": "unknown"}
}
