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
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
)

var boundaryPressure = regexp.MustCompile(`^(warmup|measurement):(driver-pressure-observed|dropped-arrivals)$`)

type capacityBoundary struct {
	issues, symptoms []string
	runs, manifests  map[string]bool
}

func (b *capacityBoundary) observe(row, point, policy evidenceObject) {
	id, manifest := asText(row["runId"]), asText(row["rawEvidenceSha256"])
	state := row["status"]
	issues := asList(row["issues"])
	if row["rawVerified"] != true || row["runtimeArtifactsConsistent"] != true || row["driverVerified"] != true || row["resourcesVerified"] != true ||
		id == "" || b.runs[id] || manifest == "" || b.manifests[manifest] || row["expectedMode"] != point["mode"] ||
		(state != "ok" && state != "invalid") || issues == nil || slices.ContainsFunc(issues, func(s any) bool { return s != "HTTP_QUALITY_FAILED" }) ||
		(jsTruthy(row["metricQuality"]) && evAt(row, "metricQuality.status") != "passed") {
		b.issues = append(b.issues, "BOUNDARY_RAW_ENVIRONMENT_OR_QUALITY_UNPROVEN")
	}
	b.runs[id], b.manifests[manifest] = true, true
	report := asObject(row["httpSummary"])
	runs := asList(report["runs"])
	run := gateItem(runs, 0)
	if len(runs) != 1 || evAt(report, "gates.sampleAccounting") != "passed" || evAt(report, "gates.correctness") != "passed" ||
		run == nil || run["caseId"] != point["caseId"] || run["model"] != "open" || run["repeat"] != 0. || run["ratePerSecond"] != point["ratePerSecond"] {
		b.issues = append(b.issues, "BOUNDARY_HTTP_ACCOUNTING_OR_ANSWER_UNPROVEN")
		return
	}
	failures, counts := asList(run["issues"]), asObject(run["counts"])
	pressure, unexplained := false, false
	for _, issue := range failures {
		if boundaryPressure.MatchString(asText(issue)) {
			pressure = true
		} else {
			unexplained = true
		}
	}
	for k, v := range counts {
		if jsTruthy(v) && k != "ok" && k != "scheduler-late" && k != "concurrency-limit" {
			unexplained = true
		}
	}
	latency := evNumber(policy, "analysis.latency.minimumObservations")
	goodput := evNumber(policy, "analysis.goodput.minimumObservations")
	duration, rate := evNumber(run, "durationMs"), evNumber(run, "correctCompletedInWindowPerSecond")
	count := evAt(run, "correctEndToEndMs.count")
	if failures == nil || unexplained || run["failed"] != 0. || counts == nil || counts["ok"] != run["correct"] || run["correct"] != count ||
		!capacityFinite(rate) || !capacityFinite(duration) || duration <= 0 || !(math.Round(rate*duration/1000) >= goodput) || !evInt(count, latency) {
		b.issues = append(b.issues, "BOUNDARY_UNEXPLAINED_FAILURE_OR_SAMPLES")
	}
	if pressure {
		b.symptoms = append(b.symptoms, "driver-range-observed")
	}
	if state == "invalid" && len(failures) == 0 {
		b.issues = append(b.issues, "BOUNDARY_UNEXPLAINED_INVALID_ROW")
	}
	if slo := asObject(policy["slo"]); slo != nil {
		q := asText(slo["endToEndQuantile"])
		if q == "p99" {
			latency = math.Max(1000, latency)
		}
		ms := evNumber(run, "correctEndToEndMs."+q)
		if !evInt(count, latency) || !capacityFinite(ms) {
			b.issues = append(b.issues, "BOUNDARY_SLO_LATENCY_UNKNOWN")
		} else if ms > evNumber(slo, "maxLatencyMs") {
			b.symptoms = append(b.symptoms, "predeclared-latency-slo-exceeded")
		}
	}
}

// The range guard only decides whether to schedule the next registered
// point. Cleanup proof still belongs to the Docker owner after this step.
func projectCapacityBoundary(point, policy, verification evidenceObject) *graphState {
	b := capacityBoundary{runs: map[string]bool{}, manifests: map[string]bool{}}
	rows := asList(verification["rows"])
	expected := 4
	if policy["schemaVersion"] == 2. {
		expected = 1
		if evAt(policy, "exploration.mode") != "single-run" || evAt(policy, "exploration.runs") != 1. || verification["kind"] != "http-observation-evidence-verification" || verification["design"] != "single-observation" ||
			slices.ContainsFunc(rows, func(row any) bool { return evAt(row, "arm") != "O" }) {
			b.issues = append(b.issues, "BOUNDARY_OBSERVATION_DESIGN_DIFFER")
		}
	}
	if evAt(policy, "continuation.schemaVersion") != 1. || evAt(policy, "continuation.mode") != "verified-case-range" {
		b.issues = append(b.issues, "CONTINUATION_NOT_PREREGISTERED")
	}
	if point == nil || len(rows) != expected || point["expectedArms"] != float64(expected) || verification["planDigest"] != point["comparisonPlanDigest"] ||
		!evSame(verification["globalIssues"], []any{}) {
		b.issues = append(b.issues, "BOUNDARY_CONDITION_INCOMPLETE")
	}
	if verification["valid"] != !slices.ContainsFunc(rows, func(row any) bool { return evAt(row, "status") != "ok" }) {
		b.issues = append(b.issues, "BOUNDARY_UNEXPLAINED_VALIDITY")
	}
	for _, v := range rows {
		b.observe(asObject(v), point, policy)
	}
	action := "continue"
	if len(b.issues) > 0 {
		action = "stop-study"
	} else if len(b.symptoms) > 0 {
		action = "stop-case"
	}
	result, _ := readGraphState(evRecord(
		"schemaVersion kind pointId comparisonPlanDigest executionLockSha256 action issues symptoms plannedArms observedArms rawQualityValid cleanupProven targetCapacityUpperBound performanceAccepted scope",
		1, "http-capacity-boundary-projection", point["id"], verification["planDigest"], verification["executionLockSha256"], action, uniqueStudyIssues(b.issues), uniqueStudyIssues(b.symptoms), expected, len(rows), verification["valid"] == true, false, "unknown", false,
		"new exploration only; preserved original quality; owned absence must be checked before advancing"))
	return result
}

