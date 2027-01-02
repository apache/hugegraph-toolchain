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
	"reflect"
	"testing"
)

func TestSharedPeakSelection(t *testing.T) {
	for _, track := range []string{"http", "graph"} {
		s := scheduleRequest{Track: track, PlateauGain: 0.05}
		s.ConfirmNeighbors = true
		points := []point{{Concurrency: 1, Goodput: 95, Eligible: true}, {Concurrency: 2, Goodput: 100, Eligible: true}, {Concurrency: 4, Goodput: 140}}
		pick := selectPoints(points, s)
		if !reflect.DeepEqual(pick.Confirmation, []int{2, 1}) || !pick.PlateauObserved {
			t.Fatal(track, pick)
		}
		s.Legacy = true
		if legacy := selectPoints(points, s); !reflect.DeepEqual(legacy.Confirmation, []int{1, 2}) {
			t.Fatal(track, legacy)
		}
		s.Legacy = false
		s.ConfirmNeighbors = false
		points[0].Goodput = 100
		if pick := selectPoints(points, s); !reflect.DeepEqual(pick.Confirmation, []int{1}) {
			t.Fatal(track, pick)
		}
		points[0].Risks = []string{"warmup:driver-pressure-observed"}
		if pick := selectPoints(points, s); !reflect.DeepEqual(pick.Confirmation, []int{2}) {
			t.Fatal(track, pick)
		}
	}
}

func TestExplorationAllowsOnlyAttributableRejections(t *testing.T) {
	for _, tc := range []struct {
		code, outcome   string
		correct, failed int64
		allow           bool
	}{
		{"503", "http-status", 73, 1, true}, // one rejection in the 1 MiB observation
		{"429", "http-status", 49, 1, true},
		{"503", "http-status", 48, 1, false},
		{"500", "http-status", 99, 1, false},
		{"503", "wrong-answer", 99, 1, false},
		{"503", "timeout", 99, 1, false},
		{"200", "wrong-answer", 99, 1, false},
	} {
		r := throughputObservation{Concurrency: 2, Goodput: 200, Correct: tc.correct, Failed: tc.failed, Issues: []string{"measurement:request-errors-or-wrong-answers"}}
		if r.point(true).Eligible {
			t.Fatal("missing failure attribution")
		}
		p := phaseSignals{Name: "measurement", Sent: tc.correct + tc.failed, Correct: tc.correct, Failed: tc.failed,
			Outcomes: map[string]int64{tc.outcome: tc.failed}, StatusCounts: map[string]int64{tc.code: tc.failed}}
		r.Diagnostics.Phases = []phaseSignals{p}
		if r.point(true).Eligible != tc.allow || r.point(false).Eligible || r.health().Eligible {
			t.Fatal(tc, r.point(true))
		}
		r.Dropped = 1
		if r.point(true).Eligible {
			t.Fatal("dropped measurement")
		}
	}
}

func TestExplorationWarningsNeverQualifyConfirmation(t *testing.T) {
	r := throughputObservation{Correct: 9, Goodput: 10, DurationMs: 1000, Issues: []string{"warmup:driver-pressure-observed"}}
	if !r.point(true).Eligible || r.point(false).Eligible {
		t.Fatal("warmup pressure")
	}
	r.Issues = []string{"warmup:request-errors-or-wrong-answers"}
	r.Diagnostics.Phases = []phaseSignals{{Name: "warmup", Sent: 1, Failed: 1, Outcomes: map[string]int64{"wrong-answer": 1}}}
	if r.point(true).Eligible {
		t.Fatal("warmup answer mismatch")
	}
	r.Issues = []string{"measurement:driver-pressure-observed"}
	p := &r.Diagnostics.Phases[0]
	p.Name = "measurement"
	us, cpu, rss, limit := 10000.0, 0.75, 100.0, 1048576.0
	s := &p.ResourceSignals
	s.ThrottledUsec, s.CpuFractionOfDeclaredQuota, s.MaxRssKiB, s.DeclaredMaxRssBytes = &us, &cpu, &rss, &limit
	if !r.point(true).Eligible || r.point(false).Eligible {
		t.Fatal("1% throttle")
	}
	for _, v := range []*float64{&cpu, &rss, &us} {
		saved := *v
		*v *= 20
		if r.point(true).Eligible {
			t.Fatal("heavy pressure")
		}
		*v = saved
	}
	p.Late = 1
	if r.point(true).Eligible {
		t.Fatal("late launch")
	}
}

