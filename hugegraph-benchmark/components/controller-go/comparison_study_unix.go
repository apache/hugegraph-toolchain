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
	"encoding/json"
	"math"
	"slices"
	"strings"
)

const comparisonReset = "new-process-per-arm;dedicated-empty-target;no-os-cache-dropping"

// All inputs have been schema checked. A canonicalization failure still
// prevents publication, including when only a nested extension was invalid.
func (s *comparisonSpec) hash(value any) string {
	if s.hashError != nil {
		return strings.Repeat("0", 64)
	}
	raw, err := jsJSON(value)
	var digest string
	if err == nil {
		digest, err = comparisonDigest(raw)
	}
	if err != nil {
		s.hashError = err
		return strings.Repeat("0", 64)
	}
	return digest
}

type comparisonFamily struct {
	metrics, bindings, bounds []json.RawMessage
}

func (s *comparisonSpec) family(p *comparisonProfile) (comparisonFamily, error) {
	var f comparisonFamily
	if len(p.cases)*len(p.Loads)*2 > 128 {
		return f, comparisonIssue("FAMILY_BUDGET", "Complete case x load x primary-metric family exceeds 128; freeze smaller explicit load strata")
	}
	for _, id := range p.cases {
		for _, load := range p.Loads {
			for _, kind := range []string{"latency", "goodput"} {
				path, unit, direction := "correctCompletedInWindowPerSecond", "requests/s", "higher"
				obs := "derive-correct-completions-in-measurement-window-from-verified-trace"
				if kind == "latency" {
					prefix := "correctResponseMs."
					if load.Model == "open" {
						prefix = "correctEndToEndMs."
					}
					path, unit, direction, obs = prefix+s.quantile, "ms", "lower", prefix+"count"
				}
				binding := evidenceObject{"caseId": id, "loadId": load.ID, "repeat": 0, "valuePath": path}
				key := "metric-" + s.hash(binding)[:32]
				binding["id"], binding["kind"], binding["observations"] = key, kind, obs
				threshold := evidenceChild(s.analysis, kind)
				minimum := evidenceNumber(threshold, "minimumObservations")
				if s.version >= 2 {
					binding["role"] = s.roles[kind]
					if s.single {
						binding["role"] = "descriptive"
						if kind == "latency" && s.quantile == "p99" {
							minimum = max(1000, minimum)
						}
					}
					binding["minimumObservations"] = minimum
				}
				f.bindings = append(f.bindings, orderedObjectJSON(binding, "id caseId loadId repeat valuePath kind observations role minimumObservations"))
				if s.single || s.version == 1 || binding["role"] == "inference" {
					metric := evidenceObject{"id": key, "unit": unit, "better": direction, "minimumObservations": threshold["minimumObservations"]}
					if s.single {
						metric["minimumObservations"] = minimum
					} else {
						metric["relativeBudget"], metric["absoluteBudget"] = threshold["relativeBudget"], threshold["absoluteBudget"]
					}
					f.metrics = append(f.metrics, orderedObjectJSON(metric, "id unit better relativeBudget absoluteBudget minimumObservations"))
				}
				cap := float64(p.MaxRequestsPerPhase)
				bound := "request-cap-only"
				note := "request cap only; without measured closed-loop throughput, sample reachability and actual correct observations remain unknown"
				var reachable any
				if load.Model == "open" {
					cap = min(cap, math.Ceil(float64(p.DurationMs)*load.RatePerSecond/1000))
					reachable = true
					bound = "planned-arrival-upper-bound"
					note = "planned-arrival upper bound only; correct observations, throughput and driver headroom remain unknown"
				}
				if minimum > cap {
					reachable = false
				}
				f.bounds = append(f.bounds, orderedObjectJSON(evidenceObject{
					"metricId": key, "loadModel": load.Model, "boundKind": bound, "maximumPossibleObservations": cap, "estimatedObservations": nil, "estimatedCorrectRequestsPerSecond": nil,
					"minimumRequiredObservations": minimum, "minimumPotentiallyReachable": reachable, "interpretation": note,
				}, "metricId loadModel boundKind maximumPossibleObservations estimatedObservations estimatedCorrectRequestsPerSecond minimumRequiredObservations minimumPotentiallyReachable interpretation"))
			}
		}
	}
	return f, s.hashError
}

