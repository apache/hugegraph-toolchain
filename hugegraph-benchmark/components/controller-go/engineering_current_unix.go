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
	"os"
	"path/filepath"
	"slices"
	"time"
)

type currentAAReader struct {
	gateChecks
	ctx           context.Context
	dir, set, out string
	locked        map[string]evidenceObject
	part          engineeringPart
	refs, cert    evidenceObject
}

func (c *currentAAReader) file(path string, limit int64) (evidenceObject, presetFile) {
	if c.err != nil {
		return nil, presetFile{}
	}
	raw, err := calibrationRead(c.ctx, path, limit)
	switch evCode(err, "") {
	case "CALIBRATION_INPUT_FILE":
		c.need(false, "FILE_BUDGET")
	case "CALIBRATION_INPUT_CHANGED":
		c.need(false, "INPUT_CHANGED")
	default:
		c.check(err)
	}
	data := evDecode(raw)
	c.need(data != nil, "JSON")
	return data, lockedFile(filepath.Base(path), raw)
}
func (c *currentAAReader) member(name string) evidenceObject {
	entry := c.locked[name]
	c.need(entry != nil && evNumber(entry, "bytes") <= 8<<20, "PLAN_MEMBER")
	if c.err != nil {
		return evidenceObject{}
	}
	value, meta := c.file(filepath.Join(c.dir, name), int64(evNumber(entry, "bytes")))
	c.need(float64(meta.Bytes) == entry["bytes"] && meta.SHA256 == entry["sha256"], "PLAN_MEMBER_DIGEST")
	return evidenceObject{"value": value, "sha256": meta.SHA256}
}
func currentAAEntry(item any) bool {
	name := evText(item, "path")
	return validStudyPath(name) && localArtifactPath(name) && evInt(evAt(item, "bytes"), 0) && evSHA(evAt(item, "sha256"))
}

func currentAA(ctx context.Context, ref evidenceObject, out string, until time.Time, limit int64) (engineeringPart, evidenceObject, error) {
	c := currentAAReader{gateChecks: gateChecks{prefix: "CURRENT_AA"}, ctx: ctx, dir: asText(ref["planDirectory"]), set: asText(ref["executionSetFile"]), out: out, locked: map[string]evidenceObject{}, refs: evidenceObject{}}
	err := c.rebuild(ref, until, limit)
	return c.part, c.cert, err
}