func TestOnlyRetestedLoadsDeterminePeakAndRecommendation(t *testing.T) {
	s := scheduleRequest{PlateauGain: 0.05}
	s.ConfirmNeighbors = true
	s.ConfirmRepeats = 3
	in := pointAnalysisInput{Points: []point{
		{Concurrency: 1, Goodput: 95, Eligible: true},
		{Concurrency: 2, Goodput: 100, Eligible: true},
		{Concurrency: 4, Goodput: 90, Eligible: true},
	}, Settings: s}
	for _, sample := range []struct {
		c int
		r []float64
	}{
		{1, []float64{95, 80, 110}}, {2, []float64{105, 99, 100}}, {4, []float64{500, 500, 500}},
	} {
		for _, value := range sample.r {
			in.Rows = append(in.Rows, throughputObservation{Stage: "confirmation", Concurrency: sample.c, Goodput: value, Correct: 10})
		}
	}
	r := assessPoints(in)
	if len(r.Confirmed) != 2 || *r.Highest != 100 || *r.PeakConcurrency != 2 || *r.RecommendedConcurrency != 1 || *r.RecommendedGoodput != 95 {
		t.Fatal(r)
	}
	in.Settings.PlateauGain = 0.04
	in.Points = in.Points[:2]
	r = assessPoints(in)
	if *r.RecommendedConcurrency != 2 || *r.PeakConcurrency != 2 {
		t.Fatal(r)
	}
	in.Rows[3].Issues = []string{"warmup:driver-pressure-observed"}
	r = assessPoints(in)
	if len(r.Confirmed) != 1 || *r.PeakConcurrency != 1 || *r.Highest != 95 {
		t.Fatal(r)
	}
	in.Rows[0].Failed = 1
	r = assessPoints(in)
	if len(r.Confirmed) != 0 || r.Highest != nil || r.PeakConcurrency != nil || r.RecommendedConcurrency != nil || r.RecommendedGoodput != nil {
		t.Fatal(r)
	}
}

func TestConditionalRetestsNeverCountAsConfirmed(t *testing.T) {
	s := scheduleRequest{PlateauGain: 0.05}
	s.ConfirmRepeats = 2
	s.ConfirmWarmupMs = 500
	for _, tc := range []struct {
		phase   string
		us      float64
		failed  int64
		partial bool
		want    string
	}{
		{"measurement", 10000, 0, false, "conditional"},
		{"warmup", 5000, 0, false, "conditional"},
		{"warmup", 5001, 0, false, "unusable"},
		{"measurement", 10001, 0, false, "unusable"},
		{"measurement", 1, 1, false, "unusable"},
		{"measurement", 1, 0, true, "unusable"},
		{"measurement", 0, 0, false, "confirmed"},
	} {
		row := throughputObservation{Stage: "confirmation", DurationMs: 1000, Concurrency: 4, Goodput: 10, Correct: 10}
		other := row
		other.Failed = tc.failed
		if tc.us > 0 {
			row.Issues = []string{tc.phase + ":driver-pressure-observed"}
			phase := phaseSignals{Name: tc.phase, Sent: 10, Correct: 10}
			cpu, rss, limit := 0.5, 100.0, 1048576.0
			r := &phase.ResourceSignals
			r.ThrottledUsec, r.CpuFractionOfDeclaredQuota, r.MaxRssKiB, r.DeclaredMaxRssBytes = &tc.us, &cpu, &rss, &limit
			row.Diagnostics.Phases = []phaseSignals{phase}
		}
		in := pointAnalysisInput{Rows: []throughputObservation{row, other}, Points: []point{{Concurrency: 4, Eligible: true, Goodput: 10}}, Settings: s}
		a := assessPoints(in)
		describeRetests(in.Rows, a, s, tc.partial)
		if a.Health[0].RetestStatus != tc.want || a.Health[1].RetestStatus != tc.want {
			t.Fatal(tc, a.Health)
		}
		if tc.want != "confirmed" && (a.Highest != nil || a.RecommendedConcurrency != nil || len(a.Confirmed) > 0) {
			t.Fatal(tc, a)
		}
	}
}
