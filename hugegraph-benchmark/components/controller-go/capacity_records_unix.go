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
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
)

func readCapacityRecords(plan viewObject, raw []byte, confirmation bool) ([]*capacityRecord, error) {
	input := evDecode(raw)
	if !evOnly(input, "schemaVersion kind planDigest points") {
		return nil, evIssue("CAPACITY_REPORT_FIELDS")
	}
	planned, err := plan.list("points")
	if err != nil || planned == nil || (!confirmation && (reportInputString(plan["kind"]) != "http-capacity-plan" || len(planned) > 352)) || (confirmation && (reportInputString(plan["kind"]) != "http-capacity-confirmation-plan" || reportInputString(plan["phase"]) != "confirmation" || len(planned) > 66)) {
		return nil, evIssue("CAPACITY_REPORT_PLAN_SCOPE")
	}
	if !evidenceFields(input, evidenceObject{"schemaVersion": 1.0, "kind": "http-capacity-execution-set", "planDigest": reportInputString(plan["planDigest"])}) || asList(input["points"]) == nil || len(asList(input["points"])) > len(planned) {
		return nil, evIssue("CAPACITY_EXECUTION_SET_IDENTITY")
	}
	records := make([]*capacityRecord, len(planned))
	byID := map[string]*capacityRecord{}
	for i, wire := range planned {
		point := evDecode(wire)
		r := &capacityRecord{id: asText(point["id"]), input: point, plan: evView(wire), status: "not-started", issues: []string{"CAPACITY_POINT_NOT_STARTED"}}
		records[i], byID[r.id] = r, r
	}
	for _, item := range asList(input["points"]) {
		row := asObject(item)
		if !evOnly(row, "id executionDirectory") {
			return nil, evIssue("CAPACITY_REPORT_FIELDS")
		}
		rec := byID[asText(row["id"])]
		path := asText(row["executionDirectory"])
		if rec == nil || rec.source != "" || !validPairedText(path, 4096) || strings.ContainsRune(path, 0) {
			return nil, evIssue("CAPACITY_EXECUTION_SET_POINT")
		}
		rec.source, rec.issues = path, []string{}
	}
	return records, nil
}

func (r *capacityRecord) load(ctx context.Context, base string, confirmation bool) error {
	var err error
	r.dir, err = filepath.EvalSymlinks(resolveStudyFile(base, r.source))
	if err != nil {
		return err
	}
	data, err := capacityReportRead(ctx, filepath.Join(r.dir, "execution.json"), 8<<20)
	if err != nil {
		return err
	}
	end, err := capacityReportRead(ctx, filepath.Join(r.dir, "terminal.json"), 8<<20)
	if err != nil {
		return err
	}
	r.executionSHA, r.terminalSHA = evidenceSHA(data), evidenceSHA(end)
	lock, err := capacityReportRead(ctx, filepath.Join(r.dir, "execution.lock.json"), 8<<20)
	if err != nil {
		return err
	}
	r.lockSHA = evidenceSHA(lock)
	ex, term := evDecode(data), evDecode(end)
	count := 4
	if confirmation {
		count = 8
	}
	start, e1 := calibrationTime(ex["registeredMonotonicNs"])
	finish, e2 := calibrationTime(term["finishedMonotonicNs"])
	receipts := asList(ex["receipts"])
	if !matchesString(studyID, ex["executionId"]) || receipts == nil || len(receipts) > count || !evStrings(ex, "hostBootId") || e1 != nil || e2 != nil || finish < start {
		return evIssue("CAPACITY_EXECUTION_IDENTITY")
	}
	r.execution = asText(ex["executionId"])
	for _, item := range receipts {
		id, ok := evAt(item, "runId").(string)
		if !ok || len(utf16.Encode([]rune(id))) > 128 {
			return evIssue("CAPACITY_EXECUTION_IDENTITY")
		}
		r.runIDs = append(r.runIDs, id)
	}
	r.start, r.end, r.boot, r.window = start, finish, asText(ex["hostBootId"]), true
	return nil
}
func markReusedRecords(rows []*capacityRecord, keys func(*capacityRecord) []string, code string) {
	seen := map[string]*capacityRecord{}
	for _, r := range rows {
		for _, key := range keys(r) {
			if other := seen[key]; other != nil {
				r.issues = append(r.issues, code)
				other.issues = append(other.issues, code)
			} else {
				seen[key] = r
			}
		}
	}
}
func markCapacityAssociations(rows []*capacityRecord) {
	for _, f := range []func(r *capacityRecord) string{func(r *capacityRecord) string { return r.dir }, func(r *capacityRecord) string { return r.execution }} {
		markReusedRecords(rows, func(r *capacityRecord) []string {
			if v := f(r); v != "" {
				return []string{v}
			}
			return nil
		}, "CAPACITY_EXECUTION_REUSED")
	}
	markReusedRecords(rows, func(r *capacityRecord) []string { return r.runIDs }, "CAPACITY_RUN_REUSED")
	for i, a := range rows {
		for _, b := range rows[i+1:] {
			if !a.window || !b.window || a.boot != b.boot || a.end <= b.start {
				continue
			}
			issue := "CAPACITY_EXECUTION_ORDER_DIFFER"
			if b.end > a.start {
				issue = "CAPACITY_EXECUTION_WINDOWS_OVERLAP"
			}
			a.issues = append(a.issues, issue)
			b.issues = append(b.issues, issue)
		}
	}
}

