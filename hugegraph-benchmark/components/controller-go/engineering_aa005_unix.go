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

import "math/big"

type aa005CohortCheck struct {
	*aa005Archive
	conditions       evidenceObject
	profiles         []evidenceObject
	assessments      []*aaAssessment
	runs, executions map[string]bool
	boot             string
	finish           *big.Int
}

func (a *aa005Archive) transfer() evidenceObject {
	source := a.json("source.lock.json", calibrationSourceSelection)
	a.need(evidenceFields(source, evidenceObject{"kind": "http-aa-cohort-005-frozen-source", "sourceFiles": 529., "totalBytes": 5592741.}), "SOURCE_SELECTION")
	a.rows("source", source, 529)
	const path = "remote/transfer-manifest.json"
	manifest := a.json(path, aa005ManifestSHA)
	a.need(evidenceFields(manifest, evidenceObject{"kind": "http-aa005-terminal-transfer", "schemaVersion": 1., "sourceLockSha256": calibrationSourceSelection}), "MANIFEST")
	names := a.rows("remote", manifest, 3229)
	transfer := a.json("remote/transfer-verification.json", aa005TransferSHA)
	a.need(evidenceFields(transfer, evidenceObject{"exactInventoryAndHashesVerified": true, "members": 3230., "payloadBytes": 779315781.}), "TRANSFER")
	size := 0
	for _, name := range names {
		size += a.files["remote/"+name].Bytes
	}
	a.need(float64(size) == manifest["payloadBytesExcludingManifest"] && float64(size+a.files[path].Bytes) == transfer["payloadBytes"], "MANIFEST_BYTES")
	a.tree("remote", append(names, "transfer-manifest.json", "transfer-verification.json"), "EXACT_INVENTORY")
	return source
}
func (a *aa005Archive) verify() (engineeringPart, evidenceObject, error) {
	p := missingEngineeringPart("aa005", "evidence-not-provided")
	a.lock(aa005Review+"/review.lock.json", aa005ReviewSHA, "", 25)
	review := a.json(aa005Review + "/review.json")
	a.need(evidenceFields(review, evidenceObject{"kind": "http-aa-original-local-review", "identity": "005", "rebuildCompleted": true, "evidenceValid": true, "frozenReportEvidenceValid": true, "originalSetUntouched": true, "originalCohortReportAvailable": false, "executedMeasurements": false, "performanceAccepted": false, "qualificationAccepted": false, "unexplainedOutputDifferences": []any{}}), "INDEPENDENT_REPLAY")
	source := a.transfer()
	if a.err != nil {
		return p, nil, a.err
	}
	planLock := a.lock(aa005Plan+"/plan.lock.json", aa005PlanSHA, "http-calibration-plan-lock", 47)
	plan := a.json(aa005Plan + "/plan.json")
	a.need(evidenceFields(plan, evidenceObject{"id": "http-aa-cohort-005", "schemaVersion": 2., "kind": "http-calibration-plan", "scenario": "repeatability-aa", "mode": "forward"}), "PLAN")
	digest, content := plan["planDigest"], planLock["contentDigest"]
	a.need(digest == planLock["planDigest"] && digest == review["planDigest"], "PLAN_DIGEST")
	a.same(evListField(plan["experiments"], "id"), aa005IDs, "EXPERIMENTS")
	verified := a.checkCommand("verify", "http.calibration.verify")
	a.need(verified["planDigest"] == digest && verified["contentDigest"] == content, "REPLAY_PLAN")
	replayed := a.checkCommand("report", "http.calibration.report")
	a.need(replayed["evidenceValid"] == true && replayed["experiments"] == 2., "REPLAY_REPORT")
	const report = aa005Review + "/report"
	extras := []string{"rebuild.lock.json"}
	for _, id := range aa005IDs {
		extras = append(extras, "rebuild/"+id+"-command.json")
	}
	resultLock := a.lock(report+"/evidence.lock.json", "", "http-calibration-report-lock", 15, extras...)
	rebuild := a.json(report + "/rebuild.lock.json")
	a.need(rebuild["kind"] == "http-calibration-rebuild-lock" && rebuild["resultContentDigest"] == resultLock["contentDigest"], "REBUILD_LOCK")
	a.rows(report, rebuild, 2)
	summary := a.json(report + "/summary.json")
	a.need(evidenceFields(summary, evidenceObject{"planDigest": digest, "planContentDigest": content, "evidenceValid": true, "cancelled": false, "performanceAccepted": false, "qualificationAccepted": false}), "SUMMARY")
	a.same(evListField(summary["experiments"], "id"), aa005IDs, "SUMMARY_EXPERIMENTS")
	const local = aa005Review + "/execution-set.local.json"
	for _, row := range [][2]string{{local, "../remote/run/cohort/"}, {aa005Cohort + "/execution-set.json", ""}} {
		set := a.json(row[0])
		a.need(evidenceFields(set, evidenceObject{"schemaVersion": 1., "kind": "http-calibration-execution-set", "planDigest": digest}), "EXECUTION_SET")
		trials := []evidenceObject{}
		for _, id := range aa005IDs {
			trials = append(trials, evidenceObject{"id": id, "executionDirectory": row[1] + "children/" + id + "/execution"})
		}
		a.same(set["experiments"], trials, "EXECUTION_SET")
	}
	a.need(a.files[local].SHA256 == summary["executionSetSha256"] && summary["executionSetSha256"] == review["localExecutionSetSha256"], "MAPPING_REFERENCE")
	workflow := a.json(aa005Cohort + "/workflow.json")
	lock := a.json(aa005Cohort + "/workflow.lock.json")
	a.need(lock["planSha256"] == a.files[aa005Cohort+"/workflow.json"].SHA256 && workflow["calibrationPlanDigest"] == digest && workflow["calibrationContentDigest"] == content, "WORKFLOW")
	a.same(evListField(workflow["children"], "id"), aa005IDs, "WORKFLOW_CHILDREN")
	c := aa005CohortCheck{aa005Archive: a, runs: map[string]bool{}, executions: map[string]bool{}}
	wire, _ := jsJSON(plan)
	policy := &calibrationPlan{calibrationSpec: &calibrationSpec{v2: true, policy: asObject(plan["acceptancePolicy"]), wire: evView(wire)}, plan: wire}
	for i, id := range aa005IDs {
		if !a.alive() {
			return p, nil, a.err
		}
		c.trial(i, id, gateItem(plan["experiments"], i), gateItem(summary["experiments"], i))
		policy.experiments = append(policy.experiments, calibrationExperiment{ID: id})
	}
	if a.err != nil {
		return p, nil, a.err
	}
	cohort := assessCohort(c.assessments, asObject(plan["assessment"]))
	a.same(summary["cohort"], cohort.wire, "COHORT_ASSESSMENT")
	a.same(review["cohort"], cohort.wire, "REVIEW_COHORT")
	decision := evDecode(policy.acceptance(c.assessments, cohort).wire())
	a.need(evidenceFields(summary, decision), "ACCEPTANCE_ASSESSMENT")
	gate := evFind(evAt(decision, "engineering.gates"), "id", "repeatability-aa")
	a.need(gate["status"] == "unknown" && evAt(decision, "empiricalCertification.status") == "uncertain", "ORIGINAL_LIMITS")
	for _, v := range c.assessments {
		a.need(v.state == "uncertain", "ORIGINAL_LIMITS")
	}
	const runtimePath = aa005Cohort + "/comparison-runtime.json"
	runtime := a.json(runtimePath)
	a.same(runtime, evAt(workflow, "runtime.comparisonRuntime"), "RUNTIME_SELECTION")
	ids := evAt(c.profiles[0], "value.benchmark.caseIds")
	for _, profile := range c.profiles {
		v := asObject(profile["value"])
		a.need(v["warmupMs"] == 30000. && v["durationMs"] == 120000., "PROFILE_SCOPE")
		a.same(v["loads"], []evidenceObject{{"id": "open-10", "model": "open", "ratePerSecond": 10, "maxInFlight": 4, "maxStartDelayMs": 1000}}, "PROFILE_SCOPE")
		a.same(evAt(v, "benchmark.caseIds"), ids, "CASE_SCOPE")
	}
	a.need(len(asList(ids)) == 11, "CASE_SCOPE")
	if err := a.finish(); err != nil {
		return p, nil, err
	}
	p.Verified, p.Method = true, "previous-independent-replay-chain/no-new-raw-analysis"
	gate["reason"] = "Both complete original experiments remain uncertain within their declared practical budgets"
	p.Gates["repeatability-aa"] = gate
	p.Digests = evidenceObject{"sourceSelection": calibrationSourceSelection, "originalManifest": aa005ManifestSHA, "independentReplay": aa005ReviewSHA, "calibrationPlanLock": aa005PlanSHA, "executionLocks": aa005Executions, "summary": a.files[report+"/summary.json"].SHA256}
	p.Scope = evidenceObject{"kind": "same-build-forward-aa-at-declared-fixed-load", "caseIds": ids, "modes": []string{"forward"}, "ratesPerSecond": []int{10}, "maxInFlight": 4, "warmupMs": 30000, "durationMs": 120000, "experiments": 2, "physicalArms": 16, "latencyMetric": "correctEndToEndMs.p99", "goodputRole": "quality"}
	p.Conditions = c.conditions
	p.Conditions["runtime"] = evidenceObject{"value": runtime, "sha256": a.files[runtimePath].SHA256}
	p.Conditions["sourceSelection"] = evidenceObject{"value": source, "sha256": calibrationSourceSelection}
	p.Conditions["profiles"] = c.profiles
	p.Limits = engineeringStrings(evidenceObject{"method": aa005Method, "newRawAnalysis": false, "oldCommandsExecuted": false, "liveAttestation": false, "originalCohortReportAvailable": false, "stochasticIndependenceProven": false, "throughputCapacityAssessed": false, "wholeHostExclusivityProven": false, "performanceAccepted": false, "qualificationAccepted": false, "inputBytesRead": a.used, "maxInputBytes": a.cap})
	return p, asObject(decision["empiricalCertification"]), nil
}

