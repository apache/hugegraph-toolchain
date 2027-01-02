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
	"math/big"
	"path/filepath"
	"strings"
)

type comparisonEvidence struct {
	dist, planDir                        string
	dir                                  evidenceRoot
	lock                                 *comparisonLock
	inv                                  *executionInventory
	plan, execution, budgets             evidenceObject
	wire                                 viewObject
	profiles                             map[string]evidenceObject
	shared                               sharedStudy
	targets                              []any
	single, goEngine, summaries          bool
	rows                                 []*studyArm
	global                               []string
	registered, previous, terminal       *big.Int
	invariant                            string
	raw, containers, attempts, processes map[string]bool
}

type studyArm struct {
	id, name, block, mode, reference, status, raw       string
	blockSpec, arm                                      evidenceObject
	row                                                 *graphState
	issues                                              []string
	metrics                                             *studyMetrics
	validRaw, verified, resources, observed, associated bool
}

func readComparisonEvidence(ctx context.Context, dist, planDir, executionDir string, summaries bool) (*comparisonEvidence, error) {
	lock, files, err := readComparisonLock(ctx, planDir)
	if err != nil {
		return nil, err
	}
	if _, err = verifyLockedComparison(ctx, dist, planDir, lock, files); err != nil {
		return nil, err
	}
	p := &comparisonEvidence{dist: dist, planDir: planDir, dir: evidenceRoot{ctx, executionDir}, lock: lock, plan: evDecode(files["plan.json"]), wire: evView(files["plan.json"]), profiles: map[string]evidenceObject{},
		summaries: summaries, global: []string{}, raw: map[string]bool{}, containers: map[string]bool{}, attempts: map[string]bool{}, processes: map[string]bool{}}
	p.single = p.plan["schemaVersion"] == 3.0 && p.plan["comparison"] == "single-observation"
	p.budgets = asObject(p.plan["budgets"])
	p.inv, err = p.dir.executionLock(p.plan)
	if err != nil {
		return nil, err
	}
	ex, err := p.dir.object("execution.json")
	if err != nil {
		return nil, err
	}
	if !evidenceFields(ex, evidenceObject{"schemaVersion": 1.0, "kind": "http-comparison-execution", "planDigest": lock.PlanDigest, "planContentDigest": lock.ContentDigest}) ||
		!matchesString(studyID, ex["executionId"]) || !matchesString(uuidBoot, ex["hostBootId"]) || !evSHA(ex["runtimeDigest"]) || asList(ex["receipts"]) == nil {
		return nil, evIssue("EXECUTION_REGISTRATION")
	}
	p.execution = ex
	p.registered, err = evNs(ex["registeredMonotonicNs"])
	if err != nil {
		return nil, err
	}
	p.previous = p.registered
	shared := func(role string) evidenceObject {
		return evDecode(files[evText(p.plan, "sharedEvidence."+role+".path")])
	}
	p.shared = sharedStudy{build: shared("build"), environment: shared("environment"), settings: shared("settings"), sources: evidenceRoot{ctx, filepath.Join(filepath.Dir(dist), "components", "http")}}
	if err = p.shared.validate(ex); err != nil {
		return nil, err
	}
	for name, v := range asObject(p.plan["variants"]) {
		profile := evDecode(files[evText(v, "profileFile")])
		if profile == nil {
			return nil, evIssue("PLAN_CHANGED_DURING_ANALYSIS")
		}
		p.profiles[name] = profile
		p.goEngine = p.goEngine || profile["schemaVersion"] == 2.0
	}
	if err = json.Unmarshal(files["target-files.json"], &p.targets); err != nil {
		return nil, err
	}
	if err = p.schedule(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *comparisonEvidence) schedule() error {
	missing, err := bindStudyMetrics(p.plan, nil)
	if err != nil {
		return err
	}
	blocks, err := p.wire.list("blocks")
	if err != nil {
		return err
	}
	planned := map[string]*studyArm{}
	for _, raw := range blocks {
		block := evDecode(raw)
		rows, err := evView(raw).list("arms")
		if err != nil {
			return err
		}
		for _, item := range rows {
			a := evDecode(item)
			row, err := readGraphState(item)
			if err != nil {
				return err
			}
			row.set("blockId", block["id"])
			row.set("issues", []string{})
			row.set("status", "invalid")
			row.set("values", evidenceObject{})
			if missing.quality != nil {
				row.set("metricQuality", missing.quality)
			}
			entry := &studyArm{blockSpec: block, arm: a, id: asText(a["runId"]), name: asText(a["arm"]), block: asText(block["id"]), mode: asText(a["expectedMode"]), row: row, metrics: missing, issues: []string{}, status: "invalid"}
			p.rows = append(p.rows, entry)
			planned[entry.id] = entry
		}
	}
	for _, r := range asList(p.execution["receipts"]) {
		row := planned[evText(r, "runId")]
		if row == nil || row.reference != "" || evText(r, "path") != "arms/"+row.id+"/receipt.json" {
			return evIssue("EXECUTION_RECEIPTS")
		}
		row.reference = evText(r, "path")
	}
	for path := range p.inv.files {
		if path == "execution.json" || path == "terminal.json" {
			continue
		}
		parts := strings.SplitN(path, "/", 3)
		if len(parts) != 3 || parts[0] != "arms" || planned[parts[1]] == nil {
			return evIssue("EXECUTION_UNOWNED_FILES")
		}
	}
	return nil
}
func (p *comparisonEvidence) terminalState() error {
	if _, ok := p.inv.files["terminal.json"]; !ok {
		return evIssue("EXECUTION_TERMINAL_MISSING")
	}
	term, err := p.dir.object("terminal.json")
	if err != nil {
		return err
	}
	if !evidenceFields(term, evidenceObject{"schemaVersion": 1.0, "kind": "http-comparison-execution-terminal", "executionId": p.execution["executionId"], "planDigest": p.lock.PlanDigest, "runtimeDigest": p.execution["runtimeDigest"]}) {
		return evIssue("EXECUTION_TERMINAL_IDENTITY")
	}
	p.terminal, err = evNs(term["finishedMonotonicNs"])
	if err != nil {
		return err
	}
	if !(evWindow{p.registered, p.terminal}).fits(evidenceNumber(p.budgets, "maxTotalMilliseconds")) {
		return evIssue("EXECUTION_TIME_BUDGET")
	}
	if !evidenceFields(term, evidenceObject{"status": "completed", "failure": nil, "runtimeReverified": true}) {
		return evIssue("EXECUTION_TERMINAL_FAILED")
	}
	return nil
}

// Process every scheduled arm in the preregistered order. A local rejection
// stays in the denominator. Execution- and plan-wide changes reject the set.
func (p *comparisonEvidence) verify() error {
	if err := p.terminalState(); err != nil {
		p.global = append(p.global, evCode(err, "EXECUTION_TERMINAL_INVALID"))
	}
	for _, r := range p.rows {
		if err := p.dir.ctx.Err(); err != nil {
			return err
		}
		if err := r.replay(p); err != nil {
			msg := strings.TrimPrefix(err.Error(), "Error: ")
			if strings.HasPrefix(msg, "HTTP_GO") {
				r.row.set("engineDiagnostic", limitedMessage(msg, 1000))
			}
			r.issues = append(r.issues, evCode(err, "RAW_OR_RUNTIME_REVERIFICATION_FAILED"))
		}
	}
	if !(evWindow{p.registered, p.previous}).fits(evidenceNumber(p.budgets, "maxTotalMilliseconds")) {
		p.global = append(p.global, "EXECUTION_TIME_BUDGET")
	}
	if p.terminal != nil && p.terminal.Cmp(p.previous) < 0 {
		p.global = append(p.global, "EXECUTION_FINISHED_BEFORE_ARM")
	}
	after, err := p.dir.executionLock(p.plan)
	if err != nil {
		return err
	}
	if after.lockSHA != p.inv.lockSHA {
		return evIssue("EXECUTION_CHANGED_DURING_ANALYSIS")
	}
	summary, err := verifyComparison(p.dir.ctx, p.dist, p.planDir)
	if err != nil {
		return err
	}
	if !evidenceFields(evDecode(summary), evidenceObject{"planDigest": p.lock.PlanDigest, "contentDigest": p.lock.ContentDigest}) {
		return evIssue("PLAN_CHANGED_DURING_ANALYSIS")
	}
	for _, r := range p.rows {
		if len(p.global) > 0 {
			r.status = "invalid"
			r.issues = append(r.issues, p.global...)
		}
		r.row.set("issues", r.issues)
		r.row.set("status", r.status)
	}
	return nil
}

func (r *studyArm) receipt(p *comparisonEvidence) (evidenceObject, evWindow, evWindow, error) {
	var arm, workflow evWindow
	if r.reference == "" {
		return nil, arm, workflow, evIssue("ARM_MISSING")
	}
	rec, raw, err := p.dir.document(r.reference, 8<<20)
	if err != nil {
		return nil, arm, workflow, err
	}
	r.row.set("receiptSha256", evidenceSHA(raw))
	if !evidenceFields(rec, evidenceObject{"schemaVersion": 1.0, "kind": "http-comparison-arm-receipt", "executionId": p.execution["executionId"], "planDigest": p.lock.PlanDigest, "runId": r.id, "arm": r.name, "blockId": r.block, "position": r.arm["position"]}) {
		return nil, arm, workflow, evIssue("ARM_IDENTITY")
	}
	if !evidenceNull(rec, "failure") || !evSame(rec["cleanupErrors"], []any{}) {
		return nil, arm, workflow, evIssue("ARM_CONTROLLER_FAILURE")
	}
	prefix := "arms/" + r.id + "/"
	if rec["rawDirectory"] != prefix+"raw" || rec["environmentDirectory"] != prefix+"environment" {
		return nil, arm, workflow, evIssue("ARM_ARTIFACT_PATH")
	}
	arm, err = evSpan(rec["armStartedMonotonicNs"], rec["armFinishedMonotonicNs"], evidenceNumber(r.arm, "maxMilliseconds"), "ARM_TIME_BUDGET")
	if err != nil {
		return nil, arm, workflow, err
	}
	workflow, err = evSpan(rec["workflowStartedMonotonicNs"], rec["workflowFinishedMonotonicNs"], evidenceNumber(p.budgets, "workflowMaxMilliseconds"), "WORKFLOW_TIME_BUDGET")
	if err != nil {
		return nil, arm, workflow, err
	}
	if arm.start.Cmp(p.registered) < 0 || arm.start.Cmp(workflow.start) > 0 || workflow.end.Cmp(arm.end) > 0 {
		return nil, arm, workflow, evIssue("ARM_TIME_ENVELOPE")
	}
	if arm.start.Cmp(p.previous) < 0 {
		p.global = append(p.global, "ARM_ORDER_OR_OVERLAP")
	}
	p.previous = arm.end
	r.row.set("armWindow", []string{arm.start.String(), arm.end.String()})
	total := 0
	for name, file := range p.inv.files {
		if strings.HasPrefix(name, prefix) {
			total += file.Bytes
		}
	}
	if float64(total) > evidenceNumber(r.arm, "maxEvidenceBytes") {
		return nil, arm, workflow, evIssue("ARM_EVIDENCE_BUDGET")
	}
	return rec, arm, workflow, nil
}

func (r *studyArm) bindHTTP(p *comparisonEvidence, rt *studyRuntime, base evidenceRoot, rec evidenceObject) (*studyRaw, error) {
	profile := p.profiles[r.name]
	raw := base.child("raw")
	report, err := rt.httpRaw(raw, profile, p.targets, p.shared)
	if err != nil {
		return nil, err
	}
	if profile["schemaVersion"] == 2.0 {
		links, err := rt.associations(p.dist, base.child("controller"), raw, p.execution, profile, report.runs, p.processes)
		if err != nil {
			return nil, err
		}
		r.row.set("goProcessAssociations", links)
		r.associated = true
		r.row.set("goProcessHostAssociationVerified", true)
	}
	if p.summaries {
		fields := newGraphState()
		report.raw.copyTo(fields, "rawManifestSha256 gates verdict runs")
		r.row.set("httpSummary", fields.wire())
	}
	r.raw = report.lock
	r.row.set("rawEvidenceSha256", r.raw)
	if rec["rawLockSha256"] != r.raw || p.raw[r.raw] {
		return nil, evIssue("ARM_RAW_IDENTITY_OR_REPLAY")
	}
	r.validRaw, p.raw[r.raw] = true, true
	r.row.set("rawVerified", true)
	clocks, err := report.clocks()
	if err != nil {
		return nil, err
	}
	r.row.set("phaseClocks", clocks)
	return report, nil
}
func (r *studyArm) verifyEnvironment(p *comparisonEvidence, base evidenceRoot, rec evidenceObject, arm, workflow evWindow) (*environmentStudy, error) {
	boot := asText(p.execution["hostBootId"])
	dir := base.child("environment")
	env, err := dir.environment(p.shared, r.mode, boot, asText(p.profiles[r.name]["endpoint"]))
	if err != nil {
		return nil, err
	}
	if rec["environmentPlanSha256"] != env.planSHA || p.containers[env.container] || p.attempts[env.attempt] {
		return nil, evIssue("ARM_ENVIRONMENT_IDENTITY_OR_REPLAY")
	}
	p.containers[env.container], p.attempts[env.attempt] = true, true
	pre, post := env.pre.window, env.post.window
	if arm.start.Cmp(pre.start) > 0 || pre.end.Cmp(workflow.start) > 0 || workflow.end.Cmp(post.start) > 0 || post.end.Cmp(arm.end) > 0 {
		return nil, evIssue("MODE_PROBE_INSIDE_WORKFLOW")
	}
	if !pre.fits(evidenceNumber(p.budgets, "modeProbeMs")) {
		return nil, evIssue("MODE_PRE_PLAN_BUDGET")
	}
	if !post.fits(evidenceNumber(p.budgets, "modeProbeMs")) {
		return nil, evIssue("MODE_POST_PLAN_BUDGET")
	}
	if new(big.Int).Sub(workflow.start, pre.end).Cmp(big.NewInt(int64(evidenceNumber(p.budgets, "settleMs"))*1000000)) < 0 {
		return nil, evIssue("SETTLE_WINDOW_TOO_SHORT")
	}
	if p.invariant == "" {
		p.invariant = env.invariant
	}
	if p.invariant != env.invariant {
		p.global = append(p.global, "ARMS_HAVE_DIFFERENT_RUNTIME_INPUTS")
	}
	expected := evidenceObject{"settings": p.shared.settings, "environmentPlanSha256": env.planSHA, "hostBootId": boot, "processIdentity": env.pre.identity,
		"clockExpected": evidenceObject{"modeProbes": evidenceObject{"pre": env.pre.result, "post": env.post.result},
			"modeProbeComponentSha256": evFileSHA(env.plan["controlFiles"], "hugegraph-mode-probe.py"), "captureComponentSha256": evFileSHA(env.plan["controlFiles"], "jvm-clock-capture.py")}}
	j := jvmStudy{root: dir, parsed: base.child("jvm"), source: p.shared.sources, expected: expected}
	observed, err := j.verify()
	if err != nil {
		return nil, err
	}
	r.observed = evDecode(observed)["status"] == "observed"
	r.row.set("jvmObservation", observed)
	return env, nil
}

func (r *studyArm) replay(p *comparisonEvidence) error {
	rec, arm, workflow, err := r.receipt(p)
	if err != nil {
		return err
	}
	base := p.dir.child("arms/" + r.id)
	controller := base.child("controller")
	rt, err := controller.controllerRuntime(p.shared.sources, p.execution, p.lock.ContentDigest)
	if err != nil {
		return err
	}
	report, err := r.bindHTTP(p, rt, base, rec)
	if err != nil {
		return err
	}
	env, err := r.verifyEnvironment(p, base, rec, arm, workflow)
	if err != nil {
		return err
	}
	driver, err := controller.driver(r.arm, rec, p.execution, rt.runtime, env)
	if err != nil {
		return err
	}
	if p.containers[driver.id] {
		return evIssue("ARM_DRIVER_REPLAY")
	}
	p.containers[driver.id] = true
	resources, err := base.resources(driver, rt, p.shared, r.arm, rec, p.execution, env)
	if err != nil {
		return err
	}
	r.resources = true
	resources.writeTo(r.row)
	metrics, err := bindStudyMetrics(p.plan, report)
	if err != nil {
		return err
	}
	elapsed, _ := workflow.duration().Float64()
	if !(elapsed/1e6+1 >= metrics.minimumMs) {
		return evIssue("WORKFLOW_ENVELOPE_TOO_SHORT")
	}
	r.metrics = metrics
	r.row.set("values", metrics.values.wire())
	if metrics.quality != nil {
		r.row.set("metricQuality", metrics.quality)
		r.issues = append(r.issues, metrics.issues...)
	}
	r.verified = true
	r.row.set("runtimeArtifactsConsistent", true)
	if evAt(report.report, "gates.correctness") != "passed" {
		r.status = "correctness-failed"
		r.issues = append(r.issues, "HTTP_CORRECTNESS_FAILED")
		return nil
	}
	for _, run := range report.runs {
		if len(asList(evAt(run, "issues"))) != 0 || metrics.failed+metrics.unknown > 0 {
			r.issues = append(r.issues, "HTTP_QUALITY_FAILED")
			return nil
		}
	}
	r.status = "ok"
	return nil
}