func boundaryContainers(dir evidenceRoot, lock, verification evidenceObject) ([]json.RawMessage, error) {
	owned := []json.RawMessage{}
	seen := map[string]bool{}
	for _, row := range asList(verification["rows"]) {
		run := evText(row, "runId")
		for _, pair := range [][2]string{{"driver", "controller/driver-final.json"}, {"target", "environment/container-final.json"}} {
			name := "arms/" + run + "/" + pair[1]
			info, raw, err := dir.document(name, 8<<20)
			if err != nil {
				return nil, err
			}
			member := evFind(lock["files"], "path", name)
			id := asText(info["Id"])
			if !evFileMatches(member, raw) || !evSHA(id) || seen[id] || !evidenceFields(asObject(info["State"]), evidenceObject{"Running": false, "Status": "exited", "ExitCode": 0., "OOMKilled": false}) {
				return nil, evIssue("BOUNDARY_OWNED_IDENTITY")
			}
			owned = append(owned, evRecord("runId role id imageId", run, pair[0], id, info["Image"]))
			seen[id] = true
		}
	}
	return owned, nil
}

func capacityBoundaryWorker(ctx context.Context, dist string, args []string) (string, error) {
	if len(args) != 11 || args[1] != "--plan" || args[3] != "--point" || args[5] != "--execution" || args[7] != "--out" || args[9] != "--max-bytes" ||
		!filepath.IsAbs(args[2]) || !filepath.IsAbs(args[6]) || !filepath.IsAbs(args[8]) {
		return "", evIssue("CAPACITY_REPORT_OPTIONS")
	}
	limit, err := strconv.ParseInt(args[10], 10, 64)
	if err != nil || limit < 1<<20 || limit > 256<<20 {
		return "", evIssue("BOUNDARY_OUTPUT_BUDGET")
	}
	contracts := installedConfigContracts(dist)
	verify := func() (evidenceObject, error) {
		raw, err := verifyCapacity(ctx, dist, args[2], os.Getenv("HGBENCH_NODE"), contracts)
		if err != nil {
			return nil, err
		}
		return evDecode(raw), nil
	}
	verified, err := verify()
	if err != nil {
		return "", err
	}
	plan := asObject(verified["plan"])
	policy := asObject(plan["policy"])
	point := evFind(plan["points"], "id", args[4])
	if plan["phase"] != "exploration" || point == nil || evAt(policy, "continuation.mode") != "verified-case-range" {
		return "", evIssue("BOUNDARY_PREREGISTRATION")
	}
	dir, err := filepath.EvalSymlinks(args[6])
	if err != nil {
		return "", err
	}
	execution := evidenceRoot{ctx, dir}
	lock, raw, err := execution.document("execution.lock.json", 8<<20)
	if err != nil {
		return "", err
	}
	result, err := normalizeStudy(ctx, dist, filepath.Join(args[2], asText(point["comparisonDirectory"])), dir, true)
	if err != nil {
		return "", err
	}
	verification := evDecode(result.Verification)
	if evidenceSHA(raw) != verification["executionLockSha256"] {
		return "", evIssue("BOUNDARY_EXECUTION_CHANGED")
	}
	decision := projectCapacityBoundary(point, policy, verification)
	owned := []json.RawMessage{}
	if reportInputString(decision.get("action")) != "stop-study" {
		owned, err = boundaryContainers(execution, lock, verification)
		if err != nil {
			return "", err
		}
	}
	after, err := execution.bytes("execution.lock.json", 8<<20)
	if err != nil {
		return "", err
	}
	if evidenceSHA(after) != evidenceSHA(raw) {
		return "", evIssue("BOUNDARY_EXECUTION_CHANGED")
	}
	checked, err := verify()
	if err != nil {
		return "", err
	}
	if verified["contentDigest"] != checked["contentDigest"] || verified["planDigest"] != checked["planDigest"] {
		return "", evIssue("BOUNDARY_PLAN_CHANGED")
	}
	decision.set("capacityPlanDigest", plan["planDigest"])
	decision.set("capacityContentDigest", verified["contentDigest"])
	decision.set("ownedContainers", owned)
	data, err := prettyHTTPDocument(decision.wire())
	if err != nil {
		return "", err
	}
	if len(data) > 1<<20 || int64(len(data)) > limit {
		return "", evIssue("BOUNDARY_OUTPUT_BUDGET")
	}
	if err = publishWorkflowBytes(ctx, args[8], data); err != nil {
		return "", err
	}
	return evidenceSHA(data), nil
}
