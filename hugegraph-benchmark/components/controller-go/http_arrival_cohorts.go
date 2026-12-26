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
	"errors"
	"math"
	"slices"
)

// These are the public report's phase-relative arrival cohorts. A terminal or
// validation crossing the nominal duration belongs to its original arrival.
type arrivalCounts struct {
	Records           int `json:"records"`
	Sent              int `json:"sent"`
	Completed         int `json:"completed"`
	Correct           int `json:"correct"`
	Errors            int `json:"errors"`
	Dropped           int `json:"dropped"`
	NotSent           int `json:"notSent"`
	Late              int `json:"late"`
	CompleteResponses int `json:"completeResponses"`
}
type arrivalCompletion struct {
	TerminalOutside   int `json:"terminalOutsideArrivalWindow"`
	ValidationOutside int `json:"validationOutsideArrivalWindow"`
	TerminalInDrain   int `json:"terminalInDrain"`
	ValidationInDrain int `json:"validationInDrain"`
}
type arrivalBucket struct {
	start, end                                       float64
	counts                                           arrivalCounts
	outcomes                                         traceCounts
	completion                                       arrivalCompletion
	correct, complete, failed, scheduler, validation []float64
}

type arrivalPhase struct {
	detailed bool
	source   viewObject
	width    int
	duration float64
	windows  []arrivalBucket
	drain    arrivalBucket
}

func newArrivalPhase(p *tracePhase, width int) *arrivalPhase {
	n := int(math.Ceil(p.duration / float64(width)))
	phase := &arrivalPhase{width: width, duration: p.duration, windows: make([]arrivalBucket, n), drain: arrivalBucket{start: p.duration, end: max(p.duration, p.elapsed)}}
	for i := range phase.windows {
		phase.windows[i].start = float64(i * width)
		phase.windows[i].end = min(float64((i+1)*width), p.duration)
	}
	return phase
}

// Called only for samples accepted by the trace validator. The public report
// displays correct latency for nominal windows and all five metrics for drain.
func (p *arrivalPhase) add(s traceSample) {
	arrival := s.number("sentMs")
	unsent := s.null("sentMs")
	if unsent {
		arrival = s.number("observedMs")
	}
	b := &p.drain
	drain := arrival >= p.duration
	if !drain {
		b = &p.windows[int(math.Floor(arrival/float64(p.width)))]
	}
	c := &b.counts
	c.Records++
	outcome := s["outcome"].(string)
	b.outcomes.add(outcome)
	if s["late"] == true {
		c.Late++
	}
	if unsent {
		c.Dropped++
		c.NotSent++
		return
	}
	c.Sent++
	c.Completed++
	end := s.number("endMs")
	duration := end - arrival
	if outcome == "ok" {
		c.Correct++
		b.correct = append(b.correct, duration)
	} else {
		c.Errors++
		if p.detailed || drain {
			b.failed = append(b.failed, duration)
		}
	}
	if p.detailed || drain {
		b.scheduler = append(b.scheduler, arrival-s.number("scheduledMs"))
	}
	if end > b.end {
		b.completion.TerminalOutside++
	}
	if end > p.duration {
		b.completion.TerminalInDrain++
	}
	if s["completeResponse"] == true {
		c.CompleteResponses++
		cost := s.number("validationMs")
		if p.detailed || drain {
			b.complete = append(b.complete, duration)
			b.validation = append(b.validation, cost)
		}
		if end+cost > b.end {
			b.completion.ValidationOutside++
		}
		if end+cost > p.duration {
			b.completion.ValidationInDrain++
		}
	}
}

type arrivalPolicy struct {
	Width   int `json:"windowMs"`
	Minimum int `json:"minimumRequestsPerWindow"`
	P99     int `json:"minimumP99Requests"`
}
type arrivalRanks struct {
	P50 *float64 `json:"p50"`
	P95 *float64 `json:"p95"`
	P99 *float64 `json:"p99"`
	Max *float64 `json:"max"`
}
type arrivalMetric struct {
	Count        int          `json:"count"`
	SampleStatus string       `json:"sampleStatus"`
	P99Status    string       `json:"p99Status"`
	P50          *float64     `json:"p50"`
	P95          *float64     `json:"p95"`
	P99          *float64     `json:"p99"`
	Observed     arrivalRanks `json:"observedNearestRank"`
}

