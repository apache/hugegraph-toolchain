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
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

type capacityReplay struct {
	ctx                                                                         context.Context
	dist, planRoot, inputPath, outputPath, output, lockFile, lockSHA, exhausted string
	timeout, cap, reserved, used, expected                                      int64
	deadline                                                                    time.Time
	confirmation, single, created                                               bool
	records                                                                     []*capacityRecord
	plan                                                                        viewObject
	input, implementation, source, planAudit                                    json.RawMessage
	content                                                                     string
}

func (r *capacityReplay) check() error {
	if errors.Is(r.ctx.Err(), context.DeadlineExceeded) || !time.Now().Before(r.deadline) {
		return evIssue("CAPACITY_REPORT_DEADLINE")
	}
	if r.ctx.Err() != nil {
		return evIssue("CAPACITY_REPORT_CANCELLED")
	}
	return nil
}
func (r *capacityReplay) write(name string, raw []byte) error {
	if err := r.check(); err != nil {
		return err
	}
	if r.used+int64(len(raw))+r.reserved > r.cap {
		return evIssue("CAPACITY_REPORT_BYTE_BUDGET")
	}
	if err := publishWorkflowBytes(r.ctx, filepath.Join(r.output, name), raw); err != nil {
		return err
	}
	r.used += int64(len(raw))
	return nil
}
func (r *capacityReplay) put(name string, doc json.RawMessage) error {
	raw, err := prettyHTTPDocument(doc)
	if err != nil {
		return err
	}
	return r.write(name, raw)
}

func (r *capacityReplay) paths() (string, []string, []string, error) {
	out, err := confirmationCanonical(r.outputPath)
	if err != nil {
		return "", nil, nil, err
	}
	inputs := []string{r.planRoot, r.inputPath}
	for _, rec := range r.records {
		if rec.source != "" {
			real, err := confirmationCanonical(resolveStudyFile(filepath.Dir(r.inputPath), rec.source))
			if err != nil {
				return "", nil, nil, err
			}
			inputs = append(inputs, real)
		}
	}
	var protected []string
	for _, name := range append(slices.Clone(capacitySourceNames), "node_modules") {
		real, err := confirmationCanonical(filepath.Join(filepath.Dir(r.dist), name))
		if err != nil {
			return "", nil, nil, err
		}
		protected = append(protected, real)
	}
	if r.source != nil {
		data := evDecode(r.source)
		for _, key := range []string{"planDirectory", "reportDirectory", "executionSet"} {
			protected = append(protected, reportInputString(r.plan.child("exploration")[key]))
		}
		for _, name := range asList(data["inputDirectories"]) {
			protected = append(protected, asText(name))
		}
	}
	for _, path := range append(slices.Clone(inputs), protected...) {
		if !noStudyOverlap(out, path) {
			return "", nil, nil, evIssue("CAPACITY_REPORT_OUTPUT_OVERLAP")
		}
	}
	return out, inputs, protected, nil
}