func (c *aa005CohortCheck) trial(i int, id string, frozen, record evidenceObject) {
	planDir := aa005Plan + "/" + asText(frozen["directory"])
	lock := c.lock(planDir+"/plan.lock.json", "", "http-comparison-content-lock", 20)
	plan := c.json(planDir + "/plan.json")
	digest, content := frozen["planDigest"], frozen["contentDigest"]
	c.need(plan["planDigest"] == digest && lock["planDigest"] == digest && lock["contentDigest"] == content && plan["schemaVersion"] == 2. && plan["comparison"] == "aa" && plan["purpose"] == "calibration", "CHILD_PLAN")
	c.same(plan["metricRoles"], evidenceObject{"latency": "inference", "goodput": "quality"}, "METRIC_ROLES")
	c.need(len(asList(plan["metricBindings"])) == 22 && len(asList(evAt(plan, "analysisPolicy.metrics"))) == 11 && len(asList(plan["blocks"])) == 4, "METRIC_DENOMINATOR")
	conditions := evidenceObject{}
	for _, key := range []string{"build", "settings", "environment"} {
		ref := asObject(evAt(plan, "sharedEvidence."+key))
		name := planDir + "/" + asText(ref["path"])
		value := c.json(name)
		c.need(c.files[name].SHA256 == ref["sha256"], "CONDITION_REFERENCE")
		conditions[key] = evidenceObject{"value": value, "sha256": ref["sha256"]}
	}
	if c.conditions == nil {
		c.conditions = conditions
	} else {
		c.same(conditions, c.conditions, "SHARED_CONDITIONS")
	}
	child := aa005Cohort + "/children/" + id
	dir := child + "/execution"
	executionLock := c.lock(dir+"/execution.lock.json", aa005Executions[i], "http-comparison-execution-lock", 1498)
	run := c.json(dir + "/execution.json")
	terminal := c.json(dir + "/terminal.json")
	execution := asText(run["executionId"])
	c.need(run["planDigest"] == digest && run["planContentDigest"] == content && executionLock["planDigest"] == digest && record["executionLockSha256"] == aa005Executions[i] && record["executionId"] == execution && !c.executions[execution], "EXECUTION_IDENTITY")
	c.executions[execution] = true
	ids := []string{}
	for _, block := range asList(plan["blocks"]) {
		for _, arm := range asList(evAt(block, "arms")) {
			runID := evText(arm, "runId")
			c.need(!c.runs[runID], "RUN_DENOMINATOR")
			c.runs[runID] = true
			ids = append(ids, runID)
		}
	}
	c.need(len(ids) == 8, "RUN_DENOMINATOR")
	c.same(evListField(run["receipts"], "runId"), ids, "RECEIPTS")
	c.same(record["runIds"], ids, "REPORT_RUN_IDS")
	c.need(terminal["finishedMonotonicNs"] == record["finishedMonotonicNs"] && run["registeredMonotonicNs"] == record["registeredMonotonicNs"] && run["hostBootId"] == record["hostBootId"], "WINDOW_REFERENCE")
	start, e1 := evNs(run["registeredMonotonicNs"])
	finish, e2 := evNs(terminal["finishedMonotonicNs"])
	c.need(e1 == nil && e2 == nil && start.Cmp(finish) < 0 && (c.finish == nil || c.boot != run["hostBootId"] || c.finish.Cmp(start) <= 0), "EXECUTION_OVERLAP")
	c.boot, c.finish = asText(run["hostBootId"]), finish
	runtime := c.json(child + "/runtime.json")
	runtimeLock := c.json(child + "/runtime.lock.json")
	meta := c.files[child+"/runtime.json"]
	c.need(run["runtimeDigest"] == c.files[child+"/runtime.lock.json"].SHA256 && evidenceFields(asObject(runtimeLock["runtime"]), evidenceObject{"sha256": meta.SHA256, "bytes": float64(meta.Bytes), "path": "runtime.json"}) && runtime["planDigest"] == digest, "RUNTIME_CHAIN")
	for _, slot := range []string{"A", "B"} {
		variant := asObject(evAt(plan, "variants."+slot))
		name := planDir + "/" + asText(variant["profileFile"])
		value := c.json(name)
		c.need(c.files[name].SHA256 == variant["profileSha256"] && variant["mode"] == "forward", "PROFILE_REFERENCE")
		c.profiles = append(c.profiles, evidenceObject{"id": id + "/" + slot, "value": value, "sha256": variant["profileSha256"]})
	}
	original, replay := child+"/analysis", aa005Review+"/report/experiments/"+id
	for _, root := range []string{original, replay} {
		c.lock(root+"/evidence.lock.json", "", "http-paired-adapter-output-lock", 5)
	}
	for _, file := range []string{"analysis.json", "observations.json", "verification.json", "report.html"} {
		c.need(c.files[original+"/"+file].SHA256 == c.files[replay+"/"+file].SHA256, "CORE_REPLAY_BYTES")
	}
	c.need(c.files[replay+"/evidence.lock.json"].SHA256 == record["adapterLockSha256"], "ADAPTER_REFERENCE")
	verification, analysis := c.json(replay+"/verification.json"), c.json(replay+"/analysis.json")
	c.need(verification["planDigest"] == digest && verification["valid"] == true && verification["statisticsEligible"] == true && len(asList(analysis["cells"])) == 11, "REPLAY_QUALITY")
	if c.err != nil {
		return
	}
	v, _ := jsJSON(verification)
	data, _ := jsJSON(analysis)
	assessed := assessAA(v, data, nil)
	c.need(evidenceFields(record, evDecode(assessed.row.wire())), "EXPERIMENT_ASSESSMENT")
	c.assessments = append(c.assessments, assessed)
}
