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
	"io"
	"math"
	"regexp"
	"slices"
	"time"
	"unicode/utf16"
)

const pairedAlgorithm = "paired-median-percentile-bootstrap-v1"

var pairedIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

type pairedPolicy struct {
	ids                                    []string
	contexts                               evidenceObject
	metrics                                []evidenceObject
	rawMetrics                             []json.RawMessage
	orderSeed, resampleSeed                string
	baseline, candidate                    string
	alpha                                  float64
	minimum, replicates, minTail, work, ms int
}

func validPairedText(v any, limit int) bool {
	s := asText(v)
	return s != "" && len(utf16.Encode([]rune(s))) <= limit
}

func readPairedPolicy(raw json.RawMessage) (*pairedPolicy, error) {
	var v evidenceObject
	if json.Unmarshal(raw, &v) != nil || v["schemaVersion"] != 1.0 || v["kind"] != "paired-analysis-policy" {
		return nil, errors.New("Unsupported policy")
	}
	if !matchesString(pairedIdentifier, v["id"]) || v["algorithm"] != pairedAlgorithm {
		return nil, errors.New("Unsupported algorithm or policy ID")
	}
	var p pairedPolicy
	ids := asList(v["blockIds"])
	seen := map[string]bool{}
	if len(ids) < 2 || len(ids) > 1000 {
		return nil, errors.New("Invalid planned blocks")
	}
	for _, value := range ids {
		id := asText(value)
		if !pairedIdentifier.MatchString(id) || seen[id] {
			return nil, errors.New("Invalid planned blocks")
		}
		p.ids = append(p.ids, id)
		seen[id] = true
	}
	metrics := asList(v["metrics"])
	if len(metrics) < 1 || len(metrics) > 128 {
		return nil, errors.New("Invalid primary family")
	}
	seen = map[string]bool{}
	for _, obj := range metrics {
		m := asObject(obj)
		id := asText(m["id"])
		if seen[id] {
			return nil, errors.New("Duplicate primary metric")
		}
		seen[id] = true
		p.metrics = append(p.metrics, m)
	}
	for _, m := range p.metrics {
		if !matchesString(pairedIdentifier, m["id"]) || !validPairedText(m["unit"], 64) {
			return nil, errors.New("Invalid metric identity/unit")
		}
		if m["better"] != "lower" && m["better"] != "higher" {
			return nil, errors.New("Metric direction must be lower or higher")
		}
		if !(evidenceNumber(m, "relativeBudget") >= 0 && evidenceNumber(m, "absoluteBudget") >= 0) {
			return nil, errors.New("Invalid practical effect budgets")
		}
		if !withinInt(m["minimumObservations"], 1, maxJSSafeInteger) {
			return nil, errors.New("Invalid per-run observation minimum")
		}
	}
	var props viewObject
	if json.Unmarshal(raw, &props) != nil || json.Unmarshal(props["metrics"], &p.rawMetrics) != nil {
		return nil, errors.New("Invalid primary family")
	}
	p.alpha = evidenceNumber(v, "familyAlpha")
	if !(p.alpha >= .001 && p.alpha <= .2) {
		return nil, errors.New("Invalid family alpha")
	}
	for _, field := range []struct {
		name      string
		low, high float64
		dst       *int
		message   string
	}{
		{"minimumPairs", 2, 1000, &p.minimum, "Invalid minimum independent pairs"},
		{"bootstrapReplicates", 1000, 1000000, &p.replicates, "Invalid bootstrap replicate count"},
		{"minimumTailDraws", 20, 1000, &p.minTail, "Tail resolution requires at least 20 expected draws"},
		{"maxWork", 1, 1000000000, &p.work, "Invalid analysis resource budget"},
		{"maxMilliseconds", 1, 300000, &p.ms, "Invalid analysis resource budget"},
	} {
		if !withinInt(v[field.name], field.low, field.high) {
			return nil, errors.New(field.message)
		}
		*field.dst = int(evidenceNumber(v, field.name))
	}
	if !validPairedText(v["orderSeed"], 128) || !validPairedText(v["resampleSeed"], 128) {
		return nil, errors.New("Invalid sampler seed")
	}
	p.orderSeed, p.resampleSeed = asText(v["orderSeed"]), asText(v["resampleSeed"])
	p.baseline, p.candidate = asText(v["baselineDigest"]), asText(v["candidateDigest"])
	if !digestPattern.MatchString(p.baseline) || !digestPattern.MatchString(p.candidate) {
		return nil, errors.New("Missing variant identities")
	}
	p.contexts = evidenceChild(v, "contexts")
	if len(p.contexts) != len(ids) {
		return nil, errors.New("Missing frozen block conditions")
	}
	for _, id := range p.ids {
		if !matchesString(digestPattern, p.contexts[id]) {
			return nil, errors.New("Missing frozen block conditions")
		}
	}
	return &p, nil
}

