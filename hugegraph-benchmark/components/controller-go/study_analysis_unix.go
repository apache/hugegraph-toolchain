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
	"strings"
)

type comparisonResult struct {
	display                           json.RawMessage
	Normalized                        json.RawMessage `json:"normalized"`
	Verification                      json.RawMessage `json:"verification"`
	Analysis                          json.RawMessage `json:"analysis"`
	Context                           json.RawMessage `json:"reportContext"`
	eligible, valid, single, goEngine bool
	count                             int
}

func normalizeStudy(ctx context.Context, dist, plan, execution string, summaries bool) (*comparisonResult, error) {
	p, err := readComparisonEvidence(ctx, dist, plan, execution, summaries)
	if err != nil {
		return nil, err
	}
	if err = p.verify(); err != nil {
		return nil, err
	}
	return p.analyze()
}

func (p *comparisonEvidence) reportContext() json.RawMessage {
	c := newGraphState()
	p.wire.copyTo(c, "metricBindings")
	if p.plan["schemaVersion"] != 1.0 {
		c.set("comparisonSchemaVersion", p.wire["schemaVersion"])
		if !p.single {
			p.wire.copyTo(c, "metricRoles")
		}
	}
	p.wire.copyTo(c, "comparison purpose suite")
	modes := newGraphState()
	for _, key := range []string{"A", "B", "O"} {
		if variant := p.wire.child("variants").child(key); variant != nil {
			modes.set(key, variant["mode"])
		}
	}
	c.set("modes", modes.wire())
	return c.wire()
}
func (p *comparisonEvidence) gates() *graphState {
	out := newGraphState()
	allRaw, allVerified, allResource, allJVM, allAssociated := true, true, true, true, true
	pass, fail, unknown := 0, 0, 0
	for _, r := range p.rows {
		allRaw = allRaw && r.validRaw
		allVerified = allVerified && r.verified
		allResource = allResource && r.resources
		allJVM = allJVM && r.observed
		allAssociated = allAssociated && r.associated
		pass += r.metrics.passed
		fail += r.metrics.failed
		unknown += r.metrics.unknown
	}
	status := func(ok bool) string {
		if ok {
			return "passed"
		}
		return "failed"
	}
	if p.plan["schemaVersion"] != 1.0 {
		out.set("metricQuality", evRecord("status plannedMetrics passedMetrics failedMetrics unknownMetrics scope", status(fail+unknown == 0), pass+fail+unknown, pass, fail, unknown, "All declared goodput metrics retain raw accounting, correctness/quality and minimum observation checks; no throughput inference or capacity claim"))
	}
	const fields = "status scope limits"
	out.set("rawEvidence", evRecord(fields, status(allRaw), "Locked HTTP suite, request inventory, byte/accounting/timeline, answer checks and metrics reanalyzed", "Response bodies are runner-checked hashes; server provenance is not established by HTTP alone"))
	consistency := "failed"
	if allVerified {
		consistency = "consistent"
	}
	out.set("runtimeArtifacts", evRecord(fields, consistency, "Same frozen distribution/JDK/config; recorded target Docker identity/isolation and unforced stop; raw mode stacks", "Artifact consistency, not independent live attestation; mode sentinel response bodies are not retained"))
	window := "Controller envelope includes warmup/measurement/drain; new raw phase brackets are revalidated, host association remains unverified; legacy phase clocks unavailable"
	if p.goEngine {
		window = "Controller envelope includes warmup/measurement/drain; each Go process/host link is verified separately; fine collector/JVM phase attribution is not granted"
	}
	out.set("workflowWindow", window)
	out.set("preRegistration", "Locked controller registration precedes dispatch in same boot clock; not a third-party timestamp")
	out.set("environment", "pending-measurement-window-interference-evidence")
	out.set("driverLifecycle", evRecord("status scope", status(allResource), "Driver inspect identity, read-only mounts, limits, normal exit and procfs PID/starttime/namespace mapping"))
	out.set("resources", evRecord(fields, status(allResource), "Collector lock, original samples, identities, counters, summaries and controlled-stop workflow coverage", "Missing metrics remain explicit; final identity read is producer-attested; host exclusivity and overhead uncalibrated"))
	jvm := "not-enabled"
	if jsTruthy(p.shared.settings["jvmObservation"]) {
		jvm = "partial-or-unavailable"
		if allJVM {
			jvm = "observed"
		}
	}
	out.set("jvmObservation", evRecord(fields, jvm, "Frozen startup preset, raw stdout/capture, process/JDK identity and independent parser reconstruction", "JVM-to-host clock and phase attribution unverified; observer overhead and warmup stability uncalibrated"))
	out.set("driverHeadroom", "pending-independent-calibration")
	out.set("calibration", "pending-A/A-regression-saturation")
	if p.goEngine {
		out.set("goProcessHostAssociation", evRecord("status scope", status(allAssociated), "Actual held Go process identities and raw phase intervals; collector/JVM fine attribution and calibration remain separate"))
	}
	return out
}

