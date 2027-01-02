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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type calibrationTrial struct {
	plan                                         calibrationExperiment
	source, location, execID, boot, lock, status string
	start, end                                   uint64
	record                                       *graphState
	issues                                       []string
	assessment                                   *aaAssessment
}
type calibrationRun struct {
	*calibrationPlan
	start      time.Time
	selected   map[string]string
	input, out string
	source     []byte
	trials     []*calibrationTrial
	maxBytes   int64
	deadline   time.Time
}

func calibrationTime(v any) (uint64, error) {
	if !matchesString(monotonicNS, v) {
		return 0, calibrationIssue("MONOTONIC_TIME")
	}
	n, err := strconv.ParseUint(asText(v), 10, 64)
	if err != nil {
		return 0, calibrationIssue("MONOTONIC_TIME")
	}
	return n, nil
}

func (r *calibrationRun) prepare(ctx context.Context) error {
	var err error
	if r.root, err = filepath.EvalSymlinks(r.root); err != nil {
		return err
	}
	if r.source, err = calibrationRead(ctx, r.input, 8<<20); err != nil {
		return err
	}
	wire, err := studyJSON(r.source)
	if err != nil {
		return err
	}
	input := evDecode(wire)
	if !evOnly(input, "schemaVersion kind planDigest experiments") {
		return calibrationIssue("EXECUTION_SET_FIELDS")
	}
	if !evidenceFields(input, evidenceObject{"schemaVersion": 1.0, "kind": "http-calibration-execution-set", "planDigest": r.planDigest}) || asList(input["experiments"]) == nil {
		return calibrationIssue("EXECUTION_SET")
	}
	r.selected = map[string]string{}
	for _, entry := range asList(input["experiments"]) {
		row := asObject(entry)
		if !evOnly(row, "id executionDirectory") {
			return calibrationIssue("EXECUTION_FIELDS")
		}
		id := asText(row["id"])
		if r.selected[id] != "" || !validPairedText(row["executionDirectory"], 2048) || !slices.ContainsFunc(r.experiments, func(e calibrationExperiment) bool { return e.ID == id }) {
			return calibrationIssue("EXECUTION_ID")
		}
		r.selected[id] = asText(row["executionDirectory"])
	}
	if r.out, err = studyOutput(r.out); err != nil {
		return err
	}
	if !noStudyOverlap(r.root, r.out) {
		return calibrationIssue("OUTPUT_OVERLAPS_PLAN")
	}
	for _, ref := range r.selected {
		path := resolveStudyFile(filepath.Dir(r.input), ref)
		if real, e := filepath.EvalSymlinks(path); e == nil {
			path = real
		}
		if !noStudyOverlap(path, r.out) {
			return calibrationIssue("OUTPUT_OVERLAPS_EXECUTION")
		}
	}
	for _, name := range []string{"", "experiments", "rebuild"} {
		if err := os.Mkdir(filepath.Join(r.out, name), 0700); err != nil {
			return err
		}
	}
	if err = publishWorkflowBytes(ctx, filepath.Join(r.out, "input.json"), r.source); err != nil {
		return err
	}
	return savePresetJSON(filepath.Join(r.out, "plan-reference.json"), evRecord("planDigest contentDigest", r.planDigest, r.contentDigest))
}

type calibrationIndex map[string]*calibrationTrial

func (index calibrationIndex) add(trial *calibrationTrial, kind, value string) {
	key := kind + "\x00" + value
	if previous := index[key]; previous != nil {
		code := "REUSED_" + strings.ToUpper(kind)
		previous.issues = append(previous.issues, code)
		trial.issues = append(trial.issues, code)
	} else {
		index[key] = trial
	}
}

