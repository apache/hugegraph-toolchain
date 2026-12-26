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

import "encoding/json"

type comparisonBudget struct {
	arms, armMax   int64
	estimate, wire json.RawMessage
}

func (s *comparisonSpec) budget(p *comparisonProfile, source json.RawMessage, inputs []presetFile, work int64) (comparisonBudget, error) {
	b := comparisonBudget{arms: int64(len(s.arms) * len(s.blocks))}
	value := func(k string) int64 { return int64(evidenceNumber(s.budgets, k)) }
	n := int64(len(p.cases))
	groups := n * int64(len(p.Loads))
	sessions := groups + 2*n
	var live, clock, metadata int64
	if p.SchemaVersion == 2 {
		live = sessions * 20000
		metadata = sessions*(6*65536+8*4096) + 2<<20
	}
	if p.ClockReference != nil {
		spec := p.ClockReference.Spec
		clock = sessions * (spec.WallMs + spec.FinishMs + 100)
		metadata += sessions * (4*spec.MaxRawBytes + 65536)
	}
	probes := n * (p.RequestTimeoutMs + p.DrainMs + 1000)
	base := groups*(p.WarmupMs+p.DurationMs+2*p.DrainMs+1000) + 2*probes + live + clock
	if base > 3600000 {
		return b, comparisonIssue("TIME_BUDGET", "One HTTP workflow exceeds its one-hour bound")
	}
	workflow := base + 60000
	b.armMax = workflow + value("modeProbeMs")
	for _, key := range armPhases {
		b.armMax += value(key)
	}
	fixed := groups * (p.WarmupMs + p.DurationMs)
	total := value("maxTotalMilliseconds")
	if s.version == 3 && total < b.arms*(fixed+value("settleMs"))+value("stopMs")+10000 {
		return b, comparisonIssue("TIME_BUDGET", "Total deadline does not cover fixed warmup/measurement/settle and terminal reserve")
	}
	analysis := max(int64(evidenceNumber(s.analysis, "maxMilliseconds")), value("sealAndAnalyzeMs"))
	required := b.arms*b.armMax + analysis
	hard := s.budgets["budgetMode"] == "total"
	if !hard && required > total {
		return b, comparisonIssue("TIME_BUDGET", "Lifecycle, both mode probes, workflow and analysis exceed total deadline")
	}
	raw, err := prettyHTTPDocument(source)
	if err != nil {
		return b, err
	}
	metadata += int64(len(raw))*(groups+2) + 65536*(2*groups+2*n+4)
	for _, file := range inputs {
		metadata += int64(file.Bytes)
	}
	evidence := value("maxEvidenceBytesPerArm")
	if p.maxTrace+metadata > evidence {
		return b, comparisonIssue("EVIDENCE_BUDGET", "Per-arm evidence cap does not cover trace plus frozen metadata allowance")
	}
	full := b.arms*evidence + 64<<20
	if full > value("maxTotalEvidenceBytes") {
		return b, comparisonIssue("EVIDENCE_BUDGET", "All arm evidence caps plus plan/analysis reserve exceed total evidence budget")
	}
	d, _ := readGraphState(s.raw.get("budgets"))
	d.set("workflowMaxMilliseconds", workflow)
	d.set("armCount", b.arms)
	d.set("armMaxMilliseconds", b.armMax)
	d.set("requiredTotalMilliseconds", required)
	d.set("requiredTotalEvidenceBytes", full)
	d.set("analysisWork", work)
	d.set("metadataAllowanceBytesPerArm", metadata)
	if s.version == 3 {
		d.set("enforcedTotalMilliseconds", total)
		d.set("stageSumFitsTotal", required <= total)
		d.set("terminalEvidenceReserveMilliseconds", 10000)
	}
	b.wire = d.wire()
	counts := evidenceObject{"cases": n, "loadPoints": len(p.Loads), "caseLoadGroups": groups, "blocks": len(s.blocks), "arms": b.arms, "httpRuns": groups * b.arms, "preflightRequests": n * b.arms, "postcheckRequests": n * b.arms}
	if s.single {
		counts["observations"], counts["pairs"] = 1, 0
	}
	baseline := orderedObjectJSON(evidenceObject{"warmupPerRun": p.WarmupMs, "measurementPerRun": p.DurationMs, "perArm": fixed, "total": fixed * b.arms, "settleTotal": value("settleMs") * b.arms,
		"includingSettleTotal": (fixed + value("settleMs")) * b.arms}, "warmupPerRun measurementPerRun perArm total settleTotal includingSettleTotal")
	estimate := newGraphState()
	estimate.set("schemaVersion", 1)
	estimate.set("confidence", "low")
	estimate.set("counts", orderedObjectJSON(counts, "cases loadPoints caseLoadGroups blocks arms httpRuns preflightRequests postcheckRequests observations pairs"))
	estimate.set("fixedBaselineMilliseconds", baseline)
	estimate.set("normalEtaMilliseconds", nil)
	upper := required
	if hard {
		upper = total
	}
	estimate.set("safetyUpperBoundMilliseconds", upper)
	if s.version == 3 {
		estimate.set("stageSumMaximumMilliseconds", required)
		estimate.set("budgetMode", s.budgets["budgetMode"])
		estimate.set("completionGuaranteed", false)
	}
	overhead := newGraphState()
	allowance := func(key string, ms int64) {
		overhead.set(key, evidenceObject{"normalMilliseconds": nil, "safetyAllowanceMilliseconds": ms})
	}
	allowance("prepare", b.arms*value("prepareMs"))
	allowance("startup", b.arms*value("startMs"))
	allowance("modeChecks", b.arms*2*value("modeProbeMs"))
	allowance("preflight", b.arms*probes)
	allowance("postcheck", b.arms*probes)
	allowance("drain", b.arms*groups*2*p.DrainMs)
	allowance("analysis", b.arms*value("sealAndAnalyzeMs")+analysis)
	allowance("cleanup", b.arms*value("stopMs"))
	if p.SchemaVersion == 2 {
		allowance("liveProcessIdentity", b.arms*live)
	}
	if p.ClockReference != nil {
		allowance("clockReference", b.arms*clock)
	} else {
		overhead.set("clockReference", evidenceObject{"normalMilliseconds": 0, "safetyAllowanceMilliseconds": 0})
	}
	estimate.set("overheads", overhead.wire())
	estimate.set("basis", []string{
		"Sequential arms and case/load groups with profile.repeats=1; baseline is configured warmup and measurement time for a completed run, plus settle reported separately",
		"Normal startup, checks, response/drain, process scheduling, evidence sealing and analysis times have no measured model; normal ETA remains unknown",
		"Overhead allowances are conservative execution reserves, not measured costs or a normal ETA; the full safety bound also includes workflow scheduling/startup reserves",
		"Sampling bounds describe possible counts only; no target throughput, driver headroom, stable warmup or performance acceptance is inferred",
	})
	b.estimate = estimate.wire()
	return b, nil
}
