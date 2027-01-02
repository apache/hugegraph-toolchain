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
	"os"
	"slices"
)

var graphQueryCases = []string{"point", "neighbors", "common", "shortest", "gremlin-neighbors"}

type graphQueryProfileRequest struct {
	Profile json.RawMessage
	Policy  struct {
		Policy, CaseID   string
		RequestTimeoutMs json.RawMessage
	}
	MaxTraceBytes json.RawMessage
}

type graphQueryProfileReply struct {
	Handled bool            `json:"handled"`
	Digest  string          `json:"digest,omitempty"`
	Profile json.RawMessage `json:"profile,omitempty"`
	Error   *configProblem  `json:"error,omitempty"`
}

// Match the original binding digest, including every parameter, semantic
// answer and array position. Defer keys requiring JS locale collation.
func graphQueryProfile(dist, action string, req graphQueryProfileRequest) graphQueryProfileReply {
	var p struct {
		Graph map[string]any
		Cases []any
	}
	var reply graphQueryProfileReply
	if escapedSurrogate.Match(req.Profile) || json.Unmarshal(req.Profile, &p) != nil {
		return reply
	}
	mismatch := graphQueryProfileReply{Handled: true, Error: &configProblem{
		Code: "GRAPH_BUNDLE", Message: "Frozen five-case graph bundle changed; prepare a new profile from its independent reference", ExitCode: 2,
	}}
	if p.Graph == nil {
		return mismatch
	}
	bound, _ := p.Graph["bundleSha256"].(string)
	delete(p.Graph, "bundleSha256")
	content := map[string]any{"binding": p.Graph, "cases": p.Cases}
	if !plainConfig(content) {
		return reply
	}
	digest, err := valueDigest(content)
	if err != nil {
		return reply
	}
	if action != "bind" && action != "initialize" && action != "verify" {
		return reply
	}
	if (action != "bind" && bound != digest) || len(p.Cases) != len(graphQueryCases) {
		return mismatch
	}
	for i, c := range p.Cases {
		item, ok := c.(map[string]any)
		if !ok || item["id"] != graphQueryCases[i] || !jsTruthy(item["requestPool"]) {
			return mismatch
		}
	}
	if action == "bind" || action == "verify" {
		return graphQueryProfileReply{Handled: true, Digest: digest}
	}
	profile, err := readGraphState(req.Profile)
	if err != nil {
		return reply
	}
	name := "initialize-graph-cases"
	if req.Policy.Policy == "graph-gremlin-once-v1" {
		name = "initialize-gremlin-neighbors"
		var cases []json.RawMessage
		if json.Unmarshal(profile.get("cases"), &cases) != nil {
			return reply
		}
		index := slices.Index(graphQueryCases, req.Policy.CaseID)
		if index < 0 {
			return reply
		}
		profile.set("cases", cases[index:index+1])
	}
	profile.set("name", name)
	profile.set("loads", []closedStageLoad{{"probe-one", "closed", 1}})
	profile.set("requestTimeoutMs", req.Policy.RequestTimeoutMs)
	profile.set("warmupMs", 0)
	profile.set("durationMs", 1000)
	profile.set("repeats", 1)
	profile.set("maxRequestsPerPhase", 1)
	profile.set("maxTraceBytes", req.MaxTraceBytes)
	wire, err := normalizeConfig(installedConfigContracts(dist), "http-go-profile", profile.wire())
	if err != nil {
		return reply
	}
	return graphQueryProfileReply{Handled: true, Profile: wire}
}

func graphQueryProfileCommand(dist, action string) int {
	var req graphQueryProfileRequest
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if enc.Encode(graphQueryProfile(dist, action, req)) != nil {
		return 6
	}
	return 0
}
