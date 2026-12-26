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
	"path/filepath"
	"strconv"
)

type capacityPolicy struct {
	Version        int `json:"schemaVersion"`
	ID, BudgetMode string
	Rates          []float64
	HTTP           struct{ MaxInFlight, MaxStartDelayMs, MaxRequestsPerPhase int }
	Exploration    struct{ WarmupMs, DurationMs int }
	PointBudgets   struct {
		StopMs, SealAndAnalyzeMs                    int
		MaxTotalMilliseconds, MaxTotalEvidenceBytes int64
	}
	ControllerBudgets struct{ PerPointMilliseconds, TotalMilliseconds int }
	StudyBudgets      struct{ MaxPlanBytes, MaxTotalMilliseconds, MaxEvidenceBytes int64 }
	Analysis          struct{ MaxMilliseconds int }
	Continuation      *struct {
		MaxVerificationMilliseconds int
		MaxVerificationBytes        int64
	}
	wire *graphState
}

func capacityFault(code, msg string, details json.RawMessage) error {
	f := checkpointFault("HTTP_CAPACITY_"+code, msg, 3)
	f.Details = details
	return f
}
func readCapacityPolicy(contracts map[string]json.RawMessage, raw []byte) (*capacityPolicy, error) {
	doc, err := presetObject(raw)
	if err != nil {
		return nil, err
	}
	wire, err := normalizeConfig(contracts, "http-capacity-policy", doc.raw)
	if err != nil {
		return nil, err
	}
	var p capacityPolicy
	if json.Unmarshal(wire, &p) != nil || len(p.Rates) == 0 {
		return nil, errProtocolCompatibility
	}
	p.wire, err = readGraphState(wire)
	if err != nil {
		return nil, err
	}
	for i := 1; i < len(p.Rates); i++ {
		if p.Rates[i] <= p.Rates[i-1] {
			return nil, capacityFault("RATES_INVALID", "Rates must be strictly increasing; no points are silently removed", nil)
		}
	}
	requests := int(math.Ceil(float64(max(p.Exploration.WarmupMs, p.Exploration.DurationMs)) * p.Rates[len(p.Rates)-1] / 1000))
	if requests > p.HTTP.MaxRequestsPerPhase {
		details := orderedObjectJSON(map[string]any{"requiredRequestsPerPhase": requests, "declared": p.HTTP.MaxRequestsPerPhase, "suggestion": "Freeze a new policy with an explicit larger cap or a different declared study; no parameter was changed"}, "requiredRequestsPerPhase declared suggestion")
		return nil, capacityFault("REQUEST_BUDGET", "Request cap does not cover the exploration arrival schedule", details)
	}
	if p.PointBudgets.SealAndAnalyzeMs < p.Analysis.MaxMilliseconds {
		return nil, capacityFault("POINT_BUDGET", "Sealing budget must cover the existing statistical analyzer", nil)
	}
	required := 330000 + p.PointBudgets.StopMs + p.PointBudgets.SealAndAnalyzeMs + 10000 + 30000
	if p.Continuation != nil {
		required += p.Continuation.MaxVerificationMilliseconds + 10000 + 30000 + 20000
	}
	if p.ControllerBudgets.PerPointMilliseconds < required {
		details := orderedObjectJSON(map[string]any{"requiredMilliseconds": required, "declaredMilliseconds": p.ControllerBudgets.PerPointMilliseconds}, "requiredMilliseconds declaredMilliseconds")
		return nil, capacityFault("CONTROLLER_BUDGET", "Per-point controller allowance must cover prepare and task/owner cleanup", details)
	}
	if p.Continuation != nil && p.ControllerBudgets.TotalMilliseconds < 160000 {
		return nil, capacityFault("CONTINUATION_BUDGET", "Global allowance must cover plan/daemon checks and the unchanged 100-second closing reserve", nil)
	}
	return &p, nil
}

type capacityPoint struct {
	ID                  string  `json:"id"`
	Index               int     `json:"index"`
	CaseID              string  `json:"caseId"`
	Mode                string  `json:"mode"`
	RateIndex           int     `json:"rateIndex"`
	Rate                float64 `json:"ratePerSecond"`
	ComparisonDirectory string  `json:"comparisonDirectory"`
	ProfileFile         string  `json:"profileFile"`
	ExpectedArms        int     `json:"expectedArms"`
}

