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
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type reportStageReading struct {
	Analysis json.RawMessage `json:"analysis,omitempty"`
	Issue    string          `json:"issue,omitempty"`
}
type reportStageReader func(index int, dir string) (reportStageReading, error)
type reportStageIssue struct {
	Stage  json.RawMessage `json:"stage,omitempty"`
	Reason string          `json:"reason"`
}
type reportStageEntry struct {
	Stage, Label string
	RawDirectory any
}
type reportRunRow struct {
	throughputObservation
	CaseID                            string
	CorrectCompletedInWindowPerSecond float64
	LoadID, Repeat                    json.RawMessage
	DecodedBodyBytes                  *reportDecodedBytes
}
type reportProfileBinding struct {
	Benchmark                                                                viewObject
	Cases, Loads                                                             []json.RawMessage
	Graph, Endpoint, Target, ResponseEncoding, WarmupMs, DurationMs, Repeats json.RawMessage
}

func (p *reportProfileBinding) UnmarshalJSON(raw []byte) error {
	type fields reportProfileBinding
	return decodeReportFields(raw, "cases loads graph benchmark endpoint target responseEncoding warmupMs durationMs repeats", (*fields)(p))
}

type reportCaseRows struct {
	id               string
	selected         *selection
	rows             []json.RawMessage
	observations     []throughputObservation
	coverage         []map[string]any
	explore, confirm string
}
type reportStageReplay struct {
	analyses   []json.RawMessage
	Accepted   []int               `json:"accepted"`
	Issues     []reportStageIssue  `json:"issues"`
	Stages     []json.RawMessage   `json:"stages"`
	Cases      []json.RawMessage   `json:"cases"`
	Incomplete []map[string]string `json:"incomplete"`
}

func reportTarget(target json.RawMessage) (json.RawMessage, error) {
	o, err := readGraphState(target)
	if err != nil {
		return nil, err
	}
	o.set("evidenceFiles", []string{})
	return o.wire(), nil
}

type reportStageVerifier struct {
	plan          reportProfileBinding
	cases         map[string]*reportCaseRows
	expectedCases map[string]json.RawMessage
	graph         bool
	labels        map[string]bool
	settings      scheduleRequest
}
type boundReportStage struct {
	caseRows *reportCaseRows
	rawRows  []json.RawMessage
	rows     []reportRunRow
	verdict  string
}
type reportCalibrationRecord struct {
	CaseID          string
	Rate            *float64
	MaxDecodedBytes *float64
}

func (r *reportCalibrationRecord) UnmarshalJSON(raw []byte) error {
	type fields reportCalibrationRecord
	return decodeReportFields(raw, "caseId rate maxDecodedBytes", (*fields)(r))
}

type reportDecodedBytes struct{ Max *float64 }

func (v *reportDecodedBytes) UnmarshalJSON(raw []byte) error {
	type fields reportDecodedBytes
	return decodeReportFields(raw, "max", (*fields)(v))
}

