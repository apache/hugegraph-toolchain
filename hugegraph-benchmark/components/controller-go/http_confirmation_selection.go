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
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"os"
	"regexp"
	"slices"
)

const temporaryCapacityPointBytes = 64 << 20

var confirmationID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)

func confirmationFault(code string, details json.RawMessage) error {
	f := checkpointFault("HTTP_CONFIRMATION_"+code, "Capacity confirmation source does not satisfy its contract", 3)
	f.Details = details
	return f
}

type explorationIdentity struct {
	ID, CaseID, Mode, ComparisonPlanDigest string
	RateIndex                              *int
	RatePerSecond                          float64
	ExpectedArms                           int
}

type confirmationArm struct {
	RunID                             *string
	MeasurementValid                  bool
	Status                            string
	Evidence                          struct{ Raw, Environment, DriverLifecycle, Resources bool }
	DriverPressureObserved            *bool
	CorrectCompletedInWindowPerSecond *float64
	Slo                               struct{ Status string }
	Issues                            []json.RawMessage
}
type explorationObservation struct {
	explorationIdentity
	MeasurementValid bool
	Issues           []json.RawMessage
	Arms             []confirmationArm
	Throughput       struct{ Median *float64 }
}
type confirmationAdmission struct {
	SchemaVersion int
	BudgetMode    string
	Budgets       struct {
		Point      struct{ SettleMs, StopMs, SealAndAnalyzeMs, MaxTotalMilliseconds, MaxTotalEvidenceBytes int64 }
		Controller struct{ PerPointMilliseconds, TotalMilliseconds int64 }
		Study      struct{ MaxTotalMilliseconds, MaxPlanBytes, MaxEvidenceBytes int64 }
	}
}
type confirmationSelectionInput struct {
	Request *confirmationAdmission
	ID      string
	Plan    struct {
		Kind, Phase, PlanDigest string
		SchemaVersion           int
		Modes                   []string
		Suite                   struct{ CaseIDs []string }
		Policy                  struct {
			SchemaVersion int
			Exploration   struct {
				Mode string
				Runs int
			}
			Confirmation struct{ WarmupMs, DurationMs int64 }
			PointBudgets struct{ SettleMs int64 }
			HTTP         struct{ MaxRequestsPerPhase int64 }
			Analysis     struct{ MaxMilliseconds int64 }
			Rates        []float64
			Slo          json.RawMessage
		}
		Points []explorationIdentity
	}
	Report struct {
		Kind, Phase, Algorithm, PlanDigest string
		SchemaVersion                      int
		Points                             []explorationObservation
	}
}

type confirmationScore struct {
	point   explorationIdentity
	reasons []string
	median  float64
}

func (r explorationObservation) score(point explorationIdentity, withSLO bool) (confirmationScore, error) {
	s := confirmationScore{point: point, reasons: []string{}}
	note := func(issue string) {
		if !slices.Contains(s.reasons, issue) {
			s.reasons = append(s.reasons, issue)
		}
	}
	if !r.MeasurementValid {
		note("measurement-not-valid")
	}
	if len(r.Issues) > 0 {
		note("original-point-quality-issues")
	}
	if len(r.Arms) != point.ExpectedArms {
		note("arm-denominator-incomplete")
	}
	identities := make(map[string]bool, len(r.Arms))
	for _, arm := range r.Arms {
		if arm.RunID == nil || *arm.RunID == "" || identities[*arm.RunID] {
			note("independent-arm-identity-unavailable")
			break
		}
		identities[*arm.RunID] = true
	}
	values := make([]float64, 0, len(r.Arms))
	for _, arm := range r.Arms {
		e := arm.Evidence
		if !arm.MeasurementValid || arm.Status != "ok" || !e.Raw || !e.Environment || !e.DriverLifecycle || !e.Resources {
			note("arm-measurement-or-environment-not-valid")
		}
		if len(arm.Issues) > 0 {
			note("original-arm-quality-issues")
		}
		if arm.DriverPressureObserved == nil || *arm.DriverPressureObserved {
			note("driver-pressure-or-observation-unavailable")
		}
		if withSLO && arm.Slo.Status != "passed" {
			note("frozen-slo-not-proven-passed")
		}
		if v := arm.CorrectCompletedInWindowPerSecond; v != nil && *v >= 0 {
			values = append(values, *v)
		} else {
			note("correct-throughput-unavailable")
		}
	}
	if len(s.reasons) > 0 {
		return s, nil
	}
	slices.Sort(values)
	mid := len(values) / 2
	s.median = values[mid]
	if len(values)%2 == 0 {
		s.median = (values[mid-1] + values[mid]) / 2
	}
	if r.Throughput.Median == nil || *r.Throughput.Median != s.median {
		return s, confirmationFault("REPORT_ACCOUNTING", orderedObjectJSON(map[string]any{"id": point.ID}, "id"))
	}
	return s, nil
}

