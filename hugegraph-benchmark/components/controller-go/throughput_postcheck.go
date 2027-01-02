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
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"time"
)

type stageCheck struct {
	Phase, Status string
	Passed        bool
}

// Only a rejected final case probe can be isolated. Missing files, cancelled
// tasks, preflight errors and incomplete measurement windows still stop the run.
func (e stageAcknowledgement) failedPostcheck(status string, planned int) bool {
	var execution struct {
		State, Reason             string
		PlannedRuns, VerifiedRuns int
	}
	checks := e.ServiceChecks
	return status == "failed" && planned > 0 && json.Unmarshal(e.Execution, &execution) == nil &&
		execution.State == "partial" && execution.Reason == "Error: "+serviceProbeFailure &&
		execution.PlannedRuns == planned && execution.VerifiedRuns == planned &&
		len(checks) == 2 && checks[0].Phase == "preflight" && checks[0].Passed &&
		checks[1].Phase == "postcheck" && !checks[1].Passed && checks[1].Status == "incomplete-or-failed"
}

type recoveryCheck struct {
	Passed bool   `json:"passed"`
	Status int    `json:"httpStatus,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// The scalar is independent of all graph data. Use only the frozen endpoint
// and credentials, never a URL from a failed response or a redirect.
func checkAfterPostcheck(ctx context.Context, profile json.RawMessage) recoveryCheck {
	var p struct {
		Endpoint, AuthorizationEnv string
		RequestTimeoutMs           int
		Benchmark                  *configBinding
		Graph                      json.RawMessage
		Cases                      []struct {
			ID          string
			RequestPool []struct {
				Body struct{ Aliases struct{ G string } }
			}
		}
	}
	fail := recoveryCheck{Reason: "invalid-profile"}
	if json.Unmarshal(profile, &p) != nil || p.RequestTimeoutMs <= 0 {
		return fail
	}
	alias := ""
	if p.Benchmark != nil {
		alias = p.Benchmark.TraversalSource
	}
	if len(p.Graph) > 0 {
		p.Endpoint += "/gremlin"
		for _, c := range p.Cases {
			if c.ID == "gremlin-neighbors" && len(c.RequestPool) > 0 {
				alias = c.RequestPool[0].Body.Aliases.G
			}
		}
		if alias == "" {
			return fail
		}
	}
	body := map[string]any{"gremlin": "1 + 1", "language": "gremlin-groovy"}
	if alias != "" {
		body["aliases"] = map[string]string{"g": alias}
	}
	raw, _ := json.Marshal(body)
	ctx, stop := context.WithTimeout(ctx, time.Duration(min(p.RequestTimeoutMs, 2000))*time.Millisecond)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(raw))
	if err != nil || req.URL.User != nil {
		return fail
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	if p.AuthorizationEnv != "" {
		auth := os.Getenv(p.AuthorizationEnv)
		if auth == "" {
			return recoveryCheck{Reason: "missing-authorization"}
		}
		req.Header.Set("Authorization", auth)
	}
	client, err := (graphHTTPSettings{Origin: p.Endpoint}).client()
	if err != nil {
		return recoveryCheck{Reason: "transport-configuration"}
	}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return recoveryCheck{Reason: "request-failed"}
	}
	defer resp.Body.Close()
	result := recoveryCheck{Status: resp.StatusCode, Reason: "unexpected-response"}
	if resp.StatusCode != http.StatusOK {
		return result
	}
	var reply struct {
		Status struct{ Code *int }
		Result struct{ Data []int }
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err == nil && len(data) <= 4096 && json.Unmarshal(data, &reply) == nil &&
		(reply.Status.Code == nil || *reply.Status.Code == 200) && len(reply.Result.Data) == 1 && reply.Result.Data[0] == 2 {
		result.Passed, result.Reason = true, ""
	}
	return result
}

func (p *throughputProgress) isolatePostcheck(work context.Context, profile json.RawMessage, id string) (bool, error) {
	if work.Err() != nil || (!p.workDeadline.IsZero() && !time.Now().Before(p.workDeadline)) {
		return false, nil
	}
	if !p.workDeadline.IsZero() {
		var cancel context.CancelFunc
		work, cancel = context.WithDeadline(work, p.workDeadline)
		defer cancel()
	}
	index := len(p.stages) - 1
	stage, err := readGraphState(p.stages[index])
	if err != nil {
		return false, err
	}
	result := checkAfterPostcheck(work, profile)
	stage.set("recoveryCheck", result)
	p.stages[index] = stage.wire()
	p.doc.set("stages", p.stages)
	if !result.Passed || work.Err() != nil {
		return false, p.persist()
	}
	return true, p.apply(progressEvent{Action: "case-finished", CaseID: id, PostcheckFailed: true})
}