func (p *capacityPolicy) points(caseIDs, modes []string, projectSHA, policySHA string) ([]capacityPoint, error) {
	arms := 4
	if p.Version == 2 {
		arms = 1
	}
	points := make([]capacityPoint, 0, len(caseIDs)*len(modes)*len(p.Rates))
	for _, id := range caseIDs {
		for _, mode := range modes {
			for i, rate := range p.Rates {
				sum, err := valueDigest(map[string]any{"projectSha256": projectSHA, "policySha256": policySHA, "caseId": id, "mode": mode, "ratePerSecond": rate})
				if err != nil {
					return nil, err
				}
				key := "point-" + sum[:32]
				dir := "points/" + key
				points = append(points, capacityPoint{key, len(points), id, mode, i, rate, dir + "/comparison", dir + "/profile.json", arms})
			}
		}
	}
	return points, nil
}

func (p *capacityPolicy) settings(point capacityPoint, project *presetProject, bindingPath string) json.RawMessage {
	build := project.Sources["build"].data.values["sourceCommit"]
	if build == nil {
		build = project.Sources["build"].SHA256
	}
	value := project.project.values
	target := orderedObjectJSON(map[string]any{"label": value["label"], "build": build, "mode": point.Mode, "environment": value["description"], "evidenceFiles": []string{bindingPath}}, "label build mode environment evidenceFiles")
	load := orderedObjectJSON(map[string]any{"id": "open-" + strconv.Itoa(point.RateIndex), "model": "open", "ratePerSecond": point.Rate, "maxInFlight": p.HTTP.MaxInFlight, "maxStartDelayMs": p.HTTP.MaxStartDelayMs}, "id model ratePerSecond maxInFlight maxStartDelayMs")
	s := newGraphState()
	s.set("schemaVersion", 1)
	s.set("kind", "http-suite-settings")
	s.set("name", point.ID)
	s.set("caseIds", []string{point.CaseID})
	http, _ := readGraphState(p.wire.get("http"))
	http.remove("maxInFlight")
	http.remove("maxStartDelayMs")
	presetAddProperties(s, http)
	s.set("purpose", "calibration")
	s.set("repeats", 1)
	s.set("warmupMs", p.Exploration.WarmupMs)
	s.set("durationMs", p.Exploration.DurationMs)
	s.set("loads", []json.RawMessage{load})
	s.set("endpoint", "http://127.0.0.1:18080/gremlin")
	s.set("authorizationEnv", nil)
	s.set("target", target)
	return s.wire()
}
func (p *capacityPolicy) request(point capacityPoint, evidence json.RawMessage) json.RawMessage {
	a, _ := readGraphState(p.wire.get("analysis"))
	budgets, _ := readGraphState(p.wire.get("pointBudgets"))
	r := newGraphState()
	version := 1
	if p.Version == 2 {
		version = 3
	}
	r.set("schemaVersion", version)
	r.set("kind", "http-comparison-request")
	r.set("id", point.ID)
	r.set("purpose", "calibration")
	if p.Version == 2 {
		r.set("comparison", "single-observation")
		r.set("modes", map[string]string{"O": point.Mode})
		r.set("blockIds", []string{"observe-01"})
		lat, _ := readGraphState(a.get("latency"))
		good, _ := readGraphState(a.get("goodput"))
		summary := newGraphState()
		summary.set("maxMilliseconds", a.get("maxMilliseconds"))
		summary.set("latency", orderedObjectJSON(map[string]any{"quantile": lat.get("quantile"), "minimumObservations": lat.get("minimumObservations")}, "quantile minimumObservations"))
		summary.set("goodput", map[string]json.RawMessage{"minimumObservations": good.get("minimumObservations")})
		a = summary
		budgets.set("budgetMode", p.BudgetMode)
	} else {
		r.set("comparison", "aa")
		r.set("modes", map[string]string{"A": point.Mode, "B": point.Mode})
		r.set("blockIds", []string{"explore-01", "explore-02"})
		r.set("orderSeed", point.ID+":order")
		a.set("resampleSeed", point.ID+":resample")
	}
	r.set("sharedEvidence", evidence)
	r.set("analysis", a.wire())
	r.set("budgets", budgets.wire())
	return r.wire()
}

func capacitySharedEvidence(root string) (json.RawMessage, error) {
	evidence := newGraphState()
	for _, role := range []string{"build", "settings", "environment"} {
		path := filepath.Join(root, "project", role+".json")
		_, sum, err := presetInput(path)
		if err != nil {
			return nil, capacityReadError(err)
		}
		evidence.set(role, orderedObjectJSON(map[string]any{"path": path, "sha256": sum}, "path sha256"))
	}
	return evidence.wire(), nil
}