type confirmationOrigin struct {
	Mode     string `json:"mode"`
	PointID  string `json:"pointId"`
	Relation string `json:"relation"`
}
type confirmationCondition struct {
	ID           string               `json:"id"`
	Index        int                  `json:"index"`
	CaseID       string               `json:"caseId"`
	RateIndex    int                  `json:"rateIndex"`
	Rate         float64              `json:"ratePerSecond"`
	Comparison   string               `json:"comparison"`
	Modes        map[string]string    `json:"modes"`
	ExpectedArms int                  `json:"expectedArms"`
	Sources      []confirmationOrigin `json:"sourcePoints"`
}
type caseMode struct{ caseID, mode string }
type caseRate struct {
	caseID string
	index  int
}

func confirmationRow(key caseMode, rows []confirmationScore, count int, selected map[caseRate][]confirmationOrigin) (json.RawMessage, error) {
	grid := make(map[int]confirmationScore, len(rows))
	ranked := make([]confirmationScore, 0, len(rows))
	excluded := []json.RawMessage{}
	for _, row := range rows {
		grid[*row.point.RateIndex] = row
		if len(row.reasons) == 0 {
			ranked = append(ranked, row)
		} else {
			excluded = append(excluded, orderedObjectJSON(map[string]any{"pointId": row.point.ID, "reasons": row.reasons}, "pointId reasons"))
		}
	}
	if len(rows) != count || len(grid) != count {
		return nil, confirmationFault("SOURCE_DENOMINATOR", orderedObjectJSON(map[string]any{"caseId": key.caseID, "mode": key.mode}, "caseId mode"))
	}
	slices.SortStableFunc(ranked, func(a, b confirmationScore) int {
		if n := cmp.Compare(b.median, a.median); n != 0 {
			return n
		}
		return cmp.Compare(a.point.RatePerSecond, b.point.RatePerSecond)
	})
	ids := make([]string, len(ranked))
	for i, r := range ranked {
		ids[i] = r.point.ID
	}
	s := map[string]any{
		"caseId": key.caseID, "mode": key.mode, "status": "unknown",
		"candidatePointId": nil, "candidateCorrectRequestsPerSecond": nil,
		"rankedSafePointIds": ids, "excludedPoints": excluded,
		"qualifications": json.RawMessage(`{"driverHeadroom":"unknown","warmupStable":null,"observerCost":"unknown"}`),
		"confirmed":      false, "engineeringAccepted": false,
	}
	if len(ranked) > 0 {
		s["status"] = "provisional-candidate"
		s["candidatePointId"] = ranked[0].point.ID
		s["candidateCorrectRequestsPerSecond"] = ranked[0].median
	}
	neighbors := make([]json.RawMessage, 0, 3)
	for i, relation := range []string{"lower", "candidate", "upper"} {
		n := map[string]any{"relation": relation, "rateIndex": nil, "ratePerSecond": nil, "pointId": nil, "status": "unknown", "reasons": []string{"no-complete-safe-observed-candidate"}}
		if len(ranked) > 0 {
			index := *ranked[0].point.RateIndex + i - 1
			n["rateIndex"] = index
			if row, ok := grid[index]; ok {
				n["ratePerSecond"] = row.point.RatePerSecond
				n["pointId"] = row.point.ID
				n["reasons"] = row.reasons
				n["status"] = "unsafe-or-unavailable"
				if len(row.reasons) == 0 {
					n["status"] = "selected"
					k := caseRate{key.caseID, index}
					selected[k] = append(selected[k], confirmationOrigin{key.mode, row.point.ID, relation})
				}
			} else {
				n["status"] = "outside-grid"
				n["reasons"] = []string{"no-adjacent-registered-point"}
			}
		}
		neighbors = append(neighbors, orderedObjectJSON(n, "relation rateIndex ratePerSecond pointId status reasons"))
	}
	s["neighborhood"] = neighbors
	return orderedObjectJSON(s, "caseId mode status candidatePointId candidateCorrectRequestsPerSecond rankedSafePointIds neighborhood excludedPoints qualifications confirmed engineeringAccepted"), nil
}

