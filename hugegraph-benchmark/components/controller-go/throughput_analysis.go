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
	"sort"
	"strings"
)

type throughputObservation struct {
	Stage                    string
	Concurrency              int
	Goodput                  float64
	Correct, Failed, Dropped int64
	Issues                   []string
}
type observationHealth struct {
	Eligible      bool     `json:"eligible"`
	Blockers      []string `json:"blockers"`
	Unknown       []string `json:"unknown"`
	Qualification string   `json:"qualification"`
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
	Health    []observationHealth `json:"health"`
	Selection selection           `json:"selection"`
	Confirmed []confirmedRate     `json:"confirmed"`
	Highest   *float64            `json:"highest"`
}

// Replay the same point selection as the live scheduler from independently
// verified measurements. Repetitions remain grouped by their measured load.
func assessPoints(input pointAnalysisInput) pointAnalysisResult {
	health := make([]observationHealth, len(input.Rows))
	var confirmation []point
	points := input.Points
	for i, r := range input.Rows {
		health[i] = r.health()
		p := point{r.Concurrency, r.Goodput, health[i].Eligible}
		points = append(points, p)
		if r.Stage == "confirmation" {
			confirmation = append(confirmation, p)
		}
	}
	confirmed, highest := confirmedRates(confirmation, input.Settings.ConfirmRepeats)
	return pointAnalysisResult{health, selectPoints(points, input.Settings), confirmed, highest}
}

// The scheduler and offline report require the same healthy repetitions
// at a single load. Never pool a candidate with its neighbor.
func confirmedRates(points []point, repeats int) ([]confirmedRate, *float64) {
	loads := make(map[int][]float64)
	var order []int
	for _, p := range points {
		if !p.Eligible {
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
		if len(rates) != repeats {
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