func (r *capacityReplay) verifyPlan(original []byte) error {
	temp, err := os.MkdirTemp("", "hgbench-capacity-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	file := filepath.Join(temp, "verified.json")
	action := "__verify-plan"
	if r.confirmation {
		action = "__verify-confirmation-plan"
	}
	command := runCapacityVerifier(r.ctx, []string{action, "--plan", r.planRoot, "--out", file}, max(1, time.Until(r.deadline).Milliseconds()))
	if err = r.check(); err != nil {
		return err
	}
	if command.failure != "" {
		return evIssue(command.failure)
	}
	if command.code != 0 {
		return evIssue("CAPACITY_REPORT_PLAN_VERIFICATION")
	}
	verified, err := capacityReportRead(r.ctx, file, 8<<20)
	if err != nil {
		return err
	}
	v := evView(verified)
	if !evidenceEqual(v["plan"], original) {
		return evIssue("CAPACITY_REPORT_PLAN_CHANGED")
	}
	r.plan = v.child("plan")
	r.single = !r.confirmation && string(r.plan.child("policy")["schemaVersion"]) == "2"
	r.content = reportInputString(v["contentDigest"])
	r.records, err = readCapacityRecords(r.plan, r.input, r.confirmation)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(r.plan["expectedArms"], &r.expected); err != nil {
		return err
	}
	r.implementation, err = capacityImplementation(r.ctx, r.dist)
	if err != nil {
		return err
	}
	lock, err := capacityReportRead(r.ctx, filepath.Join(r.planRoot, r.lockFile), 8<<20)
	if err != nil {
		return err
	}
	r.lockSHA = evidenceSHA(lock)
	r.planAudit = command.wire.wire()
	if r.confirmation {
		r.source = v["sourceIndependence"]
		exploration := evDecode(r.plan["exploration"])
		if !evidenceFields(evDecode(r.source), evidenceObject{"kind": "http-capacity-source-independence", "planDigest": exploration["planDigest"], "executionSetSha256": exploration["executionSetSha256"]}) {
			return evIssue("CONFIRMATION_SOURCE_RECEIPT")
		}
	}
	return nil
}

func (r *capacityReplay) reserve() int64 { return 1<<20 + r.expected*8192 }

func (r *capacityReplay) prepare() error {
	if err := r.check(); err != nil {
		return err
	}
	var err error
	if r.planRoot, err = filepath.EvalSymlinks(r.planRoot); err != nil {
		return err
	}
	if r.inputPath, err = filepath.EvalSymlinks(r.inputPath); err != nil {
		return err
	}
	name := "capacity-plan.json"
	r.lockFile = "capacity.lock.json"
	if r.confirmation {
		name, r.lockFile = "confirmation-plan.json", "confirmation.lock.json"
	}
	original, err := capacityReportRead(r.ctx, filepath.Join(r.planRoot, name), 8<<20)
	if err != nil {
		return err
	}
	r.input, err = capacityReportRead(r.ctx, r.inputPath, 1<<20)
	if err != nil {
		return err
	}
	r.records, err = readCapacityRecords(evView(original), r.input, r.confirmation)
	if err != nil {
		return err
	}
	out, inputs, protected, err := r.paths()
	if err != nil {
		return err
	}
	if r.confirmation {
		req, err := capacityReportRead(r.ctx, filepath.Join(r.planRoot, "request.json"), 8<<20)
		if err != nil {
			return err
		}
		n := evAt(evDecode(req), "sourceReview.maxBytes")
		if !withinInt(n, 1<<20, 8<<30) {
			return evIssue("CONFIRMATION_SOURCE_REVIEW_BUDGET")
		}
		r.reserved = int64(n.(float64)) + (8 << 20)
		if r.reserved+(1<<20) >= r.cap {
			return evIssue("CONFIRMATION_REPORT_SOURCE_BYTE_RESERVE")
		}
	}
	if err = r.verifyPlan(original); err != nil {
		return err
	}
	for _, rec := range r.records {
		if err := r.check(); err != nil {
			return err
		}
		if rec.source == "" {
			continue
		}
		if err := rec.load(r.ctx, filepath.Dir(r.inputPath), r.confirmation); err != nil {
			rec.issues = append(rec.issues, studyFailure(err, "CAPACITY_EXECUTION_UNAVAILABLE").code)
			rec.status = "invalid"
		}
	}
	markCapacityAssociations(r.records)
	impl, err := prettyHTTPDocument(r.implementation)
	if err != nil {
		return err
	}
	audit, err := prettyHTTPDocument(r.planAudit)
	if err != nil {
		return err
	}
	if int64(len(r.input)+len(impl)+len(audit))+r.reserve()+r.reserved >= r.cap {
		return evIssue("CAPACITY_REPORT_BYTE_RESERVE")
	}
	output, now, paths, err := r.paths()
	if err != nil {
		return err
	}
	if output != out {
		return evIssue("CAPACITY_REPORT_OUTPUT_CHANGED")
	}
	if !slices.Equal(now, inputs) {
		return evIssue("CAPACITY_REPORT_INPUT_PATH_CHANGED")
	}
	if len(paths) < len(protected) || !slices.Equal(protected, paths[:len(protected)]) {
		return evIssue("CAPACITY_REPORT_PROTECTED_PATH_CHANGED")
	}
	if err = r.check(); err != nil {
		return err
	}
	if err = os.Mkdir(out, 0700); err != nil {
		return err
	}
	r.output, r.created = out, true
	for _, dir := range []string{"points", "audit"} {
		if err = os.Mkdir(filepath.Join(r.output, dir), 0700); err != nil {
			return err
		}
	}
	if err = r.write("execution-set.json", r.input); err != nil {
		return err
	}
	if err = r.write("implementation.json", impl); err != nil {
		return err
	}
	return r.write("audit/plan-verification.json", audit)
}

func (r *capacityReplay) point(rec *capacityRecord, cap int64) error {
	comparison := reportInputString(rec.plan["comparisonDirectory"])
	child := filepath.Join(r.planRoot, comparison)
	perPoint, err := calibrationChildBudget(r.ctx, child)
	if err != nil {
		if evCode(err, "") == "CALIBRATION_JVM_REPLAY_BUDGET" {
			return evIssue("CAPACITY_JVM_REPLAY_BUDGET")
		}
		return err
	}
	if err = r.check(); err != nil {
		return err
	}
	timeout := min(perPoint, max(1, time.Until(r.deadline).Milliseconds()-5000))
	path := "points/" + rec.id + ".json"
	file := filepath.Join(r.output, path)
	args := func(root, execution, out string) []string {
		return []string{"__point", "--plan", root, "--execution", execution, "--out", out, "--max-bytes", strconv.FormatInt(cap, 10)}
	}
	command := runCapacityVerifier(r.ctx, args(child, rec.dir, file), timeout)
	raw, err := capacityReportRead(r.ctx, file, cap)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	r.used += int64(len(raw))
	audit := newGraphState()
	audit.set("argv", args(comparison, rec.source, path))
	audit.set("deadlineMilliseconds", timeout)
	audit.assign(command.wire)
	if err = r.put("audit/"+rec.id+".json", audit.wire()); err != nil {
		return err
	}
	if command.failure != "" || command.code != 0 {
		rec.status = "invalid"
		reason := command.failure
		if reason == "" {
			reason = "CAPACITY_POINT_REVERIFICATION_FAILED"
		}
		rec.issues = append(rec.issues, reason)
		return nil
	}
	if err = rec.accept(r.ctx, raw, r.single); err != nil {
		rec.status = "invalid"
		rec.issues = append(rec.issues, studyFailure(err, "CAPACITY_POINT_OUTPUT_INVALID").code)
	}
	return nil
}
func (r *capacityReplay) rebuild() error {
	for _, rec := range r.records {
		if rec.source == "" {
			continue
		}
		if len(rec.issues) != 0 {
			rec.status = "invalid"
			continue
		}
		if time.Until(r.deadline) < 5*time.Second || r.ctx.Err() != nil {
			r.exhausted = "CAPACITY_REPORT_DEADLINE"
			break
		}
		const auditReserve = 6*(256<<10) + 8192
		cap := r.cap - r.used - r.reserve() - auditReserve - r.reserved
		if cap <= 65536 {
			r.exhausted = "CAPACITY_REPORT_BYTE_BUDGET"
			break
		}
		if err := r.point(rec, min(32<<20, cap)); err != nil {
			return err
		}
	}
	markReusedRecords(r.records, func(v *capacityRecord) []string { return v.rawIDs }, "CAPACITY_RAW_REUSED")
	if r.exhausted != "" {
		for _, rec := range r.records {
			if rec.status == "not-started" && rec.source != "" {
				rec.issues = append(rec.issues, r.exhausted)
			}
		}
	}
	if r.confirmation {
		return markIndependent(r.records, evDecode(r.source))
	}
	return nil
}

func (r *capacityReplay) recheck() error {
	if err := r.check(); err != nil {
		return err
	}
	for _, binding := range []struct {
		path, sha string
		limit     int64
	}{{r.inputPath, evidenceSHA(r.input), 1 << 20}, {filepath.Join(r.planRoot, r.lockFile), r.lockSHA, 8 << 20}} {
		raw, err := capacityReportRead(r.ctx, binding.path, binding.limit)
		if err != nil {
			return err
		}
		if evidenceSHA(raw) != binding.sha {
			return evIssue("CAPACITY_REPORT_INPUT_CHANGED")
		}
	}
	if r.confirmation {
		for _, f := range asList(evDecode(r.source)["guards"]) {
			data, err := capacityReportRead(r.ctx, evText(f, "path"), 8<<20)
			if err != nil {
				return err
			}
			if !evFileMatches(f, data) {
				return evIssue("CONFIRMATION_SOURCE_CHANGED_DURING_REBUILD")
			}
		}
		ex := evDecode(r.plan["exploration"])
		for _, row := range [][3]string{{"executionSet", "", "executionSetSha256"}, {"reportDirectory", "report.json", "reportJsonSha256"}, {"reportDirectory", "evidence.lock.json", "reportLockSha256"}, {"planDirectory", "capacity.lock.json", "capacityLockSha256"}} {
			data, err := capacityReportRead(r.ctx, filepath.Join(asText(ex[row[0]]), row[1]), 8<<20)
			if err != nil {
				return err
			}
			if evidenceSHA(data) != ex[row[2]] {
				return evIssue("CONFIRMATION_SOURCE_CHANGED_DURING_REBUILD")
			}
		}
	}
	current, err := capacityImplementation(r.ctx, r.dist)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, r.implementation) {
		return evIssue("CAPACITY_REPORT_IMPLEMENTATION_CHANGED")
	}
	return r.check()
}