type pairedExperiment struct {
	policy       *pairedPolicy
	assignments  map[string]string
	blocks       map[string]evidenceObject
	issues       []string
	statements   int
	tail         float64
	precision    bool
	preserveSign bool
}

func (p *pairedPolicy) experiment(observed any) (*pairedExperiment, error) {
	blocks := asList(observed)
	if blocks == nil || len(blocks) > 1000 {
		return nil, errors.New("Invalid observed block inventory")
	}
	x := &pairedExperiment{policy: p, assignments: pairedOrders(p.ids, p.orderSeed), blocks: map[string]evidenceObject{}, issues: []string{}, statements: 2 * len(p.metrics)}
	unique, metrics := map[string]bool{}, map[string]bool{}
	for _, m := range p.metrics {
		metrics[asText(m["id"])] = true
	}
	for _, value := range blocks {
		b := asObject(value)
		id := asText(b["id"])
		if x.assignments[id] == "" || x.blocks[id] != nil {
			return nil, errors.New("Unexpected or duplicate block")
		}
		if b["observedOrder"] != "AB" && b["observedOrder"] != "BA" {
			return nil, errors.New("Invalid observed order")
		}
		x.blocks[id] = b
		if x.assignments[id] != b["observedOrder"] {
			x.issues = append(x.issues, "order-mismatch:"+id)
		}
		for _, arm := range []string{"baseline", "candidate"} {
			r := evidenceChild(b, arm)
			if !matchesString(pairedIdentifier, r["runId"]) || !matchesString(digestPattern, r["evidenceSha256"]) {
				return nil, errors.New("Missing sealed run reference")
			}
			key := asText(r["evidenceSha256"]) + ":" + asText(r["runId"])
			if unique[key] {
				return nil, errors.New("Physical run reference reused across arms or blocks")
			}
			unique[key] = true
			switch status := asText(r["status"]); status {
			case "ok":
			case "invalid", "correctness-failed", "product-failed":
				x.issues = append(x.issues, status+":"+id+":"+arm)
			default:
				return nil, errors.New("Invalid run quality status")
			}
			expected := p.baseline
			if arm == "candidate" {
				expected = p.candidate
			}
			if r["variantDigest"] != expected || r["conditionsDigest"] != p.contexts[id] {
				x.issues = append(x.issues, "incomparable:"+id+":"+arm)
			}
			values := evidenceChild(r, "values")
			if values == nil {
				return nil, errors.New("Unexpected observed metric")
			}
			for k := range values {
				if !metrics[k] {
					return nil, errors.New("Unexpected observed metric")
				}
			}
		}
	}
	for _, id := range p.ids {
		if x.blocks[id] == nil {
			x.issues = append(x.issues, "missing-block:"+id)
		}
	}
	if int64(len(p.ids))*int64(p.replicates)*int64(len(p.metrics)) > int64(p.work) {
		return nil, errors.New("Bootstrap work exceeds the frozen resource budget")
	}
	x.tail = p.alpha / (2 * float64(x.statements))
	x.precision = float64(p.replicates)*x.tail >= float64(p.minTail)
	return x, nil
}

