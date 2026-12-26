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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureTrace(t *testing.T) (*rawTraceReader, traceSample) {
	t.Helper()
	var plan traceRequest
	if err := json.Unmarshal([]byte(`{"durationMs":100,"expectedStatus":200,"maxRequestsPerPhase":1000,"maxResponseBytes":1024,"encoding":"identity","load":{"model":"closed"},"checks":[],"phases":[{"name":"measurement","elapsedMs":120}]}`), &plan); err != nil {
		t.Fatal(err)
	}
	plan.SHA256 = strings.Repeat("0", 64)
	r, ok := newRawTraceReader(plan, "r0001")
	if !ok {
		t.Fatal("declined fixture")
	}
	s := traceSample{"phase": "measurement", "sequence": 0.0, "scheduledMs": 2.0, "sentMs": 3.0, "endMs": 20.0, "socketMs": nil, "decodeMs": nil, "validationMs": 1.0, "completeResponse": true, "outcome": "ok", "late": false, "status": 200.0, "bytes": 10.0, "decodedBytes": 12.0, "responseEncoding": "identity", "bodySha256": plan.SHA256, "checkDigests": []any{}}
	return r, s
}

func TestHTTPTraceReducesVerifiedLinesAndPinsReadBytes(t *testing.T) {
	r, s := fixtureTrace(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, "traces"), 0700); err != nil {
		t.Fatal(err)
	}
	marshal := func() string {
		b, e := json.Marshal(s)
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	first := marshal()
	s["sequence"] = 1.0
	s["endMs"] = 105.0
	last := marshal()
	s["sequence"] = 2.0
	s["outcome"] = "timeout"
	s["status"] = nil
	s["completeResponse"] = false
	s["endMs"] = 108.0
	timeout := marshal()
	raw := []byte(last + "\r" + first + "\r\n" + timeout)
	r.plan.Bytes = int64(len(raw))
	r.plan.SHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	path := filepath.Join(root, "traces/r0001.ndjson")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = r.scan(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	p := r.phases["measurement"]
	if !p.Contiguous || p.Scheduled != 3 || p.Correct != 2 || p.Failed != 1 || p.SuccessInWindow != 1 || p.Bytes != 30 || p.DecodedBytes != 24 {
		t.Fatalf("invalid accounting: %+v", p)
	}
	q, _ := p.CorrectResponse.MarshalJSON()
	if string(q) != `{"count":2,"p50":17,"p95":102,"p99":102,"max":102}` {
		t.Fatal(string(q))
	}
	if len(p.Examples) != 1 || p.Examples[0].Sequence != 2 {
		t.Fatal(p.Examples)
	}
	r, _ = fixtureTrace(t)
	r.plan.Bytes = int64(len(raw))
	if err = r.scan(context.Background(), root); err == nil || err.Error() != "Evidence hash mismatch: traces/r0001.ndjson" {
		t.Fatal("changed trace:", err)
	}
}

func TestHTTPTraceRejectsResealedInvalidSamples(t *testing.T) {
	for _, tc := range []struct {
		key     string
		value   any
		problem string
	}{
		{"sequence", -1.0, "Invalid sample identity"}, {"scheduledMs", 100.0, "Scheduled time is outside phase"},
		{"bytes", "10", "Invalid response evidence"}, {"late", 1.0, "Invalid lateness evidence"},
		{"sentMs", 0.0, "Sent sample timeline differs from actual phase"}, {"validationMs", 101.0, "Response validation extends beyond actual phase"},
		{"decodeMs", 2.0, "Invalid decoding duration"}, {"decodedBytes", 1025.0, "Invalid decoded response size"},
		{"unexpected", nil, ""}, {"responseEncoding", "gzip", "Invalid successful response encoding"},
		{"checkDigests", nil, "Successful sample lacks matching answer digests"}, {"outcome", "scheduler-late", "Invalid sent/completed timeline"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			r, s := fixtureTrace(t)
			s[tc.key] = tc.value
			err := r.observe(s)
			if tc.problem == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || err.Error() != tc.problem {
				t.Fatal(err)
			}
		})
	}
	r, s := fixtureTrace(t)
	if err := r.observe(s); err != nil {
		t.Fatal(err)
	}
	if err := r.observe(s); err == nil || err.Error() != "Duplicate sample or unknown outcome" {
		t.Fatal(err)
	}
}

func TestHTTPTraceIndependentGraphProjections(t *testing.T) {
	for _, tc := range []struct {
		rule      string
		good, bad any
	}{
		{`{"kind":"vertex","id":"9007199254740993","label":"person","absent":false}`, map[string]any{"id": "9007199254740993", "label": "person", "properties": map[string]any{}}, map[string]any{"id": 9007199254740992.0, "label": "person"}},
		{`{"kind":"vertex","id":"missing","label":"person","absent":true}`, map[string]any{"exception": "org.example.NotFoundException", "message": "Vertex missing"}, map[string]any{"exception": "NotFoundException", "message": "Edge missing"}},
		{`{"kind":"id-set","pointer":"/ids","count":2,"allowed":["A","B","C"]}`, []any{"C", "A"}, []any{"A", "A"}},
		{`{"kind":"shortest-path","pointer":"/path","source":"A","target":"C","distance":2,"edges":[["A","B"],["B","C"]]}`, []any{"A", "B", "C"}, []any{"A", "D", "C"}},
		{`{"kind":"shortest-path","pointer":"/path","source":"A","target":"C","distance":-1,"edges":[]}`, []any{}, nil},
	} {
		var raw map[string]any
		if err := json.Unmarshal([]byte(tc.rule), &raw); err != nil {
			t.Fatal(err)
		}
		rule, ok := newTraceRule(raw)
		if !ok || !rule.accepts(tc.good) || rule.accepts(tc.bad) {
			t.Fatal(tc.rule)
		}
	}
}

