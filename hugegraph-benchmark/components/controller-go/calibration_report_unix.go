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
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func (r *calibrationRun) results(cancelled bool) (json.RawMessage, json.RawMessage) {
	valid := true
	reports := []json.RawMessage{}
	assessments := []*aaAssessment{}
	for _, trial := range r.trials {
		a := trial.assessment
		if a == nil {
			a = assessAA(nil, nil, trial.issues)
		}
		assessments = append(assessments, a)
		trial.record.set("status", trial.status)
		trial.record.assign(a.row)
		reports = append(reports, trial.record.wire())
		valid = valid && a.evidence
	}
	cohort := assessCohort(assessments, r.assessment)
	acceptance := r.acceptance(assessments, cohort)
	summary := newGraphState()
	summary.set("schemaVersion", r.wire["schemaVersion"])
	summary.set("kind", "http-calibration-report")
	summary.set("scenario", "repeatability-aa")
	summary.set("planDigest", r.planDigest)
	summary.set("planContentDigest", r.contentDigest)
	summary.set("executionSetSha256", evidenceSHA(r.source))
	summary.set("cancelled", cancelled)
	summary.set("evidenceValid", valid)
	summary.set("experiments", reports)
	summary.set("cohort", cohort.wire)
	summary.assign(acceptance)
	summary.set("qualificationStatus", "not-qualified")
	summary.set("qualificationAccepted", false)
	summary.set("performanceAccepted", false)
	summary.set("pendingGates", engineeringPending)
	summary.set("limitations", []string{"Offline artifact verification, not independent live attestation", "Fresh runs and nonoverlap do not prove stochastic independence", "Functional/insufficient observations never count as successful noise calibration"})
	reply := newGraphState()
	reply.set("directory", r.out)
	reply.set("evidenceValid", valid)
	reply.set("experiments", len(reports))
	reply.set("classifiableExperiments", cohort.valid)
	reply.assign(acceptance)
	reply.set("qualificationAccepted", false)
	reply.set("performanceAccepted", false)
	return summary.wire(), reply.wire()
}

func (r *calibrationRun) seal(ctx context.Context, summary json.RawMessage) error {
	if err := savePresetJSON(filepath.Join(r.out, "summary.json"), summary); err != nil {
		return err
	}
	all, total, err := calibrationInventory(ctx, r.out, r.maxBytes, "")
	if err != nil {
		return err
	}
	files, audit := []presetFile{}, []presetFile{}
	for _, file := range all {
		if strings.HasPrefix(file.Path, "rebuild/") {
			audit = append(audit, file)
		} else {
			files = append(files, file)
		}
	}
	digest, err := inventoryDigest(files)
	if err != nil {
		return err
	}
	result := evRecord("schemaVersion kind planDigest files contentDigest scope", 1, "http-calibration-report-lock", r.planDigest, files, digest, "deterministic-inputs-and-derived-reports; rebuild audit has its own lock")
	rebuild := evRecord("schemaVersion kind resultContentDigest files", 1, "http-calibration-rebuild-lock", digest, audit)
	a, err := prettyHTTPDocument(result)
	if err != nil {
		return err
	}
	b, err := prettyHTTPDocument(rebuild)
	if err != nil {
		return err
	}
	if total+int64(len(a)+len(b)) > r.maxBytes {
		return calibrationIssue("BYTE_BUDGET")
	}
	if err = publishWorkflowBytes(ctx, filepath.Join(r.out, "evidence.lock.json"), a); err != nil {
		return err
	}
	return publishWorkflowBytes(ctx, filepath.Join(r.out, "rebuild.lock.json"), b)
}

func reportCalibration(ctx context.Context, dist, root, input, out string) (json.RawMessage, error) {
	start := time.Now()
	p, err := verifyCalibration(ctx, dist, root)
	if err != nil {
		return nil, err
	}
	r := &calibrationRun{calibrationPlan: p, start: start, input: input, out: out, maxBytes: int64(evidenceNumber(p.budgets, "maxReportBytes")), deadline: start.Add(time.Duration(evidenceNumber(p.budgets, "maxReportMilliseconds")) * time.Millisecond)}
	if err = r.prepare(ctx); err != nil {
		return nil, err
	}
	r.collect(ctx)
	if err = r.apply(ctx); err != nil {
		return nil, err
	}
	cleanup, stop := context.WithDeadline(context.WithoutCancel(ctx), r.deadline.Add(10*time.Second))
	defer stop()
	after, err := verifyCalibration(cleanup, dist, r.root)
	if err != nil {
		return nil, err
	}
	if time.Now().After(r.deadline) {
		return nil, calibrationIssue("REPORT_DEADLINE")
	}
	raw, err := calibrationRead(cleanup, r.input, 8<<20)
	if err != nil {
		return nil, err
	}
	if after.contentDigest != r.contentDigest || evidenceSHA(raw) != evidenceSHA(r.source) {
		return nil, calibrationIssue("INPUT_CHANGED_DURING_REPORT")
	}
	summary, reply := r.results(ctx.Err() != nil)
	if err = r.seal(cleanup, summary); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, calibrationIssue("CANCELLED")
	}
	return reply, nil
}
func (r httpComponentRequest) nativeCalibrationReport(parent context.Context, dist string) (json.RawMessage, error) {
	work, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(work, time.Duration(r.TimeoutMs)*time.Millisecond)
	defer cancel()
	return calibrationOutcome(reportCalibration(ctx, dist, r.Args[2], r.Args[4], r.Args[6]))
}