type pairedBlock struct {
	ID    string  `json:"blockId"`
	Order string  `json:"observedOrder"`
	A     float64 `json:"baseline"`
	B     float64 `json:"candidate"`
	AN    float64 `json:"baselineObservations"`
	BN    float64 `json:"candidateObservations"`
}
type pairedPoint struct {
	R   float64  `json:"relativeMedian"`
	D   float64  `json:"absoluteMedian"`
	A   float64  `json:"baselineMedian"`
	B   float64  `json:"candidateMedian"`
	Lag *float64 `json:"relativeLagOneCorrelation"`
}
type pairedReference struct {
	Relative pairReference `json:"relative"`
	Absolute pairReference `json:"absolute"`
}
type pairedCell struct {
	Metric     json.RawMessage  `json:"metric"`
	Planned    int              `json:"plannedPairs"`
	Observed   int              `json:"observedPairs"`
	Pairs      []pairedBlock    `json:"pairs"`
	Issues     []string         `json:"issues"`
	Warnings   []string         `json:"warnings"`
	Point      *pairedPoint     `json:"point"`
	Confidence float64          `json:"nominalIntervalConfidence"`
	Bootstrap  *pairIntervals   `json:"bootstrapIntervals"`
	Reference  *pairedReference `json:"orderStatisticReference"`
	Relation   string           `json:"budgetRelation"`
	Accepted   bool             `json:"inferenceAccepted"`
}

func pairedDeadline(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("Analysis deadline exhausted")
	}
	return ctx.Err()
}
func constantEffects(v []float64) bool {
	for _, s := range v {
		if s != v[0] {
			return false
		}
	}
	return true
}
func pairValue(b evidenceObject, arm, id string) (float64, float64, bool) {
	item := evidenceChild(evidenceChild(evidenceChild(b, arm), "values"), id)
	v, n := evidenceNumber(item, "value"), evidenceNumber(item, "observations")
	return v, n, v >= 0 && withinInt(n, 0, maxJSSafeInteger)
}
func (x *pairedExperiment) cell(ctx context.Context, index int) (pairedCell, error) {
	p := x.policy
	m := p.metrics[index]
	cell := pairedCell{Metric: p.rawMetrics[index], Planned: len(p.ids), Pairs: []pairedBlock{}, Issues: slices.Clone(x.issues), Warnings: []string{}, Confidence: 1 - p.alpha/float64(x.statements), Relation: "not-assessed"}
	sign := 1.0
	if m["better"] == "higher" {
		sign = -1
	}
	key := asText(m["id"])
	var relative, absolute, baseline, candidate []float64
	for _, id := range p.ids {
		b := x.blocks[id]
		if b == nil {
			continue
		}
		a, an, ok := pairValue(b, "baseline", key)
		value, bn, good := pairValue(b, "candidate", key)
		if !ok || !good {
			cell.Issues = append(cell.Issues, "missing-or-invalid-value:"+id)
			continue
		}
		cell.Pairs = append(cell.Pairs, pairedBlock{id, asText(b["observedOrder"]), a, value, an, bn})
		if min(an, bn) < evidenceNumber(m, "minimumObservations") {
			cell.Issues = append(cell.Issues, "insufficient-observations:"+id)
		}
		if a == 0 {
			cell.Issues = append(cell.Issues, "zero-baseline:"+id)
			continue
		}
		r, d := sign*(value/a-1), sign*(value-a)
		if math.IsInf(r, 0) || math.IsInf(d, 0) {
			cell.Issues = append(cell.Issues, "numerical-overflow:"+id)
			continue
		}
		if !x.preserveSign && r == 0 {
			r = 0
		}
		if !x.preserveSign && d == 0 {
			d = 0
		}
		relative, absolute = append(relative, r), append(absolute, d)
		baseline, candidate = append(baseline, a), append(candidate, value)
	}
	cell.Observed = len(cell.Pairs)
	clean := len(cell.Issues) == 0 && len(relative) == cell.Planned
	if cell.Planned < p.minimum {
		cell.Warnings = append(cell.Warnings, "insufficient-independent-pairs")
	}
	if !x.precision {
		cell.Warnings = append(cell.Warnings, "insufficient-bootstrap-tail-resolution")
	}
	if !clean {
		return cell, nil
	}
	degenerate := constantEffects(relative) || constantEffects(absolute)
	if degenerate {
		cell.Warnings = append(cell.Warnings, "degenerate-paired-effects; empirical-bootstrap-does-not-establish-uncertainty")
	}
	if cell.Planned >= p.minimum && x.precision {
		intervals, err := bootstrapPairEffects(ctx, relative, absolute, p, x.tail)
		if err != nil {
			return cell, err
		}
		cell.Bootstrap = intervals
		if !degenerate {
			cell.Relation = intervals.relation(evidenceNumber(m, "relativeBudget"), evidenceNumber(m, "absoluteBudget"))
		}
	}
	cell.Point = &pairedPoint{pairMedian(relative), pairMedian(absolute), pairMedian(baseline), pairMedian(candidate), lagOneCorrelation(relative)}
	cell.Reference = &pairedReference{pairedMedianReference(relative, x.tail), pairedMedianReference(absolute, x.tail)}
	return cell, nil
}