func (r *capacityReplay) report() (reply json.RawMessage, problem error) {
	defer func() {
		if problem == nil {
			return
		}
		if err := r.check(); err != nil {
			problem = err
		}
		if !r.created {
			return
		}
		info, err := os.Lstat(r.output)
		if err == nil && info.IsDir() {
			cause := studyFailure(problem, "CAPACITY_REPORT_FAILED")
			raw, _ := prettyHTTPDocument(evRecord("code message", cause.code, cause.message))
			if r.used+r.reserved+int64(len(raw)) <= r.cap {
				_ = writePresetBytes(filepath.Join(r.output, "failure.json"), raw)
			}
		}
	}()
	if err := r.prepare(); err != nil {
		return nil, err
	}
	if err := r.rebuild(); err != nil {
		return nil, err
	}
	summary, valid, err := projectCapacity(r.plan, r.records, r.source)
	if err != nil {
		return nil, err
	}
	var exhausted any
	if r.exhausted != "" {
		exhausted = r.exhausted
	}
	summary.set("capacityContentDigest", r.content)
	summary.set("executionSetSha256", evidenceSHA(r.input))
	summary.set("reportBudget", evRecord("timeoutMs maxBytes exhausted", r.timeout, r.cap, exhausted))
	if r.confirmation {
		summary.set("workBudget", evRecord("sourceReviewReservedBytes verificationReceiptMaximumBytes outputPayloadMaximumBytes executionDeadlineMilliseconds verificationCleanupMilliseconds", r.reserved, 8<<20, r.cap-r.reserved, r.timeout, 7000))
	}
	summary.set("cancelled", r.ctx.Err() != nil)
	if err = r.recheck(); err != nil {
		return nil, err
	}
	report, err := prettyHTTPDocument(summary.wire())
	if err != nil {
		return nil, err
	}
	html, err := capacityHTML(summary)
	if err != nil {
		return nil, err
	}
	if r.used+int64(len(report)+len(html))+r.reserved > r.cap {
		return nil, evIssue("CAPACITY_REPORT_BYTE_BUDGET")
	}
	if err = r.write("report.json", report); err != nil {
		return nil, err
	}
	if err = r.write("report.html", html); err != nil {
		return nil, err
	}
	files, n, err := calibrationInventory(r.ctx, r.output, r.cap-r.reserved, "")
	if err != nil {
		return nil, err
	}
	if n != r.used {
		return nil, evIssue("CAPACITY_REPORT_OUTPUT_CHANGED")
	}
	content, err := capacityInventoryDigest(files)
	if err != nil {
		return nil, err
	}
	if err = r.put("evidence.lock.json", evRecord("schemaVersion kind planDigest files contentDigest", 1, "http-capacity-report-lock", r.plan["planDigest"], files, content)); err != nil {
		return nil, err
	}
	if err = r.check(); err != nil {
		return nil, err
	}
	return evRecord("directory planDigest points validPoints engineeringAccepted statisticsCertified performanceAccepted", r.output, r.plan["planDigest"], len(r.records), valid, false, false, false), nil
}