func (p arrivalPolicy) metric(values []float64) arrivalMetric {
	n := len(values)
	m := arrivalMetric{Count: n, SampleStatus: "unknown", P99Status: "unknown"}
	if n == 0 {
		return m
	}
	slices.Sort(values)
	rank := func(q float64) *float64 { return &values[int(math.Ceil(float64(n)*q))-1] }
	m.Observed = arrivalRanks{rank(.5), rank(.95), rank(.99), &values[n-1]}
	if n >= p.Minimum {
		m.SampleStatus = "descriptive"
		m.P50 = m.Observed.P50
		m.P95 = m.Observed.P95
		if n >= p.P99 {
			m.P99Status = "descriptive"
			m.P99 = m.Observed.P99
		}
	}
	return m
}

func (b *arrivalBucket) record(policy arrivalPolicy, kind string, index any) json.RawMessage {
	status := "descriptive"
	flags := []string{}
	if b.counts.Sent < policy.Minimum {
		status = "unknown"
		flags = append(flags, "insufficient-sent-requests")
	}
	if b.completion.TerminalOutside > 0 {
		flags = append(flags, "request-terminal-crosses-window")
	}
	if b.completion.ValidationOutside > 0 {
		flags = append(flags, "validation-completion-crosses-window")
	}
	metrics := orderedObjectJSON(map[string]any{"correctResponseMs": policy.metric(b.correct), "allCompleteResponseMs": policy.metric(b.complete), "failedDurationMs": policy.metric(b.failed), "schedulerDelayMs": policy.metric(b.scheduler), "validationMs": policy.metric(b.validation)}, "correctResponseMs allCompleteResponseMs failedDurationMs schedulerDelayMs validationMs")
	return orderedObjectJSON(map[string]any{"kind": kind, "index": index, "startMs": b.start, "endMs": b.end, "counts": b.counts, "outcomes": b.outcomes, "completion": b.completion, "metrics": metrics, "sampleStatus": status, "flags": flags}, "kind index startMs endMs counts outcomes completion metrics sampleStatus flags")
}

