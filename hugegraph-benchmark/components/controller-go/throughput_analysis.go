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
	"encoding/json"
	"io"
	"slices"
	"sort"
	"strings"
)

// Only use facts already verified in the phase summary. No extra sampling.
type phaseSignals struct {
	Name                        string
	Sent, Correct, Failed, Late int64
	StatusCounts, Outcomes      map[string]int64
	ResourceSignals             struct {
		CpuFractionOfDeclaredQuota, ThrottledUsec, MaxRssKiB, DeclaredMaxRssBytes *float64
	}
}

type throughputObservation struct {
	Stage                    string
	Concurrency              int
	Goodput                  float64
	Correct, Failed, Dropped int64
	Issues                   []string
	DurationMs               float64
	Diagnostics              struct{ Phases []phaseSignals }
}
type observationHealth struct {
	RetestStatus             string   `json:"retestStatus,omitempty"`
	WarmupThrottledUsec      *float64 `json:"warmupThrottledUsec,omitempty"`
	MeasurementThrottledUsec *float64 `json:"measurementThrottledUsec,omitempty"`
	EligibleForRetest        *bool    `json:"eligibleForRetest,omitempty"`
	Eligible                 bool     `json:"eligible"`
	Blockers                 []string `json:"blockers"`
	Unknown                  []string `json:"unknown"`
	Qualification            string   `json:"qualification"`
}

func (r throughputObservation) health() observationHealth {
	h := observationHealth{Blockers: []string{}, Unknown: []string{}, Qualification: "observation-only"}
	for _, issue := range r.Issues {
		if strings.HasSuffix(issue, ":go-resource-isolation-unverified") || strings.HasSuffix(issue, ":go-time-namespace-unavailable") {
			h.Unknown = append(h.Unknown, issue)
		} else {
			h.Blockers = append(h.Blockers, issue)
		}
	}
	h.Eligible = r.Correct > 0 && r.Failed == 0 && r.Dropped == 0 && len(h.Blockers) == 0
	return h
}

// A status count alone cannot rule out a wrong answer or a transport error.
// Account for every failure and require an HTTP rejection for each of them.
func (p phaseSignals) onlyRejections() bool {
	return p.Failed > 0 && p.Correct+p.Failed == p.Sent && p.Outcomes["http-status"] == p.Failed &&
		p.StatusCounts["429"]+p.StatusCounts["503"] == p.Failed
}

func (p phaseSignals) lightThrottle(durationMs float64) bool {
	s := p.ResourceSignals
	return durationMs > 0 && p.Late == 0 && s.ThrottledUsec != nil && *s.ThrottledUsec > 0 &&
		*s.ThrottledUsec <= durationMs*1000*0.01 &&
		s.CpuFractionOfDeclaredQuota != nil && *s.CpuFractionOfDeclaredQuota <= 0.8 &&
		s.MaxRssKiB != nil && s.DeclaredMaxRssBytes != nil && *s.MaxRssKiB*1024 <= *s.DeclaredMaxRssBytes
}

// Keep strict eligibility and blockers intact for calibration and confirmation.
// Exploration alone may spend a fresh confirmation window on a promising load.
func (r throughputObservation) point(explore bool) point {
	h := r.health()
	p := point{Concurrency: r.Concurrency, Goodput: r.Goodput, Eligible: h.Eligible}
	if !explore || h.Eligible || r.Correct <= 0 || r.Dropped != 0 || len(h.Blockers) == 0 {
		return p
	}
	var warm, measure phaseSignals
	for _, phase := range r.Diagnostics.Phases {
		switch phase.Name {
		case "warmup":
			warm = phase
		case "measurement":
			measure = phase
		}
	}
	if r.Failed != 0 && (measure.Failed != r.Failed || measure.Correct != r.Correct ||
		!measure.onlyRejections() || measure.Failed*100 > measure.Sent*2) {
		return p
	}
	for i, issue := range h.Blockers {
		switch issue {
		case "warmup:driver-pressure-observed", "warmup:dropped-arrivals":
		case "warmup:request-errors-or-wrong-answers":
			if !warm.onlyRejections() {
				return p
			}
			h.Blockers[i] = "warmup:http-rejections"
		case "measurement:request-errors-or-wrong-answers":
			if r.Failed == 0 {
				return p
			}
			h.Blockers[i] = "measurement:http-rejections"
		case "measurement:driver-pressure-observed":
			if !measure.lightThrottle(r.DurationMs) {
				return p
			}
			h.Blockers[i] = "measurement:light-throttling"
		default:
			return p
		}
	}
	p.Eligible = true
	p.Risks = h.Blockers
	return p
}