func markIndependent(rows []*capacityRecord, source evidenceObject) error {
	if !evidenceFields(source, evidenceObject{"schemaVersion": 1.0, "kind": "http-capacity-source-independence"}) || asList(source["executions"]) == nil || asList(source["unavailable"]) == nil {
		return evIssue("CONFIRMATION_SOURCE_RECEIPT")
	}
	for _, r := range rows {
		var bad, unknown []string
		if len(asList(source["unavailable"])) != 0 {
			unknown = append(unknown, "CONFIRMATION_EXPLORATION_TERMINAL_OR_PROOF_UNKNOWN")
		}
		if !r.window || r.boot == "" {
			unknown = append(unknown, "CONFIRMATION_EXECUTION_WINDOW_UNKNOWN")
		}
		for _, src := range asList(source["executions"]) {
			if r.dir != "" && r.dir == evText(src, "actualDirectory") {
				bad = append(bad, "CONFIRMATION_EXPLORATION_DIRECTORY_REUSED")
			}
			if r.execution != "" && r.execution == evText(src, "executionId") {
				bad = append(bad, "CONFIRMATION_EXPLORATION_EXECUTION_REUSED")
			}
			if slices.ContainsFunc(r.runIDs, func(id string) bool { return slices.Contains(asList(evAt(src, "runIds")), any(id)) }) {
				bad = append(bad, "CONFIRMATION_EXPLORATION_RUN_REUSED")
			}
			if slices.ContainsFunc(r.rawIDs, func(id string) bool { return slices.Contains(asList(evAt(src, "rawManifestSha256s")), any(id)) }) {
				bad = append(bad, "CONFIRMATION_EXPLORATION_RAW_REUSED")
			}
			boot := evText(src, "window.boot")
			start, e1 := calibrationTime(evAt(src, "window.start"))
			end, e2 := calibrationTime(evAt(src, "window.end"))
			if boot == "" || e1 != nil || e2 != nil || end < start {
				unknown = append(unknown, "CONFIRMATION_EXPLORATION_WINDOW_UNKNOWN")
				continue
			}
			if !r.window || r.boot == "" {
				continue
			}
			if boot != r.boot {
				unknown = append(unknown, "CONFIRMATION_SOURCE_CLOCK_DOMAIN_UNKNOWN")
				continue
			}
			if r.start < end {
				issue := "CONFIRMATION_PRECEDES_EXPLORATION"
				if r.end > start {
					issue = "CONFIRMATION_EXPLORATION_WINDOWS_OVERLAP"
				}
				bad = append(bad, issue)
			}
		}
		status := "verified"
		if len(bad) != 0 {
			status = "invalid"
		} else if len(unknown) != 0 {
			status = "unknown"
		}
		r.independent = status == "verified"
		issues := uniqueStudyIssues(append(bad, unknown...))
		r.independence = evRecord("status issues scope", status, issues, "locked-controller-identities-and-same-boot-monotonic-execution-windows; no wall-clock inference")
		r.issues = uniqueStudyIssues(append(r.issues, issues...))
	}
	return nil
}

func (r *capacityRecord) accept(ctx context.Context, raw []byte, single bool) error {
	if len(raw) == 0 {
		return evIssue("CAPACITY_POINT_OUTPUT_MISSING")
	}
	v := evView(raw).child("verification")
	if reportInputString(v["planDigest"]) != asText(r.input["comparisonPlanDigest"]) || reportInputString(v["executionLockSha256"]) != r.lockSHA {
		return evIssue("CAPACITY_EXECUTION_CHANGED_DURING_REBUILD")
	}
	for name, digest := range map[string]string{"execution.json": r.executionSHA, "terminal.json": r.terminalSHA} {
		data, err := capacityReportRead(ctx, filepath.Join(r.dir, name), 8<<20)
		if err != nil {
			return err
		}
		if evidenceSHA(data) != digest {
			return evIssue("CAPACITY_EXECUTION_CHANGED_DURING_REBUILD")
		}
	}
	rows, err := v.list("rows")
	if err != nil || rows == nil {
		return evIssue("CAPACITY_POINT_OUTPUT_INVALID")
	}
	r.reverified = string(v["valid"]) == "true"
	var issues []string
	if err := json.Unmarshal(v["globalIssues"], &issues); err != nil {
		return evIssue("CAPACITY_POINT_OUTPUT_INVALID")
	}
	r.reviewIssues = issues
	different := reportInputString(v["kind"]) != "http-observation-evidence-verification" || reportInputString(v["design"]) != "single-observation"
	for _, item := range rows {
		row := evView(item)
		part := newGraphState()
		row.copyTo(part, "runId arm blockId expectedMode status issues rawVerified rawEvidenceSha256 runtimeArtifactsConsistent driverVerified resourcesVerified")
		if sha := reportInputString(row["rawEvidenceSha256"]); sha != "" {
			r.rawIDs = append(r.rawIDs, sha)
		}
		if reportInputString(row["arm"]) != "O" {
			different = true
		}
		if summary := row.child("httpSummary"); summary != nil {
			runs, err := summary.list("runs")
			if err != nil {
				return evIssue("CAPACITY_POINT_OUTPUT_INVALID")
			}
			for i, run := range runs {
				fields, err := readGraphState(run)
				if err != nil {
					return err
				}
				fields.remove("phaseClock")
				runs[i] = fields.wire()
			}
			summary["runs"], err = jsJSON(runs)
			if err != nil {
				return err
			}
			doc := newGraphState()
			summary.copyTo(doc, "rawManifestSha256 gates verdict runs")
			part.set("httpSummary", doc.wire())
		}
		r.rows = append(r.rows, part.wire())
	}
	if single && len(rows) > 0 && different {
		r.reviewIssues = append(r.reviewIssues, "CAPACITY_OBSERVATION_DESIGN_DIFFER")
	}
	r.status = "reverified"
	return nil
}
