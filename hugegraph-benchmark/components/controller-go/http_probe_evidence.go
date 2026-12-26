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
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

type rawProbeObservation struct {
	responseMs, phaseElapsedMs float64
	CaseID                     string          `json:"caseId"`
	Wire                       float64         `json:"wireBodyBytes"`
	Decoded                    float64         `json:"decodedBodyBytes"`
	Encoding                   string          `json:"responseEncoding"`
	Started                    json.RawMessage `json:"startedAt,omitempty"`
	Finished                   json.RawMessage `json:"finishedAt,omitempty"`
}
type rawProbeResult struct {
	Phase      string                `json:"phase"`
	Passed     bool                  `json:"passed"`
	Cases      []rawProbeObservation `json:"cases"`
	TraceBytes int64                 `json:"traceBytes"`
}
type rawProbeReply struct {
	Code    string          `json:"code,omitempty"`
	Handled bool            `json:"handled"`
	Problem string          `json:"problem,omitempty"`
	Data    *rawProbeResult `json:"data,omitempty"`
}

func probeReply(err error) rawProbeReply {
	if errors.Is(err, errProtocolCompatibility) {
		return rawProbeReply{}
	}
	var code directClockFault
	errors.As(err, &code)
	return rawProbeReply{Handled: true, Problem: err.Error(), Code: string(code)}
}
func probeProblem(s string) rawProbeReply { return rawProbeReply{Handled: true, Problem: s} }

var probeFile = regexp.MustCompile(`^p[0-9]{4}\.(?:json|ndjson|request\.json|json\.identity/(?:ready|finished)(?:-release)?\.json)$`)

