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
)

type calibrationInterval struct {
	Low        float64 `json:"low"`
	High       float64 `json:"high"`
	Confidence float64 `json:"confidence"`
	Method     string  `json:"method"`
	Assumption string  `json:"assumption"`
}

func binomialCDF(k, n int, p float64) float64 {
	if k < 0 {
		return 0
	}
	if k >= n || p == 0 {
		return 1
	}
	if p == 1 {
		return 0
	}
	left, right := math.Log1p(-p), math.Log(p)
	term, maximum, sum := float64(n)*left, math.Inf(-1), 0.0
	for j := 0; j <= k; j++ {
		if term > maximum {
			sum = sum*math.Exp(maximum-term) + 1
			maximum = term
		} else {
			sum += math.Exp(term - maximum)
		}
		term += math.Log(float64(n-j)) - math.Log(float64(j+1)) + right - left
	}
	return min(1, math.Exp(maximum)*sum)
}

// Independent trial families supply the denominator. Unknown outcomes widen
// the planned envelope and cannot count towards the observed trial count.
func binomialInterval(success, total int, confidence float64) *calibrationInterval {
	if total < 1 || total > 10000 || success < 0 || success > total || !(confidence >= 0.8 && confidence <= 0.999999) {
		return nil
	}
	interval := &calibrationInterval{0, 1, confidence, "clopper-pearson-binomial-tail-inversion-binary64", "independent-identically-distributed-experiment-family-decisions; not proven by this interval"}
	tail := (1 - confidence) / 2
	if success > 0 {
		lo, hi := 0.0, 1.0
		for range 80 {
			p := (lo + hi) / 2
			if 1-binomialCDF(success-1, total, p) < tail {
				lo = p
			} else {
				hi = p
			}
		}
		interval.Low = lo
	}
	if success < total {
		lo, hi := 0.0, 1.0
		for range 80 {
			p := (lo + hi) / 2
			if binomialCDF(success, total, p) > tail {
				lo = p
			} else {
				hi = p
			}
		}
		interval.High = hi
	}
	return interval
}

type aaAssessment struct {
	evidence, eligible, change bool
	state                      string
	row                        *graphState
}

func assessAA(verification, analysis json.RawMessage, external []string) *aaAssessment {
	v := evDecode(verification)
	issues := append([]string{}, external...)
	if v["valid"] != true {
		issues = append(issues, "EVIDENCE_INVALID")
	}
	if v["statisticsEligible"] != true {
		issues = append(issues, "STATISTICS_INELIGIBLE")
	}
	raw, _ := evView(analysis).list("cells")
	if len(raw) == 0 {
		issues = append(issues, "METRIC_FAMILY_MISSING")
	}
	change, within, excludes := false, true, false
	cells := make([]json.RawMessage, 0, len(raw))
	for _, wire := range raw {
		c, w := evDecode(wire), evView(wire)
		metric := asObject(c["metric"])
		interval := func(name string) pairInterval {
			b := asObject(evAt(c, "bootstrapIntervals."+name))
			return pairInterval{evidenceNumber(b, "low"), evidenceNumber(b, "high")}
		}
		bounds := pairIntervals{Relative: interval("relative"), Absolute: interval("absolute")}
		r, d := bounds.Relative, bounds.Absolute
		rel, abs := evidenceNumber(metric, "relativeBudget"), evidenceNumber(metric, "absoluteBudget")
		relation := asText(c["budgetRelation"])
		if relation == "" {
			relation = "not-assessed"
		}
		supported := evSame(c["issues"], []string{}) && evSame(c["warnings"], []string{}) && r.Low <= r.High && d.Low <= d.High && rel >= 0 && abs >= 0
		qualified := supported && bounds.relation(rel, abs) == relation
		if !qualified {
			id := asText(metric["id"])
			if id == "" {
				id = "missing"
			}
			issues = append(issues, "METRIC_UNQUALIFIED:"+id)
		}
		nonzero := qualified && (r.Low > 0 || r.High < 0 || d.Low > 0 || d.High < 0)
		cells = append(cells, evRecord("metricId qualified point bootstrapIntervals budgetRelation issues warnings excludesZero", metric["id"], qualified, w["point"], w["bootstrapIntervals"], relation, viewDefault(w["issues"], json.RawMessage("[]")), viewDefault(w["warnings"], json.RawMessage("[]")), nonzero))
		change = change || relation == "above-both-budgets" || relation == "below-both-budgets"
		within = within && relation == "within-at-least-one-budget"
		excludes = excludes || nonzero
	}
	a := &aaAssessment{evidence: v["valid"] == true && len(external) == 0, eligible: len(issues) == 0, state: "unknown", row: newGraphState()}
	var falsePositive, different any
	if a.eligible {
		a.change, falsePositive, different = change, change, excludes
		switch {
		case change:
			a.state = "false-positive-meaningful-change"
		case within:
			a.state = "equivalent-within-declared-budgets"
		default:
			a.state = "uncertain"
		}
	}
	a.row.set("evidenceValid", a.evidence)
	a.row.set("statisticsEligible", a.eligible)
	a.row.set("state", a.state)
	a.row.set("familyFalsePositive", falsePositive)
	a.row.set("familyExcludesZero", different)
	a.row.set("cells", cells)
	a.row.set("issues", uniqueStudyIssues(issues))
	return a
}
func uniqueStudyIssues(items []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range items {
		if !seen[v] {
			out = append(out, v)
			seen[v] = true
		}
	}
	return out
}