// Check the original fixed workload before opening an output directory.
func (in confirmationSelectionInput) admit(conditions []confirmationCondition) error {
	policy, req := in.Plan.Policy, in.Request
	point, controller, study := req.Budgets.Point, req.Budgets.Controller, req.Budgets.Study
	if point.SettleMs != policy.PointBudgets.SettleMs {
		return confirmationFault("CONDITION_DRIFT", nil)
	}
	if point.SealAndAnalyzeMs < policy.Analysis.MaxMilliseconds || controller.PerPointMilliseconds < 330000+point.StopMs+point.SealAndAnalyzeMs+40000 {
		return confirmationFault("CONTROLLER_BUDGET", nil)
	}
	var maxRate float64
	for _, c := range conditions {
		maxRate = max(maxRate, c.Rate)
	}
	windows := policy.Confirmation
	requests := math.Ceil(float64(max(windows.WarmupMs, windows.DurationMs)) * maxRate / 1000)
	if requests > float64(policy.HTTP.MaxRequestsPerPhase) {
		return confirmationFault("REQUEST_BUDGET", orderedObjectJSON(map[string]any{"requiredRequests": requests}, "requiredRequests"))
	}
	count := int64(len(conditions))
	required := count*(point.MaxTotalMilliseconds+controller.PerPointMilliseconds) + controller.TotalMilliseconds
	if req.SchemaVersion == 2 && req.BudgetMode == "total" {
		required = count*8*(windows.WarmupMs+windows.DurationMs+point.SettleMs) + 160000
	}
	if required > study.MaxTotalMilliseconds {
		return confirmationFault("STUDY_TIME_BUDGET", nil)
	}
	if count*point.MaxTotalEvidenceBytes+study.MaxPlanBytes+temporaryCapacityPointBytes > study.MaxEvidenceBytes {
		return confirmationFault("STUDY_EVIDENCE_BUDGET", nil)
	}
	return nil
}

