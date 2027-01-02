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
	"fmt"
	"io"
	"slices"
)

const throughputVersion = "0.2.1"

type scheduleRequest struct {
	Legacy          bool    `json:"legacy,omitempty"`
	OwnedCases      bool    `json:"ownedCases,omitempty"`
	Track           string  `json:"track,omitempty"`
	CalibrationOnly bool    `json:"calibrationOnly,omitempty"`
	Cases           int     `json:"cases"`
	PlateauGain     float64 `json:"plateauGain"`
	windowSettings
}

type point struct {
	Risks       []string `json:"risks,omitempty"`
	Concurrency int      `json:"concurrency"`
	Goodput     float64  `json:"goodput"`
	Eligible    bool     `json:"eligible"`
}

type selection struct {
	Risks           []string `json:"risks,omitempty"`
	Candidate       *int     `json:"candidate"`
	Confirmation    []int    `json:"confirmation"`
	PlateauObserved bool     `json:"plateauObserved"`
	Reason          string   `json:"reason"`
}

// The ramp is ascending. Select the highest observed valid-answer rate, breaking
// ties in favor of a clean window and then the lower concurrency.
func selectPoints(points []point, settings scheduleRequest) selection {
	if settings.Legacy {
		return legacySelection(points, settings)
	}
	peak := -1
	for i, p := range points {
		if !p.Eligible || p.Goodput <= 0 {
			continue
		}
		if peak < 0 || p.Goodput > points[peak].Goodput ||
			(p.Goodput == points[peak].Goodput && len(p.Risks) == 0 && len(points[peak].Risks) > 0) {
			peak = i
		}
	}
	if peak < 0 {
		return selection{Confirmation: []int{}, Reason: "no-eligible-point"}
	}
	best := points[peak]
	s := selection{Candidate: &best.Concurrency, Confirmation: []int{best.Concurrency}, Risks: best.Risks, Reason: "platform-not-established"}
	// Prefer a cheaper near-peak alternative. Otherwise use the next higher
	// eligible point, or the closest lower point at the end of the ramp.
	neighbor := -1
	for i, p := range points {
		if i == peak || !p.Eligible || p.Goodput <= 0 {
			continue
		}
		if p.Goodput >= best.Goodput*(1-settings.PlateauGain) {
			neighbor = i
			s.PlateauObserved = true
			s.Reason = "candidate-platform-observed"
			break
		}
		if neighbor < peak {
			neighbor = i
		}
	}
	if settings.ConfirmNeighbors && neighbor >= 0 {
		s.Confirmation = append(s.Confirmation, points[neighbor].Concurrency)
	}
	return s
}

// Frozen v0.2.0 attempts selected the first eligible point within tolerance
// and always measured its original neighbor, even if that neighbor was rejected.
func legacySelection(points []point, settings scheduleRequest) selection {
	best := 0.0
	for _, p := range points {
		if p.Eligible && p.Goodput > best {
			best = p.Goodput
		}
	}
	for i, p := range points {
		if !p.Eligible || p.Goodput <= 0 || p.Goodput < best*(1-settings.PlateauGain) {
			continue
		}
		s := selection{Candidate: &p.Concurrency, Confirmation: []int{p.Concurrency}, Reason: "platform-not-established"}
		next := i + 1
		if next < len(points) {
			s.PlateauObserved = points[next].Eligible && points[next].Goodput <= p.Goodput*(1+settings.PlateauGain)
			if s.PlateauObserved {
				s.Reason = "candidate-platform-observed"
			}
		} else {
			next = i - 1
		}
		if settings.ConfirmNeighbors && next >= 0 {
			s.Confirmation = append(s.Confirmation, points[next].Concurrency)
		}
		return s
	}
	return selection{Confirmation: []int{}, Reason: "no-eligible-point"}
}

type step struct {
	Action    string       `json:"action"`
	Case      int          `json:"case"`
	Selection *selection   `json:"selection,omitempty"`
	Window    *stageWindow `json:"window,omitempty"`
	Confirmed bool         `json:"confirmed,omitempty"`
}

// One acknowledgement per adapter call. EOF (including a failed/disconnected
// adapter) ends the schedule before another phase can be dispatched.
func runSchedule(input io.Reader, output io.Writer) error {
	return exchangeThroughput(json.NewDecoder(input), json.NewEncoder(output), nil)
}

