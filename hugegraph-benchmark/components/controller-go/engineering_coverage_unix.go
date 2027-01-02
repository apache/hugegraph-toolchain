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
	"context"
	"slices"
	"strings"
)

// A content lock says which parameters were fixed. These comparisons
// separately identify where the calibrated procedure actually applies.
type engineeringDifferences struct {
	mismatch, unknown []evidenceObject
}

func newEngineeringDifferences() *engineeringDifferences {
	return &engineeringDifferences{[]evidenceObject{}, []evidenceObject{}}
}
func engCompact(v any) evidenceObject {
	s := evidenceObject{"sha256": evHash(v)}
	if b, err := jsJSONLine(v, true); err == nil && len(b) <= 1024 {
		s["value"] = v
	}
	return s
}
func (d *engineeringDifferences) missing(id, field, reason string) {
	d.unknown = append(d.unknown, evidenceObject{"contributionId": id, "field": field, "reason": reason})
}
func engAbsent(v any) bool {
	switch x := v.(type) {
	case []any:
		return x == nil
	case evidenceObject:
		return x == nil
	}
	return v == nil
}
func (d *engineeringDifferences) compare(id, field string, formal any, measured []any) {
	if engAbsent(formal) || len(measured) == 0 || slices.ContainsFunc(measured, engAbsent) {
		d.missing(id, field, "Explicit verified fields are unavailable; no value is inferred")
		return
	}
	for _, v := range measured {
		if evSame(formal, v) {
			return
		}
	}
	samples := []evidenceObject{}
	for _, v := range measured {
		samples = append(samples, engCompact(v))
	}
	d.mismatch = append(d.mismatch, evidenceObject{"contributionId": id, "field": field, "formal": engCompact(formal), "calibrated": samples})
}
func engineeringCoverage(ctx context.Context, base, formal evidenceObject, parts []engineeringPart) error {
	blocking := newEngineeringDifferences()
	disclosures := []evidenceObject{}
	aaSelected := false
	for _, p := range parts {
		if (p.ID == "aa005" || p.ID == "repeatabilityAa") && p.Gates["repeatability-aa"] != nil {
			aaSelected = true
		}
	}
	for _, p := range parts {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := p.ID
		if !p.Verified {
			if aaSelected && (id == "aa005" || id == "repeatabilityAa") && p.Conditions == nil && len(p.Gates) == 0 {
				continue
			}
			blocking.missing(id, "contribution", "Original raw evidence was not independently verified")
			continue
		}
		scoped := blocking
		if id == "knownRegression" {
			scoped = newEngineeringDifferences()
		}
		p.compareConditions(formal, blocking, scoped)
		if scoped != blocking {
			status := p.Status
			if g := p.Gates["known-regression-detection"]; g != nil {
				status = asText(g["status"])
			}
			disclosures = append(disclosures, evidenceObject{"contributionId": id, "kind": "fixed-method-positive-control", "blocking": false, "gateId": "known-regression-detection", "originalGateStatus": status, "originalScope": p.Scope, "differences": scoped.mismatch, "unknownConditions": scoped.unknown, "interpretation": "The fixed arithmetic sleep control checks method sensitivity at its original load. Its workload, modes, windows and observer settings need not equal the formal benchmark. It grants no per-case, embedded, headroom or observer-cost coverage. Common build, host and measurement-code anchors remain blocking comparisons."})
		}
	}
	base["mismatches"], base["unknownConditions"], base["methodControlDisclosures"] = blocking.mismatch, blocking.unknown, disclosures
	return nil
}
func (p engineeringPart) compareConditions(formal evidenceObject, common, scope *engineeringDifferences) {
	id, conditions := p.ID, p.Conditions
	current := asObject(formal["profile"])
	profiles := []any{}
	for _, item := range asList(conditions["profiles"]) {
		if profile := evAt(item, "value"); profile != nil {
			profiles = append(profiles, profile)
		}
	}
	for _, pair := range [][2]string{{"modes", "mode"}, {"caseIds", "caseIds"}} {
		values := engineeringStrings(p.Scope[pair[0]])
		requested := engineeringStrings(formal["modes"])
		if pair[0] == "caseIds" {
			requested = engineeringStrings(evListField(current["cases"], "id"))
		}
		choices := []any{}
		for _, v := range values {
			choices = append(choices, v)
		}
		for _, key := range requested {
			if !slices.Contains(values, key) {
				scope.compare(id, pair[1], key, choices)
			}
			if pair[0] == "caseIds" {
				measured := []any{}
				for _, profile := range profiles {
					for _, item := range asList(evAt(profile, "cases")) {
						if evAt(item, "id") == key {
							measured = append(measured, item)
						}
					}
				}
				scope.compare(id, "case."+key, evFind(current["cases"], "id", key), measured)
			}
		}
	}
	const benchmark = "suiteId version bundleSha256"
	const load = "model ratePerSecond concurrency maxInFlight maxStartDelayMs"
	benchmarks, loads, clocks := []any{}, []any{}, []any{}
	for _, v := range profiles {
		benchmarks = append(benchmarks, engSelect(evAt(v, "benchmark"), benchmark))
		clocks = append(clocks, jsTruthy(evAt(v, "clockReference")))
		for _, item := range asList(evAt(v, "loads")) {
			loads = append(loads, engSelect(item, load))
		}
	}
	scope.compare(id, "benchmark", engSelect(current["benchmark"], benchmark), benchmarks)
	for _, item := range asList(current["loads"]) {
		scope.compare(id, "load."+evText(item, "id"), engSelect(item, load), loads)
	}
	for _, key := range strings.Fields("warmupMs durationMs requestTimeoutMs drainMs repeats maxRequestsPerPhase maxResponseBytes maxTraceBytes responseEncoding serviceChecks") {
		scope.compare(id, "profile."+key, current[key], evListField(profiles, key))
	}
	enabled := jsTruthy(current["clockReference"])
	scope.compare(id, "profile.clockReferenceEnabled", enabled, clocks)
	if enabled {
		scope.compare(id, "profile.clockReference", current["clockReference"], evListField(profiles, "clockReference"))
	}
	common.compare(id, "build.distributionMembers", engFiles(formal["build"], false), []any{engFiles(evAt(conditions, "build.value"), false)})
	variants := engVariants(conditions, id == "observerCost")
	scope.compare(id, "target.resources-and-jvm", engSettings(formal["settings"]), variants.settings)
	common.compare(id, "host.static", engHost(formal["environment"]), []any{engHost(evAt(conditions, "environment.value"))})
	scope.compare(id, "driver.declared-resources-and-collector", engRuntime(formal["runtime"]), variants.runtime)
	selected, measured := engFiles(formal["sourceSelection"], true), engFiles(evAt(conditions, "sourceSelection.value"), true)
	for _, path := range engineeringMeasurement {
		common.compare(id, "measurement.componentDigest."+path, evFind(selected, "path", path), []any{evFind(measured, "path", path)})
	}
	scope.missing(id, "measurement.nodeExecutableSha256", "Comparison plans do not independently establish the actual Node executable digest")
	scope.missing(id, "target.javaExecutableSha256", "A javaHome path is not an independent Java executable digest")
	scope.compare(id, "observer.actual-collector-switch-and-per-arm-driver-resources", engDeclared(formal), variants.tuples)
}