func (in confirmationSelectionInput) selectPoints() (json.RawMessage, error) {
	p, r := in.Plan, in.Report
	if !confirmationID.MatchString(in.ID) {
		return nil, confirmationFault("ID", nil)
	}
	arms, algorithm := 4, "capacity-curves-v1"
	if p.Policy.SchemaVersion == 2 {
		if p.SchemaVersion != 2 || p.Policy.Exploration.Mode != "single-run" || p.Policy.Exploration.Runs != 1 {
			return nil, confirmationFault("OBSERVATION_DESIGN", nil)
		}
		arms, algorithm = 1, "capacity-curves-v2-single-run"
	}
	if p.Kind != "http-capacity-plan" || p.Phase != "exploration" || r.SchemaVersion != 1 || r.Kind != "http-capacity-report" || r.Algorithm != algorithm || r.Phase != "exploration" || r.PlanDigest != p.PlanDigest {
		return nil, confirmationFault("SOURCE_IDENTITY", nil)
	}
	denominator := confirmationFault("SOURCE_DENOMINATOR", nil)
	ids, modes, rates := p.Suite.CaseIDs, p.Modes, p.Policy.Rates
	if len(ids) != 11 || len(modes) < 1 || len(modes) > 2 || len(rates) < 1 || len(rates) > 16 || len(p.Points) != 11*len(modes)*len(rates) || len(r.Points) != len(p.Points) {
		return nil, denominator
	}
	for i, id := range ids {
		if slices.Contains(ids[:i], id) {
			return nil, denominator
		}
	}
	for i, mode := range modes {
		if (mode != "forward" && mode != "embedded") || slices.Contains(modes[:i], mode) {
			return nil, denominator
		}
	}
	for i, v := range rates {
		if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) || i > 0 && rates[i-1] >= v {
			return nil, denominator
		}
	}
	byID := make(map[string]explorationObservation, len(r.Points))
	for _, point := range r.Points {
		if _, ok := byID[point.ID]; ok {
			return nil, denominator
		}
		byID[point.ID] = point
	}
	seen := map[string]bool{}
	for _, point := range p.Points {
		if seen[point.ID] {
			return nil, denominator
		}
		seen[point.ID] = true
	}
	groups := map[caseMode][]confirmationScore{}
	for _, point := range p.Points {
		row, ok := byID[point.ID]
		i := point.RateIndex
		if !ok || row.CaseID != point.CaseID || row.Mode != point.Mode || row.RatePerSecond != point.RatePerSecond || row.ExpectedArms != point.ExpectedArms || row.ComparisonPlanDigest != point.ComparisonPlanDigest || point.ExpectedArms != arms || i == nil || *i < 0 || *i >= len(rates) || rates[*i] != point.RatePerSecond {
			return nil, confirmationFault("POINT_IDENTITY", orderedObjectJSON(map[string]any{"id": point.ID}, "id"))
		}
		score, err := row.score(point, !bytes.Equal(p.Policy.Slo, []byte("null")))
		if err != nil {
			return nil, err
		}
		key := caseMode{point.CaseID, point.Mode}
		groups[key] = append(groups[key], score)
	}
	selected := map[caseRate][]confirmationOrigin{}
	rows := []json.RawMessage{}
	comparisons := []confirmationCondition{}
	for _, id := range ids {
		for _, mode := range modes {
			k := caseMode{id, mode}
			row, err := confirmationRow(k, groups[k], len(rates), selected)
			if err != nil {
				return nil, err
			}
			rows = append(rows, row)
		}
		for i, rate := range rates {
			origins := selected[caseRate{id, i}]
			if len(origins) == 0 {
				continue
			}
			m := map[string]string{"A": origins[0].Mode, "B": origins[0].Mode}
			comparison := "aa"
			if len(origins) == 2 {
				m = map[string]string{"A": "forward", "B": "embedded"}
				comparison = "forward-embedded"
				slices.SortFunc(origins, func(a, b confirmationOrigin) int { return cmp.Compare(a.Mode, b.Mode) })
			}
			digest, err := valueDigest(map[string]any{"confirmationId": in.ID, "explorationPlanDigest": p.PlanDigest, "caseId": id, "ratePerSecond": rate, "comparison": comparison, "modes": m})
			if err != nil {
				return nil, err
			}
			comparisons = append(comparisons, confirmationCondition{"confirm-" + digest[:32], len(comparisons), id, i, rate, comparison, m, 8, origins})
		}
	}
	if in.Request != nil {
		if err := in.admit(comparisons); err != nil {
			return nil, err
		}
	}
	return orderedObjectJSON(map[string]any{
		"algorithm": "capacity-confirmation-selection-v1", "sourcePlanDigest": p.PlanDigest, "tieBreak": "lower-offered-rate",
		"adjacency":   "immediate-predeclared-grid-neighbors; never-skip-an-unsafe-or-unexecuted-point",
		"aggregation": "median-of-all-independent-exploration-arm-correct-completion-rates",
		"selections":  rows, "comparisons": comparisons, "engineeringAccepted": false, "performanceAccepted": false,
	}, "algorithm sourcePlanDigest tieBreak adjacency aggregation selections comparisons engineeringAccepted performanceAccepted"), nil
}

func confirmationSelectionSDK() int {
	var req confirmationSelectionInput
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return output("http.capacity.confirmation.selection", nil, false)
	}
	result, err := req.selectPoints()
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.capacity.confirmation.selection", result, false)
}