func (s *comparisonSpec) policy(f comparisonFamily, contexts *graphState, digests map[string]string) (json.RawMessage, int64, error) {
	policy := newGraphState()
	policy.set("schemaVersion", 1)
	if s.single {
		policy.set("kind", "http-observation-analysis-policy")
		policy.set("id", s.obj["id"])
		policy.set("algorithm", "http-single-observation-v1")
		policy.set("maxMilliseconds", s.analysis["maxMilliseconds"])
		policy.set("metrics", f.metrics)
	} else {
		policy.set("kind", "paired-analysis-policy")
		policy.set("id", s.obj["id"])
		policy.set("algorithm", pairedAlgorithm)
		a, _ := readGraphState(s.raw.get("analysis"))
		a.remove("latency")
		a.remove("goodput")
		presetAddProperties(policy, a)
		policy.set("orderSeed", s.obj["orderSeed"])
		policy.set("blockIds", s.blocks)
		policy.set("metrics", f.metrics)
		policy.set("baselineDigest", digests["A"])
		policy.set("candidateDigest", digests["B"])
	}
	policy.set("contexts", contexts.wire())
	raw := policy.wire()
	if s.single {
		return raw, 0, nil
	}
	cfg, err := readPairedPolicy(raw)
	if err != nil {
		return nil, 0, comparisonIssue("POLICY", "Invalid paired analysis parameters or thresholds")
	}
	if cfg.minimum > len(s.blocks) {
		return nil, 0, comparisonIssue("POLICY", "minimumPairs exceeds planned blocks")
	}
	if float64(cfg.replicates)*cfg.alpha/(4*float64(len(cfg.metrics))) < float64(cfg.minTail) {
		return nil, 0, comparisonIssue("PRECISION", "Bootstrap budget cannot resolve the complete predeclared family tails")
	}
	work := int64(len(s.blocks)) * int64(cfg.replicates) * int64(len(f.metrics))
	if work > int64(cfg.work) {
		return nil, 0, comparisonIssue("ANALYSIS_BUDGET", "Frozen statistical work exceeds maxWork")
	}
	return raw, work, nil
}

type frozenStudy struct {
	request, plan, estimate json.RawMessage
	profiles                map[string][]byte
	bounds                  []json.RawMessage
	count                   int64
	digest                  string
}

