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
	"testing"
)

func TestArrivalWindowsDistinguishArrivalFromDrainCompletion(t *testing.T) {
	saved := &tracePhase{name: "measurement", duration: 200, elapsed: 240, Scheduled: 4, Sent: 3, Completed: 3, Correct: 2, Failed: 1, Dropped: 1, Late: 1}
	p := newArrivalPhase(saved, 100)
	for _, row := range []traceSample{
		{"sentMs": 0.0, "scheduledMs": 0.0, "endMs": 100.0, "completeResponse": true, "validationMs": 1.0, "outcome": "ok"},
		{"sentMs": 100.0, "scheduledMs": 99.0, "endMs": 207.0, "completeResponse": true, "validationMs": 1.0, "outcome": "ok"},
		{"sentMs": nil, "observedMs": 199.0, "outcome": "scheduler-late", "late": true},
		{"sentMs": 200.0, "scheduledMs": 199.0, "endMs": 220.0, "completeResponse": false, "outcome": "timeout"},
	} {
		saved.Counts.add(row["outcome"].(string))
		p.add(row)
	}
	policy := arrivalPolicy{100, 100, 1000}
	raw, err := p.report(policy, saved)
	if err != nil || !json.Valid(raw) {
		t.Fatalf("report: %s %v", raw, err)
	}
	first, second, drain := p.windows[0], p.windows[1], p.drain
	if first.counts.Sent != 1 || first.completion.TerminalOutside != 0 || first.completion.ValidationOutside != 1 || second.counts.Dropped != 1 || second.completion.TerminalInDrain != 1 || second.completion.ValidationInDrain != 1 || drain.counts.Errors != 1 || drain.failed[0] != 20 {
		t.Fatalf("cohort accounting: %s", raw)
	}
	saved.Counts.add("ok")
	if _, err = p.report(policy, saved); err == nil {
		t.Fatal("expected outcome conservation failure")
	}
	v := make([]float64, 1000)
	for i := range v {
		v[i] = float64(i + 1)
	}
	a, b, c := policy.metric(v[:99]), policy.metric(v[:100]), policy.metric(v)
	if a.P50 != nil || *a.Observed.P95 != 95 || *b.P50 != 50 || *b.P95 != 95 || b.P99 != nil || *c.P99 != 990 {
		t.Fatalf("rank thresholds: %+v %+v %+v", a, b, c)
	}
}