func (c *currentAAReader) rebuild(ref evidenceObject, until time.Time, limit int64) error {
	c.need(limit >= 1<<20, "BUDGET")
	c.need(gateAbsolute(c.dir) && gateAbsolute(c.set) && gateAbsolute(c.out), "REFERENCE")
	lockPath := filepath.Join(c.dir, "plan.lock.json")
	lock, meta := c.file(lockPath, 32<<20)
	set, source := c.file(c.set, 8<<20)
	c.need(meta.SHA256 == ref["planLockSha256"] && source.SHA256 == ref["executionSetSha256"], "REFERENCE_DIGEST")
	files := asList(lock["files"])
	c.need(lock["kind"] == "http-calibration-plan-lock" && files != nil && len(files) <= 32768 && lock["contentDigest"] == evHash(files), "PLAN_LOCK")
	for _, item := range files {
		name := evText(item, "path")
		c.need(currentAAEntry(item) && c.locked[name] == nil, "PLAN_LOCK")
		if c.err != nil {
			return c.err
		}
		c.locked[name] = asObject(item)
	}
	plan := asObject(c.member("plan.json")["value"])
	trials := asList(plan["experiments"])
	c.need(evidenceFields(plan, evidenceObject{"schemaVersion": 2., "kind": "http-calibration-plan", "scenario": "repeatability-aa", "planDigest": lock["planDigest"]}) && len(trials) > 0 && len(trials) <= 10000, "V2_PLAN")
	for _, trial := range trials {
		dir := evText(trial, "directory")
		c.need(validStudyPath(dir) && localArtifactPath(dir), "V2_PLAN")
	}
	ms, n := evAt(plan, "budgets.maxReportMilliseconds"), evAt(plan, "budgets.maxReportBytes")
	c.need(withinInt(ms, 1000, 86400000) && withinInt(n, 66<<20, 512<<20), "PLAN_BUDGET")
	if c.err != nil {
		return c.err
	}
	duration, cap := time.Duration(ms.(float64))*time.Millisecond, int64(n.(float64))
	c.need(time.Until(until) >= duration+5*time.Second, "REPORT_TIME_RESERVE")
	c.need(limit >= cap+1<<20, "REPORT_BYTE_RESERVE")
	c.need(set["kind"] == "http-calibration-execution-set" && set["schemaVersion"] == 1. && set["planDigest"] == plan["planDigest"] && asList(set["experiments"]) != nil && len(asList(set["experiments"])) <= len(trials), "EXECUTION_SET")
	if c.err != nil {
		return c.err
	}
	p := missingEngineeringPart("repeatabilityAa", "")
	p.Method = "current fixed calibration report independently re-verifies original inputs"
	p.Gates["repeatability-aa"] = evidenceObject{"id": "repeatability-aa", "status": "unknown", "reason": "Current report unavailable", "plannedExperiments": len(trials), "experimentIds": evListField(trials, "id")}
	p.Digests = evidenceObject{"calibrationPlanLock": meta.SHA256, "executionSet": source.SHA256}
	p.Scope["kind"], p.Scope["modes"], p.Scope["experiments"], p.Scope["physicalArms"] = "current-version-aa-at-declared-loads", []any{plan["mode"]}, len(trials), nil
	p.Conditions = evidenceObject{"build": nil, "settings": nil, "environment": nil, "runtime": nil, "sourceSelection": nil, "profiles": []any{}}
	p.Limits = []string{"Missing, uncertain, degenerate or invalid experiments remain in the original denominator", "Current reporter only; no arbitrary old source/script execution or old-version compatibility inference", "No live attestation, stochastic independence, throughput capacity or whole-host exclusivity is proven"}
	c.part = p
	if err := os.Mkdir(c.out, 0700); err != nil {
		return err
	}
	if time.Until(until) < duration+5*time.Second {
		return evIssue("CURRENT_AA_REPORT_TIME_RESERVE")
	}
	receipt, status, code, err := currentAACommand(c.ctx, c.dir, c.set, c.out, duration)
	if err != nil {
		return err
	}
	if status != 0 {
		if code == "" {
			code = "CURRENT_AA_REPORT_UNAVAILABLE"
		}
		p.Gates["repeatability-aa"]["reason"] = code
	} else {
		c.checkResult(plan, source.SHA256, cap)
		if c.err != nil {
			return c.err
		}
		c.conditions(trials)
	}
	_, after := c.file(lockPath, 32<<20)
	_, input := c.file(c.set, 8<<20)
	c.need(after.SHA256 == meta.SHA256 && input.SHA256 == source.SHA256, "INPUT_CHANGED")
	if c.err != nil {
		return c.err
	}
	return c.seal(len(receipt))
}
func (c *currentAAReader) checkResult(plan evidenceObject, setSHA string, cap int64) {
	dir := filepath.Join(c.out, "report")
	summary, sm := c.file(filepath.Join(dir, "summary.json"), 8<<20)
	lock, lm := c.file(filepath.Join(dir, "evidence.lock.json"), 32<<20)
	rebuild, rm := c.file(filepath.Join(dir, "rebuild.lock.json"), 32<<20)
	c.need(evidenceFields(summary, evidenceObject{"schemaVersion": 2., "kind": "http-calibration-report", "planDigest": plan["planDigest"], "executionSetSha256": setSHA, "cancelled": false}) &&
		lock["kind"] == "http-calibration-report-lock" && lock["planDigest"] == plan["planDigest"] && asList(lock["files"]) != nil && lock["contentDigest"] == evHash(lock["files"]) && rebuild["kind"] == "http-calibration-rebuild-lock" && rebuild["resultContentDigest"] == lock["contentDigest"] && asList(rebuild["files"]) != nil, "REPORT_BINDING")
	if c.err != nil {
		return
	}
	inventory, err := engineeringInventory(c.ctx, dir, cap, true)
	c.check(err)
	expected := map[string]presetFile{lm.Path: lm, rm.Path: rm}
	for _, group := range []evidenceObject{lock, rebuild} {
		for _, item := range asList(group["files"]) {
			path := evText(item, "path")
			_, duplicate := expected[path]
			c.need(!duplicate && currentAAEntry(item) && len(expected) < 32770, "REPORT_INVENTORY")
			if c.err != nil {
				return
			}
			expected[path] = presetFile{path, int(evNumber(item, "bytes")), evText(item, "sha256")}
		}
	}
	c.need(len(inventory.files) == len(expected), "REPORT_INVENTORY")
	for _, f := range inventory.files {
		c.need(expected[f.Path] == f, "REPORT_LOCK_DIGEST")
	}
	c.need(expected["summary.json"] == sm, "REPORT_LOCK_DIGEST")
	trials := asList(summary["experiments"])
	c.same(evListField(trials, "id"), evListField(plan["experiments"], "id"), "EXPERIMENT_DENOMINATOR")
	gate := evFind(evAt(summary, "engineering.gates"), "id", "repeatability-aa")
	c.cert = asObject(summary["empiricalCertification"])
	c.need(gate != nil && gate["status"] == engineeringState(gate["status"]) && c.cert != nil, "ASSESSMENT")
	if c.err != nil {
		return
	}
	p := &c.part
	p.Status, p.Gates["repeatability-aa"], p.Verified = asText(gate["status"]), gate, summary["evidenceValid"] == true
	states := []evidenceObject{}
	for _, t := range trials {
		p.Verified = p.Verified && evAt(t, "status") == "reverified" && evAt(t, "evidenceValid") == true
		states = append(states, evidenceObject{"id": evAt(t, "id"), "state": evAt(t, "state"), "issues": evAt(t, "issues")})
	}
	p.Digests["summary"], p.Digests["reportLock"], p.Digests["rebuildLock"] = sm.SHA256, lm.SHA256, rm.SHA256
	sm.Path, lm.Path = "report/"+sm.Path, "report/"+lm.Path
	c.refs = evidenceObject{"summary": sm, "reportLock": lm, "originalExperimentIds": evListField(trials, "id"), "originalExperimentStates": states}
}
func currentOnly(values []any) any {
	if len(values) == 0 {
		return nil
	}
	for _, v := range values[1:] {
		if !evSame(v, values[0]) {
			return nil
		}
	}
	return values[0]
}
func (c *currentAAReader) conditions(trials []any) {
	p := &c.part
	profiles := []evidenceObject{}
	count := 0
	for i, t := range trials {
		prefix := evText(t, "directory") + "/"
		child := asObject(c.member(prefix + "plan.json")["value"])
		if c.err != nil {
			return
		}
		c.need(evInt(evAt(child, "budgets.armCount"), 1), "SHARED_CONDITIONS")
		count += int(evNumber(child, "budgets.armCount"))
		for _, key := range []string{"build", "settings", "environment"} {
			obj := c.member(prefix + evText(child, "sharedEvidence."+key+".path"))
			if i == 0 {
				p.Conditions[key] = obj
			} else {
				c.same(p.Conditions[key], obj, "SHARED_CONDITIONS")
			}
		}
		for _, slot := range []string{"A", "B"} {
			v := asObject(evAt(child, "variants."+slot))
			if v == nil {
				continue
			}
			profile := c.member(prefix + asText(v["profileFile"]))
			c.need(profile["sha256"] == v["profileSha256"], "PROFILE_REFERENCE")
			profile["id"] = evText(t, "id") + "/" + slot
			profiles = append(profiles, profile)
		}
	}
	names, rates := []string{}, []float64{}
	var inflight, warmup, duration []any
	for _, row := range profiles {
		profile := asObject(row["value"])
		for _, v := range asList(profile["cases"]) {
			names = append(names, evText(v, "id"))
		}
		for _, v := range asList(profile["loads"]) {
			if evAt(v, "model") == "open" {
				rates = append(rates, evNumber(v, "ratePerSecond"))
			}
			inflight = append(inflight, evAt(v, "maxInFlight"))
		}
		warmup = append(warmup, profile["warmupMs"])
		duration = append(duration, profile["durationMs"])
	}
	slices.Sort(names)
	slices.Sort(rates)
	p.Scope["caseIds"], p.Scope["ratesPerSecond"], p.Scope["physicalArms"] = slices.Compact(names), slices.Compact(rates), count
	p.Scope["maxInFlight"], p.Scope["warmupMs"], p.Scope["durationMs"] = currentOnly(inflight), currentOnly(warmup), currentOnly(duration)
	p.Conditions["profiles"] = profiles
	p.Limits = append(p.Limits, "Runtime selection and full measurement source are not inferred from the planner implementation; absent explicit assets remain unknown")
}
func (c *currentAAReader) seal(auditBytes int) error {
	raw, err := jsJSON(c.part)
	if err != nil {
		return err
	}
	doc := evDecode(raw)
	doc["gate"], doc["empiricalCertification"], doc["references"] = c.part.Gates["repeatability-aa"], c.cert, c.refs
	doc["inferenceAccepted"], doc["performanceAccepted"] = false, false
	data, err := prettyHTTPDocument(orderedObjectJSON(doc, "id rawVerified status verificationMethod gate gates empiricalCertification evidenceDigests references scope conditions limits inferenceAccepted performanceAccepted"))
	if err != nil {
		return err
	}
	lock, err := prettyHTTPDocument(evRecord("schemaVersion kind files", 1, "http-current-aa-contribution-lock", []presetFile{lockedFile("contribution.json", data)}))
	if err != nil {
		return err
	}
	if len(data)+auditBytes+len(lock) > 1<<20 {
		return evIssue("CURRENT_AA_METADATA_BYTES")
	}
	if err = publishWorkflowBytes(c.ctx, filepath.Join(c.out, "contribution.json"), data); err != nil {
		return err
	}
	path := filepath.Join(c.out, "contribution.lock.json")
	if err = publishWorkflowBytes(c.ctx, path, lock); err != nil {
		return err
	}
	if err = c.ctx.Err(); err != nil {
		_ = os.Remove(path)
	}
	return err
}