const aaRateOK = "within-predeclared-rate-bound-under-binomial-assumption"

type aaCohort struct {
	trials, valid, changes int
	rate                   string
	interval               *calibrationInterval
	envelope, wire         json.RawMessage
}

func assessCohort(experiments []*aaAssessment, assessment evidenceObject) aaCohort {
	c := aaCohort{trials: len(experiments), rate: "insufficient-evidence"}
	for _, a := range experiments {
		if a.eligible {
			c.valid++
			if a.change {
				c.changes++
			}
		}
	}
	unknown := c.trials - c.valid
	confidence, maximum := evidenceNumber(assessment, "confidence"), evidenceNumber(assessment, "maximumFamilyFalsePositiveRate")
	c.interval = binomialInterval(c.changes, c.valid, confidence)
	if c.trials > 0 {
		low := binomialInterval(c.changes, c.trials, confidence)
		high := binomialInterval(c.changes+unknown, c.trials, confidence)
		if low != nil && high != nil {
			c.envelope = evRecord("low high", low.Low, high.High)
		}
	}
	if unknown == 0 && float64(c.valid) >= evidenceNumber(assessment, "minimumExperiments") && c.interval != nil {
		switch {
		case c.interval.High <= maximum:
			c.rate = aaRateOK
		case c.interval.Low > maximum:
			c.rate = "above-predeclared-rate-bound-under-binomial-assumption"
		default:
			c.rate = "uncertain"
		}
	}
	c.wire = evRecord("plannedExperiments classifiableExperiments unknownExperiments observedFamilyFalsePositives plannedFalsePositiveCountRange classifiableCohortInterval plannedCohortIntervalEnvelope completeCohort minimumExperiments maximumFamilyFalsePositiveRate rateAssessment interpretation",
		c.trials, c.valid, unknown, c.changes, []int{c.changes, c.changes + unknown}, c.interval, c.envelope, unknown == 0, assessment["minimumExperiments"], maximum, c.rate,
		"Practical-change family decisions, not all zero-excluding confidence intervals; unknown experiments are never negative trials")
	return c
}

var engineeringPending = []string{"independent-clean-measurement-windows", "driver-headroom", "observer-and-validator-cost", "known-regression-detection", "warmup-stability", "formal-parameter-freeze"}

func (p *calibrationPlan) acceptance(experiments []*aaAssessment, c aaCohort) *graphState {
	result := newGraphState()
	if !p.v2 {
		return result
	}
	ids := make([]string, len(p.experiments))
	for i, e := range p.experiments {
		ids[i] = e.ID
	}
	// Registration already supplies one row for every planned ID, including
	// failures and absent executions. Only equivalent complete trials pass.
	status, overall := "unknown", "unknown"
	valid := func(a *aaAssessment) bool { return a.evidence && a.eligible }
	if slices.ContainsFunc(experiments, func(a *aaAssessment) bool { return valid(a) && a.change }) {
		status, overall = "failed", "failed"
	} else if len(ids) >= 2 && len(ids) == len(experiments) && !slices.ContainsFunc(experiments, func(a *aaAssessment) bool { return !valid(a) || a.state != "equivalent-within-declared-budgets" }) {
		status = "passed"
	}
	gates := []json.RawMessage{evRecord("id status minimumExperiments plannedExperiments evidenceSource experimentIds missingExperimentIds interpretation", "repeatability-aa", status, 2, len(ids), "independently-recomputed-predeclared-experiments", ids, []string{}, "At least two complete equivalent experiments may pass this contribution; meaningful change fails; fewer repeats, uncertain, degenerate, invalid and missing evidence remain unknown")}
	reasons := []string{}
	if status != "passed" {
		reasons = append(reasons, "engineering:repeatability-aa")
	}
	for _, id := range engineeringPending {
		gates = append(gates, evRecord("id status evidenceSource reason", id, "unknown", nil, "verified-evidence-adapter-not-connected"))
		reasons = append(reasons, "engineering:"+id)
	}
	engineering := evRecord("policyId scope status accepted gates", p.policy["id"], "A/A contribution plus explicitly unconnected required engineering gates", overall, false, gates)
	required := p.policy["empiricalFalsePositiveCertification"] == "required"
	empirical := evRecord("required status accepted definition plannedExperiments classifiableExperiments unknownExperiments observedFamilyFalsePositives classifiableCohortInterval plannedCohortIntervalEnvelope assumption interpretation", required, c.rate, c.rate == aaRateOK, evDecode(p.plan)["familyFalsePositiveDefinition"], c.trials, c.valid, c.trials-c.valid, c.changes, c.interval, c.envelope, "Independent identically distributed experiment-family decisions; stochastic independence is not proven by the tool", "Optional does not mean certified; the complete original cohort and its unknown denominator are retained")
	if required && c.rate != aaRateOK {
		reasons = append(reasons, "empirical-false-positive-certification")
	}
	result.set("acceptancePolicy", p.wire["acceptancePolicy"])
	result.set("engineering", engineering)
	result.set("empiricalCertification", empirical)
	result.set("policyAccepted", false)
	result.set("policyBlockingReasons", reasons)
	return result
}
