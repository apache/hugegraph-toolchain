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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOnlyAnIsolatedPostcheckCanContinue(t *testing.T) {
	e := stageAcknowledgement{Execution: json.RawMessage(`{"state":"partial","plannedRuns":3,"verifiedRuns":3,"reason":"Error: HTTP service probe failed; inspect partial probe evidence"}`),
		ServiceChecks: []stageCheck{{Phase: "preflight", Passed: true}, {Phase: "postcheck", Status: "incomplete-or-failed"}}}
	if !e.failedPostcheck("failed", 3) || e.failedPostcheck("cancelled", 3) || e.failedPostcheck("failed", 4) {
		t.Fatal(e)
	}
	e.ServiceChecks[0].Passed = false
	if e.failedPostcheck("failed", 3) {
		t.Fatal("preflight")
	}
	e.ServiceChecks[0].Passed = true
	e.ServiceChecks[1].Status = "not-completed"
	if e.failedPostcheck("failed", 3) {
		t.Fatal("no postcheck receipt")
	}
	e.ServiceChecks[1].Status = "incomplete-or-failed"
	e.Execution = json.RawMessage(`{"state":"partial","plannedRuns":3,"verifiedRuns":3,"reason":"Error: HTTP workflow cancelled"}`)
	if e.failedPostcheck("failed", 3) {
		t.Fatal("cancelled")
	}
}

func TestPostcheckHealthBoundedAndIndependent(t *testing.T) {
	const valid = `{"status":{"code":200},"result":{"data":[2]}}`
	t.Setenv("HGBENCH_CHECK_AUTH", "Bearer fixture")
	for _, tc := range []struct {
		id          string
		code        int
		body        string
		graph, pass bool
	}{
		{"HTTP", 200, valid, false, true},
		{"graph", 200, valid, true, true},
		{"bad answer", 200, `{"result":{"data":[42]}}`, false, false},
		{"redirect", 307, valid, true, false},
		{"server", 500, valid, true, false},
		{"large", 200, valid + strings.Repeat(" ", 4097), true, false},
		{"Gremlin", 200, `{"status":{"code":500},"result":{"data":[2]}}`, true, false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			var sent atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				var q struct {
					Gremlin string
					Aliases map[string]string
				}
				if r.Method != "POST" || r.URL.Path != "/test/gremlin" || r.Header.Get("Authorization") != "Bearer fixture" ||
					json.NewDecoder(r.Body).Decode(&q) != nil || q.Gremlin != "1 + 1" || q.Aliases["g"] != "__g_DEFAULT-hg" {
					t.Error("unexpected health request", q)
				}
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(tc.code)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			profile := map[string]any{"endpoint": srv.URL + "/test/gremlin", "authorizationEnv": "HGBENCH_CHECK_AUTH", "requestTimeoutMs": 1000}
			if tc.graph {
				profile["graph"] = struct{}{}
				profile["endpoint"] = srv.URL + "/test"
				profile["cases"] = json.RawMessage(`[{"id":"gremlin-neighbors","requestPool":[{"body":{"aliases":{"g":"__g_DEFAULT-hg"}}}]}]`)
			} else {
				profile["benchmark"] = map[string]string{"traversalSource": "__g_DEFAULT-hg"}
			}
			raw, _ := json.Marshal(profile)
			p := throughputProgress{directory: t.TempDir(), doc: newGraphState(), stages: []json.RawMessage{json.RawMessage(`{"label":"confirm-shortest","status":"failed"}`)},
				pending: []pendingThroughputCase{{"shortest", "exploration-and-confirmation"}, {"next", "exploration-and-confirmation"}}}
			p.workDeadline = time.Now().Add(-time.Second)
			ok, err := p.isolatePostcheck(context.Background(), raw, "shortest")
			if ok || err != nil || sent.Load() != 0 {
				t.Fatal("expired budget")
			}
			p.workDeadline = time.Now().Add(time.Minute)
			ok, err = p.isolatePostcheck(context.Background(), raw, "shortest")
			if err != nil || ok != tc.pass || sent.Load() != 1 || len(p.pending) != 2 || strings.Contains(string(p.doc.wire()), "Bearer fixture") {
				t.Fatal(ok, err, sent.Load(), p.pending)
			}
			if ok && (p.pending[0].CaseID != "next" || p.pending[1].Stage != "postcheck") {
				t.Fatal(p.pending)
			}
			if err := p.apply(progressEvent{Action: "finished", ElapsedMs: json.RawMessage("1")}); err != nil || string(p.doc.get("status")) != "\"partial\"" {
				t.Fatal(err, string(p.doc.wire()))
			}
		})
	}
}
