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
)

// Unlike an arrival cohort, a completion window splits a sent request's
// arrival and terminal events. The nominal endpoint belongs to the last
// measurement window. Only later events are attributed to drain.
type completionCounts struct {
	Scheduled     int `json:"scheduledArrivals"`
	Observed      int `json:"observedArrivals"`
	Sent          int `json:"sent"`
	NotSent       int `json:"notSent"`
	Finished      int `json:"finished"`
	Correct       int `json:"correct"`
	Errors        int `json:"sentErrors"`
	Timeouts      int `json:"timeouts"`
	DrainTimeouts int `json:"drainTimeouts"`
	Complete      int `json:"completeResponses"`
	Incomplete    int `json:"incompleteResponses"`
	LateSent      int `json:"lateSent"`
	LateNotSent   int `json:"lateNotSent"`
}

func (s *completionCounts) accumulate(c completionCounts) {
	s.Scheduled += c.Scheduled
	s.Observed += c.Observed
	s.Sent += c.Sent
	s.NotSent += c.NotSent
	s.Finished += c.Finished
	s.Correct += c.Correct
	s.Errors += c.Errors
	s.Timeouts += c.Timeouts
	s.DrainTimeouts += c.DrainTimeouts
	s.Complete += c.Complete
	s.Incomplete += c.Incomplete
	s.LateSent += c.LateSent
	s.LateNotSent += c.LateNotSent
}

type completionBucket struct {
	counts                              completionCounts
	finished, notSent                   traceCounts
	correct, endToEnd, complete, failed []float64
}
type completionPhase struct {
	duration, width float64
	windows         []completionBucket
}

func (p *completionPhase) at(t float64) *completionBucket {
	if t > p.duration {
		return &p.windows[len(p.windows)-1]
	}
	return &p.windows[min(int(t/p.width), len(p.windows)-2)]
}
func (p *completionPhase) add(s traceSample) {
	scheduled := s.number("scheduledMs")
	p.at(scheduled).counts.Scheduled++
	outcome := asText(s["outcome"])
	if s.null("sentMs") {
		b := p.at(s.number("observedMs"))
		b.counts.Observed++
		b.counts.NotSent++
		b.notSent.add(outcome)
		if s["late"] == true {
			b.counts.LateNotSent++
		}
		return
	}
	start, end := s.number("sentMs"), s.number("endMs")
	sent := p.at(start)
	sent.counts.Observed++
	sent.counts.Sent++
	if s["late"] == true {
		sent.counts.LateSent++
	}
	b := p.at(end)
	b.counts.Finished++
	b.finished.add(outcome)
	if s["completeResponse"] == true {
		b.counts.Complete++
		b.complete = append(b.complete, end-start)
	} else {
		b.counts.Incomplete++
	}
	if outcome == "ok" {
		b.counts.Correct++
		b.correct = append(b.correct, end-start)
		b.endToEnd = append(b.endToEnd, end-scheduled)
	} else {
		b.counts.Errors++
		b.failed = append(b.failed, end-start)
		switch outcome {
		case "timeout":
			b.counts.Timeouts++
		case "drain-timeout":
			b.counts.DrainTimeouts++
		}
	}
}
func completionPolicy(p arrivalPolicy) json.RawMessage {
	return orderedObjectJSON(evidenceObject{"windowMs": p.Width, "minimumLatencyObservations": p.Minimum, "minimumP99Observations": p.P99}, "windowMs minimumLatencyObservations minimumP99Observations")
}
func completionMetric(p arrivalPolicy, values []float64) json.RawMessage {
	q := p.metric(values)
	return orderedObjectJSON(evidenceObject{
		"count": q.Count, "sampleEligible": q.Count >= p.Minimum, "p99SampleEligible": q.Count >= p.P99, "status": q.SampleStatus, "p99Status": q.P99Status,
		"p50": q.P50, "p95": q.P95, "p99": q.P99, "observedNearestRank": q.Observed,
	}, "count sampleEligible p99SampleEligible status p99Status p50 p95 p99 observedNearestRank")
}

func (p *completionPhase) report(policy arrivalPolicy, saved *tracePhase, dest *graphState) error {
	var totals completionCounts
	var windows []json.RawMessage
	var drain json.RawMessage
	backlog := 0
	for i, b := range p.windows {
		c := b.counts
		totals.accumulate(c)
		start, end := float64(i)*p.width, min(float64(i+1)*p.width, p.duration)
		kind := "measurement"
		if i == len(p.windows)-1 {
			kind = "drain"
			start = p.duration
			end = math.Max(p.duration, saved.elapsed)
		}
		next := backlog + c.Sent - c.Finished
		if next < 0 || c.Observed != c.Sent+c.NotSent || c.Finished != c.Correct+c.Errors || c.Finished != c.Complete+c.Incomplete {
			return errors.New("HTTP_COMPLETION_WINDOWS: window count/backlog conservation failed")
		}
		observed := end <= saved.elapsed
		var rate any
		if observed && end > start {
			rate = float64(c.Correct) / ((end - start) / 1000)
		}
		metrics := orderedObjectJSON(evidenceObject{
			"correctResponseMs": completionMetric(policy, b.correct), "correctEndToEndMs": completionMetric(policy, b.endToEnd),
			"allCompleteResponseMs": completionMetric(policy, b.complete), "failedDurationMs": completionMetric(policy, b.failed),
		}, "correctResponseMs correctEndToEndMs allCompleteResponseMs failedDurationMs")
		doc := orderedObjectJSON(evidenceObject{
			"kind": kind, "startMs": start, "endMs": end, "rightInclusive": end >= p.duration, "counts": c, "finishedOutcomes": b.finished, "notSentOutcomes": b.notSent,
			"metrics": metrics, "backlogStart": backlog, "backlogEnd": next, "fullyObserved": observed, "correctCompletedPerSecond": rate,
		}, "kind startMs endMs rightInclusive counts finishedOutcomes notSentOutcomes metrics backlogStart backlogEnd fullyObserved correctCompletedPerSecond")
		if kind == "drain" {
			drain = doc
		} else {
			windows = append(windows, doc)
		}
		backlog = next
	}
	if backlog != 0 {
		return errors.New("HTTP_COMPLETION_WINDOWS: unfinished requests after drain")
	}
	correct := totals.Correct - p.windows[len(p.windows)-1].counts.Correct
	if !saved.Contiguous || totals.Scheduled != saved.Scheduled || totals.Observed != totals.Scheduled || totals.Sent != saved.Sent || totals.NotSent != saved.Dropped || totals.Finished != saved.Completed ||
		totals.Correct != saved.Correct || totals.Errors != saved.Failed || totals.LateSent+totals.LateNotSent != saved.Late || correct != saved.SuccessInWindow {
		return errors.New("HTTP_COMPLETION_WINDOWS: completion summary differs from original analyzer accounting")
	}
	dest.set("durationMs", p.duration)
	dest.set("elapsedWithDrainMs", saved.elapsed)
	dest.set("phaseEndedEarly", saved.elapsed < p.duration)
	dest.set("policy", completionPolicy(policy))
	dest.set("totals", totals)
	dest.set("windows", windows)
	dest.set("drain", drain)
	dest.set("correctInMeasurement", correct)
	dest.set("correctCompletedInWindowPerSecond", float64(correct)/(p.duration/1000))
	return nil
}