func (p *arrivalPhase) report(policy arrivalPolicy, saved *tracePhase) (json.RawMessage, error) {
	var scheduled, sent, completed, correct, failed, dropped, notSent, late, terminal, validation, responses int
	outcomes := map[string]int{}
	sum := func(b *arrivalBucket) {
		c := b.counts
		scheduled += c.Records
		sent += c.Sent
		completed += c.Completed
		correct += c.Correct
		failed += c.Errors
		dropped += c.Dropped
		notSent += c.NotSent
		late += c.Late
		responses += c.CompleteResponses
		terminal += b.completion.TerminalInDrain
		validation += b.completion.ValidationInDrain
		for k, n := range b.outcomes.values {
			outcomes[k] += n
		}
	}
	windows := make([]json.RawMessage, 0, len(p.windows))
	for i := range p.windows {
		b := &p.windows[i]
		sum(b)
		if p.detailed {
			windows = append(windows, b.record(policy, "arrival-window", i))
			continue
		}
		metric := policy.metric(b.correct)
		windows = append(windows, orderedObjectJSON(map[string]any{"startMs": b.start, "endMs": b.end, "counts": b.counts, "metrics": map[string]any{"correctResponseMs": metric}}, "startMs endMs counts metrics"))
	}
	sum(&p.drain)
	if scheduled != saved.Scheduled || scheduled != correct+failed+dropped || sent != correct+failed || notSent != dropped || len(outcomes) != len(saved.Counts.values) {
		return nil, errors.New("HTTP_PHASE_WINDOWS: arrival window count conservation failed")
	}
	for k, n := range outcomes {
		if saved.Counts.values[k] != n {
			return nil, errors.New("HTTP_PHASE_WINDOWS: arrival window count conservation failed")
		}
	}
	for _, pair := range []struct {
		k         string
		got, want int
	}{{"sent", sent, saved.Sent}, {"completed", completed, saved.Completed}, {"errors", failed, saved.Failed}, {"dropped", dropped, saved.Dropped}, {"late", late, saved.Late}} {
		if pair.got != pair.want {
			return nil, errors.New("HTTP_PHASE_WINDOWS: arrival " + pair.k + " count differs")
		}
	}
	overlay := orderedObjectJSON(map[string]any{"requestTerminals": terminal, "completeResponseValidations": validation}, "requestTerminals completeResponseValidations")
	drain := orderedObjectJSON(map[string]any{"arrivals": p.drain.record(policy, "drain-arrivals", nil), "completionOverlay": overlay}, "arrivals completionOverlay")
	if p.detailed {
		driver := newGraphState()
		for _, k := range []string{"averageCpuCores", "eventLoopUtilization", "eventLoopDelayMs", "maxRssKiB"} {
			driver.set(k, p.source[k])
		}
		driver.set("scope", "whole-phase-including-drain; unavailable per window")
		totals := arrivalCounts{scheduled, sent, completed, correct, failed, dropped, notSent, late, responses}
		ordered := traceCounts{values: outcomes}
		seen := map[string]bool{}
		for i := 0; i <= len(p.windows); i++ {
			bucket := &p.drain
			if i < len(p.windows) {
				bucket = &p.windows[i]
			}
			for _, key := range bucket.outcomes.order {
				if !seen[key] {
					ordered.order = append(ordered.order, key)
					seen[key] = true
				}
			}
		}
		return orderedObjectJSON(evidenceObject{
			"name": saved.name, "durationMs": p.duration, "elapsedWithDrainMs": saved.elapsed, "observationThroughMs": saved.elapsed, "phaseEndedEarly": saved.elapsed < p.duration,
			"totals": totals, "outcomes": ordered, "windows": windows, "drain": drain, "driverWholePhase": driver.wire(),
		}, "name durationMs elapsedWithDrainMs observationThroughMs phaseEndedEarly totals outcomes windows drain driverWholePhase"), nil
	}
	return orderedObjectJSON(map[string]any{"name": saved.name, "durationMs": p.duration, "windows": windows, "drain": drain}, "name durationMs windows drain"), nil
}

// Defer window-specific errors until the entire raw archive passes validation.
// A damaged archive must retain its original diagnostic with --windows enabled.
type archiveWindows struct {
	completion *archiveWindows // optional completion cohorts over the same verified trace
	mode       string
	records    int
	buckets    int
	policy     arrivalPolicy
	runs       []json.RawMessage
	problem    error
}

func (w *archiveWindows) budget(profile map[string]any, runs int) {
	if w.mode == "completion-windows" || w.mode == "driver-cost" {
		return
	}
	// Unsupported numeric shapes retain the source reader's original semantics.
	if value := profile["warmupMs"]; jsTruthy(value) && !withinInt(value, 1, maxJSSafeInteger) {
		w.problem = errProtocolCompatibility
		return
	}
	count := func(k string) float64 { return math.Ceil(evidenceNumber(profile, k)/float64(w.policy.Width)) + 1 }
	n := count("durationMs")
	if jsTruthy(profile["warmupMs"]) {
		n += count("warmupMs")
	}
	if !(n*float64(runs) <= 16384) {
		w.problem = errors.New("HTTP_PHASE_WINDOWS: window budget exceeded")
	}
}
func (w *archiveWindows) record(id string, names []string, saved map[string]*tracePhase) {
	if w.problem != nil {
		return
	}
	phases := make([]json.RawMessage, 0, len(names))
	for _, k := range names {
		phase := saved[k]
		raw, err := phase.windows.report(w.policy, phase)
		if err != nil {
			w.problem = err
			return
		}
		phases = append(phases, raw)
	}
	w.runs = append(w.runs, orderedObjectJSON(map[string]any{"id": id, "phases": phases}, "id phases"))
}
func (w *archiveWindows) view() viewObject {
	if w == nil {
		return nil
	}
	policy, _ := jsJSON(w.policy)
	runs, _ := jsJSON(w.runs)
	return viewObject{"runs": runs, "policy": policy}
}