func runCapacityReport(parent context.Context, dist, plan, input, out string, timeout, cap int64, confirmation bool) (json.RawMessage, error) {
	if timeout < 1000 || timeout > 86400000 {
		return nil, evIssue("CAPACITY_REPORT_TIME_LIMIT")
	}
	if cap < 1<<20 || cap > 8<<30 {
		return nil, evIssue("CAPACITY_REPORT_BYTE_LIMIT")
	}
	ctx, stop := context.WithTimeout(parent, time.Duration(timeout)*time.Millisecond)
	defer stop()
	deadline, _ := ctx.Deadline()
	replay := capacityReplay{ctx: ctx, dist: dist, planRoot: plan, inputPath: input, outputPath: out, timeout: timeout, cap: cap, deadline: deadline, confirmation: confirmation}
	return replay.report()
}

func (r httpComponentRequest) nativeCapacityReport(parent context.Context, dist string) (json.RawMessage, error) {
	ctx, stop := calibrationComponent.signalContext(parent)
	defer stop()
	v := r.Args
	if len(v) != 11 || v[1] != "--plan" || v[3] != "--input" || v[5] != "--out" || v[7] != "--timeout-ms" || v[9] != "--max-bytes" {
		return calibrationExecutionReply(nil, capacityReportError(evIssue("CAPACITY_REPORT_COMMAND")), 6)
	}
	timeout, _ := strconv.ParseInt(v[8], 10, 64)
	cap, _ := strconv.ParseInt(v[10], 10, 64)
	result, err := runCapacityReport(ctx, dist, v[2], v[4], v[6], timeout, cap, v[0] == "report-confirmation")
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	if err != nil {
		return calibrationExecutionReply(nil, capacityReportError(err), 6)
	}
	if !r.Public {
		return evRecord("ok data", true, result), nil
	}
	return result, nil
}