func (r *runEvidenceReader) probe(ctx context.Context, phase string, checksJSON json.RawMessage) rawProbeReply {
	if phase != "preflight" && phase != "postcheck" {
		return rawProbeReply{}
	}
	if err := r.loadProfile(ctx); err != nil {
		return probeReply(err)
	}
	p := r.profile
	exec := evidenceChild(p, "executor")
	goHTTP := p["schemaVersion"] == 2.0 && exec["engine"] == "go-http-v1"
	if (!goHTTP && p["schemaVersion"] != 1.0) || goHTTP && jsTruthy(p["clockReference"]) {
		return rawProbeReply{}
	}
	probeCap := int64(65536)
	if jsTruthy(p["clockReference"]) {
		spec := evidenceChild(evidenceChild(p, "clockReference"), "spec")
		if !withinInt(spec["maxRawBytes"], 16384, 262144) {
			return rawProbeReply{}
		}
		probeCap = 4*int64(evidenceNumber(spec, "maxRawBytes")) + 131072
	}
	cases, ok := p["cases"].([]any)
	var checks [][]string
	if !ok || json.Unmarshal(checksJSON, &checks) != nil || len(checks) != len(cases) {
		return rawProbeReply{}
	}
	_, result, err := r.object(ctx, phase+"/result.json", 8<<20)
	if err != nil {
		return probeReply(err)
	}
	observed, ok := result["cases"].([]any)
	files, okFiles := result["files"].([]any)
	if !ok || !okFiles {
		return rawProbeReply{}
	}
	gated := goHTTP && exec["hostIdentityGate"] == true
	perCase := 2
	expected := map[string]any{"schemaVersion": 1.0, "kind": "http-service-probe", "phase": phase}
	if goHTTP {
		perCase = 3
		expected["schemaVersion"] = 2.0
		expected["engine"] = "go-http-v1"
	}
	if gated {
		perCase = 7
	}
	if !evidenceFields(result, expected) ||
		!jsTruthy(result["passed"]) || len(observed) != len(cases) || len(files) != len(cases)*perCase {
		return probeProblem("Missing or failed HTTP service probe")
	}
	seen := map[string]bool{}
	for _, v := range files {
		f, ok := v.(map[string]any)
		if !ok {
			return rawProbeReply{}
		}
		name, ok := f["path"].(string)
		if !ok {
			return rawProbeReply{}
		}
		limit := float64(65536)
		if strings.HasSuffix(name, ".json") {
			limit = float64(probeCap)
		}
		if strings.HasSuffix(name, ".request.json") && jsTruthy(p["graph"]) {
			limit = 4194304
		}
		if !probeFile.MatchString(name) || (!goHTTP && strings.Count(name, ".") != 1) || (!gated && strings.Contains(name, ".json.identity/")) || seen[name] || !withinInt(f["bytes"], 1, limit) {
			return probeProblem("Invalid probe file inventory")
		}
		seen[name] = true
		fact, found := r.inventory.members[phase+"/"+name]
		if !found || f["bytes"] != float64(fact.Bytes) || f["sha256"] != fact.SHA256 {
			return probeProblem("Probe evidence mismatch")
		}
	}
	proof := rawProbeResult{Phase: phase, Passed: true, Cases: []rawProbeObservation{}}
	timingProblem := ""
	for i, v := range cases {
		c, ok := v.(map[string]any)
		if !ok {
			return rawProbeReply{}
		}
		id := fmt.Sprintf("p%04d", i+1)
		base := phase + "/" + id
		if !reflect.DeepEqual(observed[i], map[string]any{"id": id, "caseId": c["id"], "ok": true}) || !seen[id+".json"] || !seen[id+".ndjson"] {
			return probeProblem("Probe case identity differs")
		}
		var check runEvidenceReply
		var run map[string]any
		if goHTTP {
			check = r.run(ctx, base+".json")
			if check.Problem != "" {
				return probeProblem(check.Problem)
			}
			if !check.GoClock {
				return rawProbeReply{}
			}
			if check.ClockProblem != "" {
				return probeProblem("HTTP_GO: " + check.ClockProblem)
			}
			if gated {
				for _, part := range []string{"ready", "ready-release", "finished", "finished-release"} {
					if !seen[id+".json.identity/"+part+".json"] {
						return probeProblem("Missing identity gate evidence")
					}
				}
				if !check.HostGate {
					return rawProbeReply{}
				}
				if check.GateProblem != "" {
					return probeProblem("HTTP_GO: " + check.GateProblem)
				}
			}
			run = check.value
		} else {
			_, nodeRun, _, err := r.readNodeClock(ctx, base+".json", probeCap)
			if err != nil {
				return probeReply(err)
			}
			run = nodeRun
		}
		raw, sample, err := r.object(ctx, base+".ndjson", 65536)
		if err != nil {
			return probeReply(err)
		}
		proof.TraceBytes += int64(len(raw))
		if goHTTP {
			if !check.GoWriter {
				return rawProbeReply{}
			}
			if check.WriterProblem != "" {
				return probeProblem("HTTP_GO: " + check.WriterProblem)
			}
			_, req, err := r.object(ctx, base+".request.json", 4<<20)
			if err != nil {
				return probeReply(err)
			}
			expected := map[string]any{"schemaVersion": 2.0, "profile": p, "case": c, "load": map[string]any{"id": "probe-one", "model": "closed", "concurrency": 1.0}, "id": id, "repeat": 0.0, "probePhase": phase, "remainingTraceBytes": req["remainingTraceBytes"]}
			if !reflect.DeepEqual(req, expected) || !withinInt(req["remainingTraceBytes"], evidenceNumber(run, "traceBytes"), evidenceNumber(p, "maxTraceBytes")) {
				return probeProblem("Go probe frozen request differs")
			}
		} else if err := verifyNodeWriter(run, int64(len(raw))); err != nil {
			return probeReply(err)
		}
		if bytes.Contains(bytes.TrimRight(raw, " \r\n\t"), []byte{'\n'}) {
			return probeProblem("Probe must contain exactly one response")
		}
		phases, ok := run["phases"].([]any)
		if !ok || len(phases) == 0 {
			return rawProbeReply{}
		}
		stage, ok := phases[0].(map[string]any)
		if !ok {
			return rawProbeReply{}
		}
		if stage["counts"] == nil {
			return rawProbeReply{}
		}
		if len(phases) != 1 || !evidenceFields(run, map[string]any{"kind": "http-functional-probe", "caseId": c["id"], "id": id, "traceBytes": float64(len(raw))}) ||
			!evidenceFields(stage, map[string]any{"name": phase, "counts": map[string]any{"ok": 1.0}, "scheduled": 1.0, "sent": 1.0, "completed": 1.0, "dropped": 0.0, "failed": 0.0}) ||
			jsTruthy(stage["cancelled"]) || jsTruthy(stage["budgetExhausted"]) {
			return probeProblem("Probe answer/accounting evidence differs")
		}
		valid, compatible := validProbeSample(sample, p, c, phase, checks[i])
		if !compatible {
			return rawProbeReply{}
		}
		if !valid {
			return probeProblem("Probe answer/accounting evidence differs")
		}
		caseID, ok := c["id"].(string)
		if !ok {
			return rawProbeReply{}
		}
		obs := rawProbeObservation{CaseID: caseID, Wire: evidenceNumber(sample, "bytes"), Decoded: evidenceNumber(sample, "decodedBytes"), Encoding: sample["responseEncoding"].(string)}
		obs.responseMs = evidenceNumber(sample, "endMs") - evidenceNumber(sample, "sentMs")
		obs.phaseElapsedMs = evidenceNumber(stage, "elapsedMs")
		for key, slot := range map[string]*json.RawMessage{"startedAt": &obs.Started, "finishedAt": &obs.Finished} {
			val, exists := run[key]
			if !exists {
				if goHTTP {
					return rawProbeReply{}
				}
				continue
			}
			if _, ok := val.(string); !ok && val != nil {
				return rawProbeReply{}
			}
			*slot, _ = jsJSON(val)
		}
		proof.Cases = append(proof.Cases, obs)
		// The source reader checks every receipt before checking any timeline.
		// Preserve that error order when more than one item is damaged.
		if timingProblem == "" {
			timingProblem = probeTimeline(sample, stage, p)
		}
	}
	if result["traceBytes"] != float64(proof.TraceBytes) {
		return probeProblem("Probe trace budget accounting differs")
	}
	if timingProblem != "" {
		return probeProblem(timingProblem)
	}
	return rawProbeReply{Handled: true, Data: &proof}
}