func (r *studyArm) normalized() json.RawMessage {
	digest, kind := r.raw, "http-raw-manifest"
	if digest == "" {
		digest = evHash(evidenceObject{"runId": r.id, "issues": r.issues})
		kind = "adapter-rejection"
	}
	return evRecord("runId evidenceSha256 evidenceKind variantDigest conditionsDigest status values", r.id, digest, kind, r.arm["variantDigest"], r.blockSpec["conditionsDigest"], r.status, r.metrics.inference.wire())
}
func (p *comparisonEvidence) analyze() (*comparisonResult, error) {
	out := &comparisonResult{Context: p.reportContext(), single: p.single, goEngine: p.goEngine, count: len(p.rows), valid: true}
	rows := make([]json.RawMessage, 0, len(p.rows))
	for _, r := range p.rows {
		rows = append(rows, r.row.wire())
		out.valid = out.valid && r.status == "ok"
	}
	gates := p.gates()
	v := newGraphState()
	v.set("schemaVersion", 1)
	v.set("reportContext", out.Context)
	if p.single {
		v.set("kind", "http-observation-evidence-verification")
		v.set("design", "single-observation")
		v.set("inferenceAccepted", false)
	} else {
		v.set("kind", "http-paired-evidence-verification")
	}
	v.set("planDigest", p.lock.PlanDigest)
	v.set("planContentDigest", p.lock.ContentDigest)
	v.set("executionLockSha256", p.inv.lockSHA)
	v.set("valid", out.valid)
	v.set("rows", rows)
	v.set("globalIssues", p.global)
	v.set("performanceAccepted", false)
	v.set("gates", gates.wire())
	if p.goEngine {
		v.set("executorEngine", "go-http-v1")
	}
	proof := evRecord("executionLockSha256 planDigest valid", p.inv.lockSHA, p.lock.PlanDigest, out.valid)
	if p.single {
		observed := 0
		entries := []json.RawMessage{}
		for _, r := range p.rows {
			var sha any
			if r.raw != "" {
				sha = r.raw
			}
			entries = append(entries, evRecord("runId observationId arm expectedMode status issues evidenceSha256 metrics", r.id, r.block, "O", r.mode, r.status, r.issues, sha, evView(r.metrics.quality)["metrics"]))
		}
		if out.valid {
			observed = 1
		}
		out.Normalized = evRecord("schemaVersion kind origin design policy observations verification performanceAccepted", 1, "normalized-http-observations", "http-single-observation-adapter-v1", "single-observation", p.wire["analysisPolicy"], entries, proof, false)
		out.Analysis = evRecord("schemaVersion kind algorithm design plannedObservations observedComplete observations statisticsEligible inferenceAccepted performanceAccepted limits", 1, "http-single-observation-analysis", "http-single-observation-v1", "single-observation", 1, observed, entries, false, false, false, "One fresh-process observation; no pairs, repeatability, confidence interval or statistical acceptance")
	} else {
		blocks := []json.RawMessage{}
		for i := 0; i < len(p.rows); i += 2 {
			if i+1 >= len(p.rows) || p.rows[i].block != p.rows[i+1].block {
				return nil, evIssue("HTTP_EVIDENCE_DESIGN")
			}
			spec := p.rows[i].blockSpec
			block := newGraphState()
			block.set("id", spec["id"])
			block.set("observedOrder", spec["order"])
			for _, r := range p.rows[i : i+2] {
				name := "candidate"
				if r.name == "A" {
					name = "baseline"
				}
				block.set(name, r.normalized())
			}
			blocks = append(blocks, block.wire())
		}
		origin := "http-paired-evidence-adapter-v" + evString(p.plan["schemaVersion"])
		out.Normalized = evRecord("schemaVersion kind origin policy blocks verification performanceAccepted", 1, "normalized-paired-observations", origin, p.wire["analysisPolicy"], blocks, proof, false)
		analysis, err := analyzePairedEffects(p.dir.ctx, out.Normalized, true)
		if err != nil {
			return nil, err
		}
		out.eligible = out.valid
		for _, cell := range analysis.Cells {
			out.eligible = out.eligible && len(cell.Issues) == 0
		}
		a, err := readGraphState(analysis.Gates)
		if err != nil {
			return nil, err
		}
		a.set("rawEvidence", gates.get("rawEvidence"))
		a.set("httpRuntimeEvidence", gates.get("runtimeArtifacts"))
		analysis.Gates = a.wire()
		out.display, err = jsJSON(analysis)
		if err == nil {
			out.Analysis, err = studyJSON(out.display)
		}
		if err != nil {
			return nil, err
		}
	}
	v.set("statisticsEligible", out.eligible)
	out.Verification = v.wire()
	return out, nil
}

func pairedEvidenceOutcome(data json.RawMessage, err error) (json.RawMessage, error) {
	if err == nil {
		return evRecord("ok data", true, data), nil
	}
	issue := studyFailure(err, "ADAPTER_IO_OR_CONTRACT")
	if strings.HasPrefix(issue.code, "COMPARISON_") || evCode(err, "") == "" {
		issue = &studyProblem{"ADAPTER_IO_OR_CONTRACT", "Cannot read or write bounded evidence"}
	}
	problem := evRecord("code message retryable nextAction", issue.code, issue.message, false, "Inspect retained evidence; use a new plan for any new execution")
	f := checkpointFault("HTTP_COMPARISON_FAILED", "Comparison component failed; inspect its diagnostic and the same attempt", 6)
	f.Details = evRecord("ok error", false, problem)
	return nil, f
}