func (t *calibrationTrial) register(ctx context.Context, dir string, index calibrationIndex) error {
	t.record.set("executionDirectory", t.source)
	path, err := filepath.EvalSymlinks(resolveStudyFile(dir, t.source))
	if err != nil {
		return err
	}
	t.location = path
	index.add(t, "directory", path)
	reg, err := calibrationJSON(ctx, filepath.Join(path, "execution.json"), 8<<20)
	if err != nil {
		return err
	}
	term, err := calibrationJSON(ctx, filepath.Join(path, "terminal.json"), 8<<20)
	if err != nil {
		return err
	}
	a, b := evDecode(reg), evDecode(term)
	id := asText(a["executionId"])
	if a["planDigest"] != t.plan.PlanDigest || !studyID.MatchString(id) || !evidenceFields(b, evidenceObject{"planDigest": t.plan.PlanDigest, "executionId": id}) || asList(a["receipts"]) == nil {
		return calibrationIssue("REGISTRATION")
	}
	t.execID = id
	t.record.set("executionId", id)
	lock, err := calibrationRead(ctx, filepath.Join(path, "execution.lock.json"), 32<<20)
	if err != nil {
		return err
	}
	t.lock = evidenceSHA(lock)
	t.record.set("executionLockSha256", t.lock)
	t.boot = asText(a["hostBootId"])
	evView(reg).copyTo(t.record, "hostBootId registeredMonotonicNs")
	evView(term).copyTo(t.record, "finishedMonotonicNs")
	if t.start, err = calibrationTime(a["registeredMonotonicNs"]); err != nil {
		return err
	}
	if t.end, err = calibrationTime(b["finishedMonotonicNs"]); err != nil {
		return err
	}
	if t.start > t.end {
		return calibrationIssue("EXECUTION_TIME")
	}
	ids := evListField(a["receipts"], "runId")
	t.record.set("runIds", ids)
	seen := map[string]bool{}
	for _, v := range ids {
		s, ok := v.(string)
		if !ok || seen[s] {
			return calibrationIssue("PHYSICAL_RUN_IDS")
		}
		seen[s] = true
	}
	index.add(t, "executionId", id)
	for _, v := range ids {
		index.add(t, "runId", asText(v))
	}
	index.add(t, "lock", t.lock)
	return nil
}
func (r *calibrationRun) collect(ctx context.Context) {
	index := calibrationIndex{}
	var last *calibrationTrial
	for _, plan := range r.experiments {
		t := &calibrationTrial{plan: plan, source: r.selected[plan.ID], record: newGraphState(), status: "missing", issues: []string{}}
		r.trials = append(r.trials, t)
		t.record.set("id", plan.ID)
		t.record.set("planDigest", plan.PlanDigest)
		t.record.set("issues", []string{})
		t.record.set("status", t.status)
		if t.source == "" {
			t.issues = append(t.issues, "EXECUTION_MISSING")
			continue
		}
		if err := t.register(ctx, filepath.Dir(r.input), index); err != nil {
			issue := studyFailure(err, "EXECUTION_METADATA_UNAVAILABLE")
			if issue.code == "CALIBRATION_IO_OR_INPUT" {
				issue.code = "EXECUTION_METADATA_UNAVAILABLE"
			}
			t.issues = append(t.issues, issue.code)
			t.status = "invalid"
			continue
		}
		if last != nil && (last.boot != t.boot || t.start < last.end) {
			const issue = "EXPERIMENT_ORDER_OR_BOOT_MISMATCH"
			last.issues = append(last.issues, issue)
			t.issues = append(t.issues, issue)
		}
		last = t
		t.status = "registered"
	}
}

func (t *calibrationTrial) readChild(ctx context.Context, dir string) error {
	raw, err := calibrationRead(ctx, filepath.Join(dir, "evidence.lock.json"), 1<<20)
	if err != nil {
		return err
	}
	lock := evDecode(raw)
	if lock["kind"] != "http-paired-adapter-output-lock" || asList(lock["files"]) == nil {
		return calibrationIssue("ADAPTER_LOCK")
	}
	files := studyFiles{}
	for _, name := range []string{"observations.json", "verification.json", "analysis.json", "report.html", "implementation.json"} {
		bytes, err := calibrationRead(ctx, filepath.Join(dir, name), 32<<20)
		if err != nil {
			return err
		}
		if !evSame(evFind(lock["files"], "path", name), lockedFile(name, bytes)) {
			return calibrationIssue("ADAPTER_DIGEST")
		}
		if name == "verification.json" || name == "analysis.json" {
			files[name] = bytes
		}
	}
	if !evidenceFields(evDecode(files["verification.json"]), evidenceObject{"planDigest": t.plan.PlanDigest, "executionLockSha256": t.lock}) {
		return calibrationIssue("REVERIFIED_INPUT_IDENTITY")
	}
	t.assessment = assessAA(files["verification.json"], files["analysis.json"], t.issues)
	t.record.set("adapterLockSha256", evidenceSHA(raw))
	t.status = "reverified"
	return nil
}