func (s *comparisonSpec) build(p *comparisonProfile, inputs, targets []presetFile, implementation json.RawMessage) (*frozenStudy, error) {
	if p.purpose != s.obj["purpose"] {
		return nil, comparisonIssue("PURPOSE", "Profile and comparison purpose differ")
	}
	if len(targets) > 32 {
		return nil, comparisonIssue("ATTACHMENT_LIMIT", "Comparison profiles include three shared attachments; original HTTP plan permits at most 29")
	}
	shared, _ := readGraphState(s.raw.get("sharedEvidence"))
	for _, role := range sharedRoles {
		file, _ := readGraphState(shared.get(role))
		file.set("path", "inputs/"+role+".json")
		shared.set(role, file.wire())
	}
	normalized, _ := readGraphState(s.raw.wire())
	normalized.set("sharedEvidence", shared.wire())
	sourceProfile := p.withTarget("__declared-comparison-mode__", targets, "")
	var imp viewObject
	if err := json.Unmarshal(implementation, &imp); err != nil {
		return nil, err
	}
	invariants := evidenceObject{"profile": sourceProfile, "sharedEvidence": shared.wire(), "suite": p.wire.get("benchmark"), "resetProtocol": comparisonReset, "sourceFiles": imp["files"]}
	base := s.hash(invariants)
	digests := map[string]string{}
	for _, arm := range s.arms {
		digests[arm] = s.hash(evidenceObject{"build": evidenceChild(s.shared, "build")["sha256"], "settings": evidenceChild(s.shared, "settings")["sha256"], "mode": s.modes[arm]})
	}
	family, err := s.family(p)
	if err != nil {
		return nil, err
	}
	contexts := newGraphState()
	ordered := slices.Clone(s.blocks)
	slices.SortStableFunc(ordered, func(a, b string) int { return int(configIndex(a)) - int(configIndex(b)) })
	for _, id := range ordered {
		contexts.set(id, s.hash(evidenceObject{"conditionsBaseDigest": base, "blockId": id}))
	}
	policy, work, err := s.policy(family, contexts, digests)
	if err != nil {
		return nil, err
	}
	budget, err := s.budget(p, sourceProfile, inputs, work)
	if err != nil {
		return nil, err
	}
	built := &frozenStudy{request: normalized.wire(), profiles: map[string][]byte{}, estimate: budget.estimate, bounds: family.bounds, count: budget.arms}
	orders := map[string]string{s.blocks[0]: "O"}
	if !s.single {
		orders = pairedOrders(s.blocks, asText(s.obj["orderSeed"]))
	}
	identity := s.hash(evidenceObject{"request": built.request, "invariants": invariants, "inputFiles": inputs, "policy": policy})
	variants := newGraphState()
	for _, arm := range s.arms {
		encoded, err := prettyHTTPDocument(p.withTarget(asText(s.modes[arm]), targets, "../"))
		if err != nil {
			return nil, err
		}
		built.profiles[arm] = encoded
		variants.set(arm, orderedObjectJSON(evidenceObject{"mode": s.modes[arm], "variantDigest": digests[arm], "profileFile": "profiles/" + arm + ".json", "profileSha256": evidenceSHA(encoded)}, "mode variantDigest profileFile profileSha256"))
	}
	position := 0
	blocks := make([]json.RawMessage, 0, len(s.blocks))
	for _, id := range s.blocks {
		arms := []json.RawMessage{}
		for _, arm := range strings.Split(orders[id], "") {
			run := "arm-" + s.hash(evidenceObject{"identityDigest": identity, "blockId": id, "arm": arm})[:40]
			arms = append(arms, orderedObjectJSON(evidenceObject{
				"arm": arm, "position": position, "runId": run, "variantDigest": digests[arm], "profileFile": "profiles/" + arm + ".json", "profileSha256": evidenceSHA(built.profiles[arm]), "expectedMode": s.modes[arm],
				"maxMilliseconds": budget.armMax, "maxEvidenceBytes": s.budgets["maxEvidenceBytesPerArm"],
			}, "arm position runId variantDigest profileFile profileSha256 expectedMode maxMilliseconds maxEvidenceBytes"))
			position++
		}
		blocks = append(blocks, orderedObjectJSON(evidenceObject{"id": id, "order": orders[id], "conditionsDigest": contexts.get(id), "arms": arms}, "id order conditionsDigest arms"))
	}
	payload := newGraphState()
	payload.set("schemaVersion", s.version)
	payload.set("kind", "http-comparison-plan")
	for _, key := range []string{"id", "purpose", "comparison"} {
		payload.set(key, s.obj[key])
	}
	if !s.single && s.version >= 2 {
		payload.set("metricRoles", s.raw.get("metricRoles"))
	}
	if s.single {
		payload.set("design", "single-observation")
	}
	payload.set("status", "awaiting-calibration-and-execution")
	payload.set("identityDigest", identity)
	payload.set("sourceFiles", inputs)
	payload.set("implementation", implementation)
	payload.set("suite", p.wire.get("benchmark"))
	payload.set("conditionsBaseDigest", base)
	payload.set("sharedEvidence", shared.wire())
	if s.single {
		payload.set("declaredVariable", nil)
	} else {
		payload.set("declaredVariable", "gremlinserver.rest_execution_mode")
	}
	payload.set("variants", variants.wire())
	payload.set("analysisPolicy", policy)
	payload.set("metricBindings", family.bindings)
	payload.set("samplingBounds", family.bounds)
	payload.set("estimate", built.estimate)
	payload.set("blocks", blocks)
	payload.set("budgets", budget.wire)
	payload.set("executionContract", json.RawMessage(comparisonExecution))
	payload.set("gates", json.RawMessage(`{"prospectiveExecutionVerified":false,"runtimeIdentityVerified":false,"calibrationAccepted":false,"automaticGateEnabled":false}`))
	payload.set("parametersStatus", "provisional-for-functional-or-calibration-work; formal-profile-calibration-pending")
	payload.set("executed", false)
	payload.set("inferenceAccepted", false)
	payload.set("performanceAccepted", false)
	built.digest = s.hash(payload.wire())
	if s.hashError != nil {
		return nil, s.hashError
	}
	payload.set("planDigest", built.digest)
	built.plan = payload.wire()
	return built, nil
}

// v1-v3 execution text is part of the immutable plan digest.
const comparisonExecution = `{"order":"strict-block-order-and-planned-arm-order; no concurrent arms","lifecycle":["prepare","start-fresh-process","readiness-and-mode-probe","settle","http-workflow","drain-and-mode-probe","stop-owned-process","seal-evidence"],"reset":"new-process-per-arm;dedicated-empty-target;no-os-cache-dropping","profileSequence":"same-case-and-load-order-in-every-arm; profile.repeats=1","retry":"none; retain failed/missing arms; new attempt requires a new experiment id and frozen plan","preRegistration":"controller records immutable planDigest before first dispatch; file timestamp is insufficient","actualIdentity":"verify build/settings/environment and mode per arm; metadata alone is not runtime proof","cleanWindow":"co-running-conversion-or-import-invalidates-performance-window","budgets":"outer controller enforces wall time, storage and process/container ownership; estimates are not enforcement"}`