func TestHTTPTraceOpenArrivalsAndCancellation(t *testing.T) {
	r, s := fixtureTrace(t)
	rate := 50.
	r.plan.Load.Model = "open"
	r.plan.Load.RatePerSecond = &rate
	r.maxDelay = 2
	s["scheduledMs"] = 0.
	s["sentMs"] = nil
	s["endMs"] = nil
	s["observedMs"] = 110.
	s["completeResponse"] = false
	s["outcome"] = "scheduler-late"
	s["late"] = true
	if err := r.observe(s); err != nil {
		t.Fatal(err)
	}
	s["sequence"] = 1.
	s["scheduledMs"] = 20.
	s["observedMs"] = 1.
	s["outcome"] = "cancelled-before-send"
	s["late"] = false
	if err := r.observe(s); err != nil {
		t.Fatal(err)
	}
	p := r.phases["measurement"]
	if p.Dropped != 2 || p.Scheduling.PhaseBoundary != 1 || p.Scheduling.MaxStartDelay != 1 || p.Late != 1 || len(p.SchedulerDelay) != 0 {
		t.Fatal(p)
	}
	r, s = fixtureTrace(t)
	s["bodySha256"] = []any{r.plan.SHA256}
	if err := r.observe(s); !errors.Is(err, errProtocolCompatibility) {
		t.Fatal("lost v1 coercion", err)
	}
}

func TestCompactTraceMatchesGeneralValidation(t *testing.T) {
	r, _ := fixtureTrace(t)
	plan := r.plan
	plan.Go = true
	wire := `{"schemaVersion":2,"engine":"go-http-v1","phase":"measurement","sequence":0,"scheduledMs":0,"sentMs":0.1,"socketMs":null,"endMs":2,"validationMs":0.2,"decodeMs":null,"decodedBytes":12,"responseEncoding":"identity","bytes":12,"status":200,"bodySha256":"` + plan.SHA256 + `","checkDigests":[],"completeResponse":true,"reusedSocket":false,"late":false,"outcome":"ok"}`
	compact := newCompactHTTPRecord(plan)
	for _, tc := range []struct {
		old, new   string
		recognized bool
	}{
		{"measurement", "measurement", true}, {"measurement", "warmup", true},
		{`"socketMs":null`, `"socketMs":0.3`, true}, {`"decodeMs":null`, `"decodeMs":0.01`, true},
		{`"status":200`, `"status":201`, true}, {`"late":false`, `"late":true`, true},
		{`"sequence":0`, `"sequence":0.5`, true}, {`"sentMs":0.1`, `"sentMs":-0`, false},
		{`"sentMs":0.1`, `"sentMs":1e-1`, false}, {`"sentMs":0.1`, `"sentMs":01`, false},
		{`"sentMs":0.1`, `"sentMs":1.`, false}, {`"sentMs":0.1`, `"sentMs":NaN`, false},
		{`"status":200`, `"Status":200`, false}, {`"status":200`, `"status":200,"status":201`, false},
		{`"checkDigests":[]`, `"checkDigests":[null]`, false}, {`"checkDigests":[]`, `"checkDigests":null`, false},
		{`"outcome":"ok"`, `"outcome":"wrong-answer"`, false}, {plan.SHA256, strings.Repeat("X", 64), false},
		{`"sequence":0`, `"newField":{"sequence":0},"sequence":0`, false},
		{`,"engine"`, `, "engine"`, false}, {`"outcome":"ok"}`, `"outcome":"ok"}{}`, false},
	} {
		line := []byte(strings.Replace(wire, tc.old, tc.new, 1))
		if compact.read(line) != tc.recognized {
			t.Fatalf("unexpected path for %s -> %s", tc.old, tc.new)
		}
		if !tc.recognized {
			continue
		}
		var ref traceSample
		if err := json.Unmarshal(line, &ref); err != nil {
			t.Fatal(err)
		}
		a, _ := newRawTraceReader(plan, "r0001")
		b, _ := newRawTraceReader(plan, "r0001")
		x, y := a.observe(compact.sample), b.observe(ref)
		if fmt.Sprint(x) != fmt.Sprint(y) {
			t.Fatal(tc, x, y)
		}
		actual, _ := json.Marshal(a.phases)
		expected, _ := json.Marshal(b.phases)
		if string(actual) != string(expected) {
			t.Fatal(tc, "phase statistics changed")
		}
	}
}