// Keep per-experiment deadlines and failures independent. Use the installed
// controller as the child and record the command that actually produced data.
func (r *calibrationRun) rebuild(ctx context.Context, t *calibrationTrial, timeout time.Duration) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	out := filepath.Join(r.out, "experiments", t.plan.ID)
	args := []string{"http", "comparison", "report", t.location, "--plan", filepath.Join(r.root, t.plan.Directory), "--out", out}
	proc := groupedHTTPComponent{family: "calibration", title: "Calibration", operation: "Child report", limit: 1 << 20}
	start := time.Since(r.start).Nanoseconds()
	stdout, stderr, status, failure := proc.run(ctx, exe, args, timeout, 3*time.Second)
	end := time.Since(r.start).Nanoseconds()
	var code any
	if failure != nil {
		code = "CALIBRATION_BRIDGE_SPAWN"
		var fault *workflowFault
		if errors.As(failure, &fault) {
			switch fault.Code {
			case "HTTP_CALIBRATION_OUTPUT":
				code = "CALIBRATION_BRIDGE_OUTPUT_CAP"
			case "HTTP_CALIBRATION_TIMEOUT":
				code = "CALIBRATION_BRIDGE_TIMEOUT"
			case "HTTP_CALIBRATION_CANCELLED":
				code = "CALIBRATION_CANCELLED"
			}
		}
		if ctx.Err() != nil {
			code = "CALIBRATION_CANCELLED"
		}
	}
	var exit any
	if failure == nil && status >= 0 {
		exit = status
	}
	audit := evRecord("argv startedHrtimeNs finishedHrtimeNs exitCode terminationSignal failure stdout stderr", append([]string{exe}, args...), evString(start), evString(end), exit, nil, code, string(stdout), string(stderr))
	if err := savePresetJSON(filepath.Join(r.out, "rebuild", t.plan.ID+"-command.json"), audit); err != nil {
		return err
	}
	if failure != nil || status != 0 {
		err = calibrationIssue("BRIDGE_FAILED")
	} else {
		err = t.readChild(ctx, out)
	}
	if err != nil {
		t.status = "invalid"
		t.issues = append(t.issues, studyFailure(err, "CALIBRATION_REVERIFICATION_FAILED").code)
	}
	return nil
}

func (r *calibrationRun) apply(ctx context.Context) error {
	var used int64
	for _, trial := range r.trials {
		if ctx.Err() != nil {
			trial.issues = append(trial.issues, "CALIBRATION_CANCELLED")
		}
		if trial.status != "registered" || len(trial.issues) != 0 {
			continue
		}
		left := time.Until(r.deadline)
		if left <= 60*time.Second {
			trial.issues = append(trial.issues, "CALIBRATION_REPORT_DEADLINE")
			continue
		}
		if used+66*(1<<20) > r.maxBytes {
			trial.issues = append(trial.issues, "CALIBRATION_REPORT_BYTE_RESERVE")
			continue
		}
		if err := r.rebuild(ctx, trial, min(time.Duration(trial.plan.ReportMaxMilliseconds)*time.Millisecond, left-30*time.Second)); err != nil {
			return err
		}
		_, n, err := calibrationInventory(context.WithoutCancel(ctx), r.out, r.maxBytes, "")
		if err != nil {
			return err
		}
		used = n
	}
	return nil
}