type confirmedRate struct {
	Concurrency int        `json:"concurrency"`
	Repeats     int        `json:"repeats"`
	Median      float64    `json:"median"`
	Range       [2]float64 `json:"range"`
}

type pointAnalysisInput struct {
	Rows     []throughputObservation
	Points   []point
	Settings scheduleRequest
}
type pointAnalysisResult struct {
	Health                 []observationHealth `json:"health"`
	Selection              selection           `json:"selection"`
	Confirmed              []confirmedRate     `json:"confirmed"`
	Highest                *float64            `json:"highest"`
	PeakConcurrency        *int                `json:"peakConcurrency"`
	RecommendedConcurrency *int                `json:"recommendedConcurrency"`
	RecommendedGoodput     *float64            `json:"recommendedGoodput"`
}

// Replay the same point selection as the live scheduler from independently
// verified measurements. Repetitions remain grouped by their measured load.
func assessPoints(input pointAnalysisInput) pointAnalysisResult {
	health := make([]observationHealth, len(input.Rows))
	var confirmation []point
	points := input.Points
	for i, r := range input.Rows {
		health[i] = r.health()
		if r.Stage == "confirmation" {
			confirmation = append(confirmation, r.point(false))
		} else {
			p := r.point(!input.Settings.Legacy)
			if !input.Settings.Legacy && r.Stage == "exploration" {
				allowed := p.Eligible && p.Goodput > 0
				health[i].EligibleForRetest = &allowed
			}
			points = append(points, p)
		}
	}
	result := pointAnalysisResult{Health: health, Selection: selectPoints(points, input.Settings)}
	confirmation = slices.DeleteFunc(confirmation, func(p point) bool {
		return !slices.Contains(result.Selection.Confirmation, p.Concurrency)
	})
	result.Confirmed, result.Highest = confirmedRates(confirmation, input.Settings.ConfirmRepeats)
	// Only compare complete sets of strictly healthy repeats. The tolerance
	// applies to their medians, not a pooled sample or the exploratory rate.
	if result.Highest != nil && *result.Highest > 0 {
		floor := *result.Highest * (1 - input.Settings.PlateauGain)
		for _, rate := range result.Confirmed {
			c, m := rate.Concurrency, rate.Median
			if m == *result.Highest && (result.PeakConcurrency == nil || c < *result.PeakConcurrency) {
				result.PeakConcurrency = &c
			}
			if m >= floor && (result.RecommendedConcurrency == nil || c < *result.RecommendedConcurrency) {
				result.RecommendedConcurrency = &c
				result.RecommendedGoodput = &m
			}
		}
	}
	return result
}

// The scheduler and offline report require the same healthy repetitions
// at a single load. Never pool a candidate with its neighbor.
func confirmedRates(points []point, repeats int) ([]confirmedRate, *float64) {
	loads := make(map[int][]float64)
	var order []int
	rejected := map[int]bool{}
	for _, p := range points {
		if !p.Eligible {
			rejected[p.Concurrency] = true
			continue
		}
		if _, ok := loads[p.Concurrency]; !ok {
			order = append(order, p.Concurrency)
		}
		loads[p.Concurrency] = append(loads[p.Concurrency], p.Goodput)
	}
	confirmed := []confirmedRate{}
	var highest *float64
	for _, c := range order {
		rates := loads[c]
		if rejected[c] || len(rates) != repeats {
			continue
		}
		sort.Float64s(rates)
		m := len(rates) / 2
		median := rates[m]
		if len(rates)%2 == 0 {
			median = (rates[m-1] + rates[m]) / 2
		}
		confirmed = append(confirmed, confirmedRate{c, len(rates), median, [2]float64{rates[0], rates[len(rates)-1]}})
		if highest == nil || *highest < median {
			highest = &median
		}
	}
	return confirmed, highest
}

func analyzeThroughputPoints(r io.Reader, w io.Writer) error {
	var groups []pointAnalysisInput
	if err := json.NewDecoder(r).Decode(&groups); err != nil {
		return err
	}
	results := make([]pointAnalysisResult, len(groups))
	for i, g := range groups {
		results[i] = assessPoints(g)
	}
	return json.NewEncoder(w).Encode(results)
}