func validProbeSample(s, p, c map[string]any, phase string, checks []string) (valid, compatible bool) {
	status := c["expectedStatus"]
	pool, graph := c["requestPool"].([]any)
	answer := matchingTraceDigests(s["checkDigests"], checks)
	if graph {
		if len(pool) == 0 {
			return false, false
		}
		param, ok := pool[0].(map[string]any)
		if !ok {
			return false, false
		}
		rule, ok := newTraceRule(evidenceChild(param, "rule"))
		if !ok {
			return false, false
		}
		if code := param["expectedStatus"]; code != nil {
			status = code
		}
		answer = s["parameterIndex"] == 0.0 && matchingTraceDigests(s["checkDigests"], nil) && rule.accepts(s["graphValue"])
	} else if jsTruthy(c["requestPool"]) {
		return false, false
	}
	if _, odd := s["bodySha256"].([]any); odd {
		return false, false
	}
	sent, end := evidenceNumber(s, "sentMs"), evidenceNumber(s, "endMs")
	cap := evidenceNumber(p, "maxResponseBytes")
	fields := map[string]any{"sequence": 0.0, "phase": phase, "outcome": "ok", "status": status, "scheduledMs": 0.0}
	if p["schemaVersion"] == 2.0 {
		fields["schemaVersion"] = 2.0
		fields["engine"] = "go-http-v1"
	}
	valid = evidenceFields(s, fields) &&
		jsTruthy(s["completeResponse"]) && (s["responseEncoding"] == "identity" || p["responseEncoding"] == "gzip" && s["responseEncoding"] == "gzip") &&
		sent >= 0 && end >= sent && withinInt(s["bytes"], 1, cap) && withinInt(s["decodedBytes"], 1, cap) && matchesString(digestPattern, s["bodySha256"]) && answer
	return valid, true
}

func probeTimeline(s, stage, p map[string]any) string {
	if !reflect.DeepEqual(stage["durationMs"], p["requestTimeoutMs"]) {
		return "Probe duration differs from profile"
	}
	elapsed := evidenceNumber(stage, "elapsedMs")
	if !(elapsed >= 0) {
		return "Invalid actual phase duration"
	}
	late, ok := s["late"].(bool)
	if !ok {
		return "Invalid lateness evidence"
	}
	sent, end, socket := evidenceNumber(s, "sentMs"), evidenceNumber(s, "endMs"), evidenceNumber(s, "socketMs")
	if late || end > elapsed || !(evidenceNull(s, "socketMs") || socket >= sent && socket <= end) {
		return "Sent sample timeline differs from actual phase"
	}
	validation := evidenceNumber(s, "validationMs")
	if !(validation >= 0 && end+validation <= elapsed+1e-6) {
		return "Response validation extends beyond actual phase"
	}
	return ""
}
