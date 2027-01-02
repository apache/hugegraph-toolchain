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
	"fmt"
	"io"
	"math"
	"path/filepath"
	"reflect"
)

type graphFirstCall struct {
	ID             string          `json:"caseId"`
	ParameterIndex int             `json:"parameterIndex"`
	ResponseMs     float64         `json:"responseMs"`
	PhaseElapsedMs float64         `json:"phaseElapsedMs"`
	Started        json.RawMessage `json:"startedAt"`
	Finished       json.RawMessage `json:"finishedAt"`
}

// The snapshot resolver can rewrite attachment paths. All other profile
// fields, including the graph binding and every parameter, must agree.
func sameProbeProfile(snapshot, expected map[string]any) bool {
	a, okA := snapshot["target"].(map[string]any)
	b, okB := expected["target"].(map[string]any)
	if !okA || !okB {
		return false
	}
	if files, ok := a["evidenceFiles"]; ok {
		b["evidenceFiles"] = files
	} else {
		delete(b, "evidenceFiles")
	}
	return reflect.DeepEqual(snapshot, expected)
}

// Standalone initialization has a probe manifest instead of a run inventory.
// Supply its declared members to the regular evidence reader. That reader
// hashes the actual bytes of each member used to accept the probe.
func verifiedGraphProbe(ctx context.Context, root string, expected json.RawMessage) (*rawProbeResult, string) {
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, ""
	}
	profile, ok := readProtocolMetadata(filepath.Join(physical, "profile.json"), 4<<20)
	var actual, verified map[string]any
	if !ok || json.Unmarshal(profile, &actual) != nil || json.Unmarshal(expected, &verified) != nil || !sameProbeProfile(actual, verified) || signedZero(actual) {
		return nil, ""
	}
	cases, _ := actual["cases"].([]any)
	if len(cases) != 1 && len(cases) != len(graphQueryCases) {
		return nil, ""
	}
	checks := make([][]string, len(cases))
	for i, c := range cases {
		item, _ := c.(map[string]any)
		if pool, _ := item["requestPool"].([]any); len(pool) == 0 {
			return nil, ""
		}
		checks[i] = []string{}
	}
	raw, ok := readProtocolMetadata(filepath.Join(physical, "preflight", "result.json"), 8<<20)
	var probe struct {
		Files []struct {
			Path, SHA256 string
			Bytes        int64
		}
	}
	if !ok || json.Unmarshal(raw, &probe) != nil || len(probe.Files) > 7*len(cases) {
		return nil, ""
	}
	members := map[string]rawFileFact{"preflight/result.json": {fmt.Sprintf("%x", sha256.Sum256(raw)), int64(len(raw))}}
	for _, f := range probe.Files {
		if !probeFile.MatchString(f.Path) || !digestPattern.MatchString(f.SHA256) || f.Bytes < 1 || f.Bytes > 4<<20 {
			return nil, ""
		}
		members["preflight/"+f.Path] = rawFileFact{f.SHA256, f.Bytes}
	}
	reader := runEvidenceReader{root: physical, profile: actual, inventory: &rawInventoryReply{members: members}}
	wire, _ := json.Marshal(checks)
	proof := reader.probe(ctx, "preflight", wire)
	if proof.Data == nil {
		return nil, ""
	}
	return proof.Data, fmt.Sprintf("%x", sha256.Sum256(profile))
}

func graphProbeReceipt(ctx context.Context, root string, expected, policy json.RawMessage) json.RawMessage {
	proof, profileSHA := verifiedGraphProbe(ctx, root, expected)
	if proof == nil {
		return nil
	}
	doc, err := readGraphState(policy)
	if err != nil {
		return nil
	}
	doc.set("status", "completed")
	doc.set("evidenceVerified", true)
	calls := make([]graphFirstCall, 0, len(proof.Cases))
	var sum float64
	for _, c := range proof.Cases {
		if math.IsNaN(c.phaseElapsedMs) || math.IsInf(c.phaseElapsedMs, 0) {
			return nil
		}
		calls = append(calls, graphFirstCall{ID: c.CaseID, ResponseMs: c.responseMs, PhaseElapsedMs: c.phaseElapsedMs, Started: c.Started, Finished: c.Finished})
		sum += c.responseMs
	}
	if math.IsInf(sum, 0) {
		return nil
	}
	scope := "One checked response per case, sequentially in one task without retries; per-case first-call costs excluded from measured throughput/latency windows"
	switch string(doc.get("policy")) {
	case `"graph-gremlin-once-v1"`:
		if len(calls) != 1 {
			return nil
		}
		scope = "One initialization response, checked against the independent reference; cost excluded from measured throughput/latency windows"
		doc.set("responseMs", calls[0].ResponseMs)
		doc.set("phaseElapsedMs", calls[0].PhaseElapsedMs)
	case `"graph-cases-once-v1"`:
		if len(calls) != len(graphQueryCases) {
			return nil
		}
		doc.set("cases", calls)
		doc.set("requestElapsedMs", sum)
	default:
		return nil
	}
	doc.set("startedAt", calls[0].Started)
	doc.set("finishedAt", calls[len(calls)-1].Finished)
	doc.set("rawProfileSha256", profileSHA)
	doc.set("traceBytes", proof.TraceBytes)
	doc.set("scope", scope)
	doc.set("performanceAccepted", false)
	return doc.wire()
}

func graphProbeReceiptProtocol(root string, input io.Reader, output io.Writer) error {
	var req struct{ Profile, Policy json.RawMessage }
	if err := json.NewDecoder(input).Decode(&req); err != nil {
		return err
	}
	enc := json.NewEncoder(output)
	enc.SetEscapeHTML(false)
	return enc.Encode(graphProbeReceipt(context.Background(), root, req.Profile, req.Policy))
}