type pairedAnalysis struct {
	Schema         int             `json:"schemaVersion"`
	Kind           string          `json:"kind"`
	Algorithm      string          `json:"algorithm"`
	PolicyHash     string          `json:"policySha256"`
	InputHash      string          `json:"inputValueSha256"`
	Statements     int             `json:"familyStatements"`
	Confidence     float64         `json:"nominalFamilyConfidence"`
	Tail           float64         `json:"perTailProbability"`
	TailDraws      float64         `json:"expectedBootstrapTailDraws"`
	Assignments    json.RawMessage `json:"orderAssignments"`
	Cells          []pairedCell    `json:"cells"`
	Verdict        string          `json:"verdict"`
	Accepted       bool            `json:"performanceAccepted"`
	Gate           string          `json:"automaticGate"`
	Gates          json.RawMessage `json:"gates"`
	Interpretation string          `json:"interpretation"`
}

func analyzePaired(parent context.Context, raw json.RawMessage) (*pairedAnalysis, error) {
	return analyzePairedEffects(parent, raw, false)
}

// Intl.NumberFormat displays a negative zero for sign-reversed, equal rates.
// JSON.stringify always emits zero. Retain that distinction until rendering.
func analyzePairedEffects(parent context.Context, raw json.RawMessage, preserveSign bool) (*pairedAnalysis, error) {
	var input struct {
		SchemaVersion int
		Kind          string
		Policy        json.RawMessage
		Blocks        any
	}
	if json.Unmarshal(raw, &input) != nil || input.SchemaVersion != 1 || input.Kind != "normalized-paired-observations" {
		return nil, errors.New("Unsupported paired input")
	}
	p, err := readPairedPolicy(input.Policy)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(p.ms)*time.Millisecond)
	defer cancel()
	x, err := p.experiment(input.Blocks)
	if err != nil {
		return nil, err
	}
	x.preserveSign = preserveSign
	assignments := newGraphState()
	// Object.fromEntries enumerates array-index block IDs before text keys.
	keys := slices.Clone(p.ids)
	slices.SortStableFunc(keys, func(a, b string) int {
		if configIndex(a) < configIndex(b) {
			return -1
		}
		if configIndex(a) > configIndex(b) {
			return 1
		}
		return 0
	})
	for _, id := range keys {
		assignments.set(id, x.assignments[id])
	}
	result := &pairedAnalysis{
		Schema: 1, Kind: "paired-statistical-analysis", Algorithm: pairedAlgorithm, Statements: x.statements, Confidence: 1 - p.alpha, Tail: x.tail,
		TailDraws: float64(p.replicates) * x.tail, Assignments: assignments.wire(), Verdict: "uncalibrated-statistical-analysis", Gate: "disabled",
		Gates:          json.RawMessage(`{"rawEvidence":"caller-supplied-references; independent-adapter-verification-required","blockIndependence":"assumed-not-proven; lag-correlation-is-descriptive-only","coverage":"requires-model-checks-and-real-A/A-calibration","practicalBudgets":"requires-calibration"}`),
		Interpretation: "Positive effects mean deterioration. Block pairs, never individual requests, are resampled together. Bonferroni allocations require valid marginal coverage; they cannot repair bootstrap undercoverage. Budget relations are numerical diagnostics, not accepted regression/equivalence verdicts.",
	}
	for i := range p.metrics {
		if err = pairedDeadline(ctx); err != nil {
			return nil, err
		}
		cell, err := x.cell(ctx, i)
		if err != nil {
			return nil, err
		}
		if len(cell.Issues) > 0 {
			result.Verdict = "quality-issues"
		}
		result.Cells = append(result.Cells, cell)
	}
	if err = pairedDeadline(ctx); err != nil {
		return nil, err
	}
	if result.PolicyHash, err = comparisonDigest(input.Policy); err != nil {
		return nil, err
	}
	result.InputHash, err = comparisonDigest(raw)
	return result, err
}

func pairedAnalysisCommand(in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(in, (8<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 8<<20 {
		return errors.New("Input must be a regular JSON file of at most 8 MiB")
	}
	result, err := analyzePaired(context.Background(), raw)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return enc.Encode(result)
}