func (v reportStageVerifier) bind(stage reportStageEntry, raw json.RawMessage) (*boundReportStage, error) {
	var a struct {
		Profile reportProfileBinding
		Runs    []json.RawMessage
		Verdict string
	}
	if decodeReportFields(raw, "profile runs verdict", &a) != nil {
		return nil, errProtocolCompatibility
	}
	p := a.Profile
	target, err := reportTarget(p.Target)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	expected, err := reportTarget(v.plan.Target)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	same, err := reportInputEqual(target, expected)
	if err != nil {
		return nil, err
	}
	if !same || string(p.Endpoint) != string(v.plan.Endpoint) || string(p.ResponseEncoding) != string(v.plan.ResponseEncoding) {
		return nil, errors.New("Raw target identity differs from frozen plan")
	}
	var question struct{ ID string }
	if len(p.Cases) != 1 || decodeReportFields(p.Cases[0], "id", &question) != nil || v.cases[question.ID] == nil {
		return nil, errors.New("Unexpected raw case")
	}
	c := v.cases[question.ID]
	if !v.graph && reportInputString(p.Benchmark["traversalSource"]) != reportInputString(v.plan.Benchmark["traversalSource"]) {
		return nil, errors.New("Raw traversal source differs from frozen plan")
	}
	if v.graph {
		for _, pair := range [][2]json.RawMessage{{p.Graph, v.plan.Graph}, {p.Cases[0], v.expectedCases[c.id]}} {
			eq, err := reportInputEqual(pair[0], pair[1])
			if err != nil {
				return nil, err
			}
			if !eq {
				return nil, errors.New("Graph dataset/reference/parameter pool differs")
			}
		}
	}
	if v.labels[stage.Label] {
		return nil, errors.New("Duplicate stage")
	}
	v.labels[stage.Label] = true
	exploration := stage.Stage == "exploration"
	if !(exploration && stage.Label == "explore-"+c.id || stage.Stage == "confirmation" && stage.Label == "confirm-"+c.id) {
		return nil, errors.New("Stage identity mismatch")
	}
	loads := v.settings.Concurrency
	warm, duration, repeats := v.settings.ExploreWarmupMs, v.settings.ExploreDurationMs, 1
	if !exploration {
		loads = nil
		if c.selected != nil {
			loads = c.selected.Confirmation
		}
		warm, duration, repeats = v.settings.ConfirmWarmupMs, v.settings.ConfirmDurationMs, v.settings.ConfirmRepeats
	}
	good := loads != nil && len(p.Loads) == len(loads) && string(p.WarmupMs) == strconv.Itoa(warm) && string(p.DurationMs) == strconv.Itoa(duration) && string(p.Repeats) == strconv.Itoa(repeats)
	if good {
		for i, n := range loads {
			want, _ := jsJSON(closedStageLoad{"c" + strconv.Itoa(n), "closed", n})
			if eq, _ := reportInputEqual(p.Loads[i], want); !eq {
				good = false
				break
			}
		}
	}
	if !good {
		return nil, errors.New("Raw scheduling differs from declared protocol")
	}
	rows := make([]reportRunRow, len(a.Runs))
	observations := make([]throughputObservation, len(a.Runs))
	for i, r := range a.Runs {
		if decodeReportFields(r, "stage concurrency correct failed dropped issues caseId correctCompletedInWindowPerSecond loadId repeat decodedBodyBytes durationMs diagnostics", &rows[i]) != nil {
			return nil, errProtocolCompatibility
		}
		rows[i].Stage = stage.Stage
		rows[i].Goodput = rows[i].CorrectCompletedInWindowPerSecond
		observations[i] = rows[i].throughputObservation
	}
	if exploration {
		sel := assessPoints(pointAnalysisInput{Rows: observations, Settings: v.settings}).Selection
		c.selected = &sel
	}
	return &boundReportStage{c, a.Runs, rows, a.Verdict}, nil
}

// Annotate verified windows only after selection. A conditional load never
// enters confirmedRates, even if every answer was correct.
func describeRetests(rows []throughputObservation, a pointAnalysisResult, settings scheduleRequest, partial bool) {
	if settings.Legacy {
		return
	}
	type group struct {
		count              int
		invalid, throttled bool
	}
	groups := make(map[int]group)
	for i, r := range rows {
		if r.Stage != "confirmation" {
			continue
		}
		h := &a.Health[i]
		g := groups[r.Concurrency]
		g.count++
		g.invalid = g.invalid || r.Correct <= 0 || r.Failed != 0 || r.Dropped != 0
		var warm, measure phaseSignals
		for _, phase := range r.Diagnostics.Phases {
			switch phase.Name {
			case "warmup":
				warm = phase
			case "measurement":
				measure = phase
			}
		}
		h.WarmupThrottledUsec = warm.ResourceSignals.ThrottledUsec
		h.MeasurementThrottledUsec = measure.ResourceSignals.ThrottledUsec
		for _, issue := range h.Blockers {
			mild := issue == "warmup:driver-pressure-observed" && warm.lightThrottle(float64(settings.ConfirmWarmupMs)) ||
				issue == "measurement:driver-pressure-observed" && measure.lightThrottle(r.DurationMs)
			g.throttled = g.throttled || mild
			g.invalid = g.invalid || !mild
		}
		groups[r.Concurrency] = g
	}
	for i, r := range rows {
		if r.Stage != "confirmation" {
			continue
		}
		g := groups[r.Concurrency]
		status := "unusable"
		if !partial && g.count == settings.ConfirmRepeats && !g.invalid && slices.Contains(a.Selection.Confirmation, r.Concurrency) {
			if g.throttled {
				status = "conditional"
			} else if slices.ContainsFunc(a.Confirmed, func(rate confirmedRate) bool { return rate.Concurrency == r.Concurrency }) {
				status = "confirmed"
			}
		}
		a.Health[i].RetestStatus = status
	}
}