func exchangeThroughput(in *json.Decoder, out *json.Encoder, expected *scheduleRequest) error {
	var settings scheduleRequest
	if err := readWorkflowFrame(in, &settings); err != nil {
		return err
	}
	if expected != nil && (settings.Track != expected.Track || settings.CalibrationOnly != expected.CalibrationOnly) {
		return fmt.Errorf("workload adapter changed the requested track or calibration mode")
	}
	if settings.Cases < 0 || settings.PlateauGain < 0 || settings.PlateauGain > 0.5 {
		return fmt.Errorf("invalid schedule settings")
	}
	exchange := func(s step, reply any) error {
		if err := out.Encode(s); err != nil {
			return err
		}
		return readWorkflowFrame(in, reply)
	}
	var ack struct{}
	if settings.Track != "" {
		if settings.Track != "http" && settings.Track != "graph" {
			return fmt.Errorf("invalid schedule track")
		}
		var cache struct{ Ready *bool }
		if err := exchange(step{Action: "calibration-check"}, &cache); err != nil {
			return err
		}
		if cache.Ready == nil {
			return fmt.Errorf("missing calibration cache decision")
		}
		if !*cache.Ready {
			if err := exchange(step{Action: "calibration-start"}, &ack); err != nil {
				return err
			}
			// Both tracks freeze two representative requests in their light
			// calibration. A failed probe can never publish a reusable record.
			for i := 0; i < 2; i++ {
				if err := exchange(step{Action: "calibration-probe", Case: i}, &ack); err != nil {
					return err
				}
			}
			if err := exchange(step{Action: "calibration-finish"}, &ack); err != nil {
				return err
			}
		}
		if settings.CalibrationOnly {
			return out.Encode(step{Action: "done"})
		}
		if settings.Track == "graph" {
			if err := exchange(step{Action: "initialize"}, &ack); err != nil {
				return err
			}
		}
	}
	for i := 0; i < settings.Cases; i++ {
		if settings.OwnedCases {
			if err := exchange(step{Action: "measure", Case: i}, &ack); err != nil {
				return err
			}
			continue
		}
		err := settings.measureCase(caseActions{
			measure: func(stage string, window stageWindow) ([]point, error) {
				type measuredPoint struct {
					point
					Observation *throughputObservation
				}
				var rows []measuredPoint
				if stage == "confirmation" {
					var reply struct{ Points []measuredPoint }
					if err := exchange(step{Action: "confirm", Case: i, Window: &window}, &reply); err != nil {
						return nil, err
					}
					rows = reply.Points
				} else if err := exchange(step{Action: "explore", Case: i, Window: &window}, &rows); err != nil {
					return nil, err
				}
				points := make([]point, len(rows))
				for n, row := range rows {
					points[n] = row.point
					if row.Observation != nil {
						row.Observation.Concurrency, row.Observation.Goodput = row.Concurrency, row.Goodput
						points[n] = row.Observation.point(stage == "exploration" && !settings.Legacy)
					}
				}
				return points, nil
			},
			selected: func(s selection) error {
				return exchange(step{Action: "selected", Case: i, Selection: &s}, &ack)
			},
			finished: func(confirmed bool) error {
				return exchange(step{Action: "completed", Case: i, Confirmed: confirmed}, &ack)
			},
		})
		if err != nil {
			return err
		}
	}
	return out.Encode(step{Action: "done"})
}

type caseActions struct {
	measure  func(string, stageWindow) ([]point, error)
	selected func(selection) error
	finished func(bool) error
}

// The live owner and programmatic adapters use identical windows and selection.
// Persist the decision before admitting an independently measured confirmation.
func (settings scheduleRequest) measureCase(actions caseActions) error {
	points, err := actions.measure("exploration", settings.exploration())
	if err != nil {
		return err
	}
	s := selectPoints(points, settings)
	if err := actions.selected(s); err != nil {
		return err
	}
	if len(s.Confirmation) == 0 {
		return actions.finished(false)
	}
	retests, err := actions.measure("confirmation", settings.confirmation(s.Confirmation))
	if err != nil {
		return err
	}
	rates, _ := confirmedRates(retests, settings.ConfirmRepeats)
	return actions.finished(slices.ContainsFunc(rates, func(r confirmedRate) bool {
		return slices.Contains(s.Confirmation, r.Concurrency)
	}))
}