func replayReportStages(ctx context.Context, dir string, in throughputReportInput, read reportStageReader) (*reportStageReplay, error) {
	var state struct {
		Track, Version  string
		Cases           []string
		Stages          []json.RawMessage
		Settings        json.RawMessage
		CalibrationOnly bool
		Calibration     json.RawMessage
	}
	var plan struct{ Profile reportProfileBinding }
	if decodeReportFields(in.State, "track version cases stages settings calibrationOnly calibration", &state) != nil || state.Cases == nil || state.Stages == nil || decodeReportFields(in.Plan, "profile", &plan) != nil {
		return nil, errProtocolCompatibility
	}
	var settings scheduleRequest
	if decodeReportFields(state.Settings, "concurrency exploreWarmupMs exploreDurationMs confirmWarmupMs confirmDurationMs confirmRepeats confirmNeighbors plateauGain", &settings) != nil {
		return nil, errProtocolCompatibility
	}
	var calibration struct {
		Status  string
		Records []reportCalibrationRecord
	}
	if len(state.Calibration) > 0 && string(state.Calibration) != "null" && decodeReportFields(state.Calibration, "status records", &calibration) != nil {
		return nil, errProtocolCompatibility
	}
	settings.Legacy = state.Version == "0.2.0"
	graph := state.Track == "graph"
	result := &reportStageReplay{Accepted: []int{}, Issues: []reportStageIssue{}, Stages: []json.RawMessage{}, Cases: []json.RawMessage{}, Incomplete: []map[string]string{}}
	cases := map[string]*reportCaseRows{}
	for _, id := range state.Cases {
		cases[id] = &reportCaseRows{id: id, rows: []json.RawMessage{}, coverage: []map[string]any{}}
	}
	expected := map[string]json.RawMessage{}
	for _, q := range plan.Profile.Cases {
		var item struct{ ID string }
		if decodeReportFields(q, "id", &item) == nil && expected[item.ID] == nil {
			expected[item.ID] = q
		}
	}
	verifier := reportStageVerifier{plan.Profile, cases, expected, graph, map[string]bool{}, settings}
	for i, raw := range state.Stages {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var stage reportStageEntry
		s, err := readGraphState(raw)
		if err != nil || decodeReportFields(raw, "stage label rawDirectory", &stage) != nil {
			return nil, errProtocolCompatibility
		}
		s.remove("rows")
		result.Stages = append(result.Stages, s.wire())
		if stage.Stage == "calibration" {
			continue
		}
		issue := func(why string) { result.Issues = append(result.Issues, reportStageIssue{s.get("label"), why}) }
		if !jsTruthy(stage.RawDirectory) {
			issue("not-dispatched")
			continue
		}
		id, ok := strings.CutPrefix(stage.Label, "explore-")
		if !ok {
			id, ok = strings.CutPrefix(stage.Label, "confirm-")
		}
		if !ok || cases[id] == nil || filepath.Base(stage.Label) != stage.Label {
			issue("Error: Unexpected stage path")
			continue
		}
		path := filepath.Join(dir, stage.Label, "evidence")
		// analyzeStage first resolves this exact path. Missing raw evidence
		// remains an issue even when a saved state contains cached stage rows.
		if _, err := filepath.EvalSymlinks(path); err != nil {
			fault := artifactIO("realpath", path, err)
			if fault.Code == "ENOENT" || fault.Code == "ENOTDIR" {
				issue(loaderFileDiagnostic(fault))
				continue
			}
		}
		reading, err := read(i, path)
		if err != nil {
			return nil, err
		}
		if reading.Issue != "" {
			issue(reading.Issue)
			continue
		}
		bound, err := verifier.bind(stage, reading.Analysis)
		if errors.Is(err, errProtocolCompatibility) {
			return nil, err
		}
		if err != nil {
			issue("Error: " + err.Error())
			continue
		}
		result.Accepted = append(result.Accepted, i)
		result.analyses = append(result.analyses, reading.Analysis)
		if stage.Stage == "exploration" {
			bound.caseRows.explore = bound.verdict
		} else {
			bound.caseRows.confirm = bound.verdict
		}
		for j, r := range bound.rows {
			dest := cases[r.CaseID]
			if dest == nil {
				continue
			}
			data, err := readGraphState(bound.rawRows[j])
			if err != nil {
				return nil, errProtocolCompatibility
			}
			combined := newGraphState()
			combined.set("stage", stage.Stage)
			combined.assign(data)
			dest.rows = append(dest.rows, combined.wire())
			r.Stage = reportInputString(combined.get("stage"))
			dest.observations = append(dest.observations, r.throughputObservation)
			if calibration.Status == "passed" && calibration.Records == nil {
				return nil, errProtocolCompatibility
			}
			within := calibration.Status == "passed" && slices.ContainsFunc(calibration.Records, func(rec reportCalibrationRecord) bool {
				return rec.CaseID == dest.id && rec.Rate != nil && *rec.Rate >= r.Goodput && (!graph || rec.MaxDecodedBytes != nil && r.DecodedBodyBytes != nil && r.DecodedBodyBytes.Max != nil && *rec.MaxDecodedBytes >= *r.DecodedBodyBytes.Max)
			})
			status := "outside-or-limited-representative-check"
			if within {
				status = "within-representative-rate-shape"
			}
			cov := map[string]any{"stage": r.Stage, "status": status}
			if r.LoadID != nil {
				cov["loadId"] = r.LoadID
			}
			if r.Repeat != nil {
				cov["repeat"] = r.Repeat
			}
			dest.coverage = append(dest.coverage, cov)
		}
	}
	for _, id := range state.Cases {
		c := cases[id]
		a := assessPoints(pointAnalysisInput{Rows: c.observations, Settings: settings})
		partial := c.explore == "partial" || c.confirm == "partial"
		if partial {
			// Retain every observed row, but a failed postcheck cannot confirm a load.
			a.Confirmed = []confirmedRate{}
			a.Highest, a.PeakConcurrency, a.RecommendedConcurrency, a.RecommendedGoodput = nil, nil, nil, nil
		}
		if !state.CalibrationOnly && (c.explore == "" || c.confirm == "" || partial || len(a.Confirmed) == 0) {
			stage := "confirmation"
			if c.explore == "" || c.explore == "partial" {
				stage = "exploration"
			}
			result.Incomplete = append(result.Incomplete, map[string]string{"caseId": id, "stage": stage})
		}
		describeRetests(c.observations, a, settings, partial)
		coverage := make([]json.RawMessage, len(c.coverage))
		for i, row := range c.coverage {
			row["pointHealth"] = a.Health[i]
			coverage[i] = orderedObjectJSON(row, "stage loadId repeat status pointHealth")
		}
		result.Cases = append(result.Cases, orderedObjectJSON(map[string]any{
			"caseId": id, "selection": c.selected, "calibrationCoverage": coverage, "rows": c.rows,
			"confirmed": a.Confirmed, "highestObservedConfirmedGoodput": a.Highest,
			"peakConcurrency":        a.PeakConcurrency,
			"recommendedConcurrency": a.RecommendedConcurrency, "recommendedGoodput": a.RecommendedGoodput,
			"qualification": "descriptive-only", "environment": "measurement-window-GC/swap-evidence-not-attached"}, "caseId selection calibrationCoverage rows confirmed highestObservedConfirmedGoodput peakConcurrency recommendedConcurrency recommendedGoodput qualification environment"))
	}
	return result, nil
}

func throughputReportSDK(dist string) int {
	ctx, stop, read := workflowFrames(json.NewDecoder(os.Stdin))
	defer stop()
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	var req archiveReportRequest
	if err := read(&req); err != nil {
		return 1
	}
	data, err := replayThroughputReport(ctx, dist, req, func(step reportSourceStep, dest any) error {
		_, err := exchangeWorkflowFact(out.Encode, read, step, dest)
		return err
	})
	if diagnostic, ok := diagnosticSDKError(err); ok {
		raw := orderedObjectJSON(map[string]any{"diagnosticError": diagnostic}, "diagnosticError")
		return writeSDKResult(out, raw, nil)
	}
	var publication *archivePublicationError
	if errors.As(err, &publication) {
		raw, _ := jsJSON(map[string]any{"error": publication.Fault})
		return writeSDKResult(out, raw, nil)
	}
	if errors.Is(err, errProtocolCompatibility) {
		return writeSDKResult(out, json.RawMessage(`{"compatible":false}`), nil)
	}
	raw, _ := jsJSON(data)
	return writeSDKResult(out, raw, err)
}
