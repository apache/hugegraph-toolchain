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
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

type throughputStageRequest struct {
	Base, Case                                                             json.RawMessage
	Stage, Endpoint, Directory                                             string
	Window                                                                 stageWindow
	Rate                                                                   int
	SuiteSize                                                              int
	MaxRequestsPerPhase, MaxTraceBytes, MaxTotalTraceBytes, UsedTraceBytes int64
}

type throughputStageEntry struct {
	Label       string   `json:"label"`
	ProfileFile string   `json:"profileFile"`
	CaseIDs     []string `json:"caseIds"`
	Loads       []any    `json:"loads"`
	Stage       string   `json:"stage"`
	Status      string   `json:"status"`
}

type throughputStageReply struct {
	Entry throughputStageEntry `json:"entry"`
	// A source-specific schema or FS diagnostic can finish publishing this
	// exact candidate. A successful publication never returns a candidate.
	Candidate json.RawMessage `json:"candidate,omitempty"`
	File      *artifactFault  `json:"file,omitempty"`
}

// Keep load field order stable in state.json as well as in each frozen profile.
type closedStageLoad struct {
	ID          string `json:"id"`
	Model       string `json:"model"`
	Concurrency int    `json:"concurrency"`
}
type openStageLoad struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Rate     int    `json:"ratePerSecond"`
	InFlight int    `json:"maxInFlight"`
	Delay    int    `json:"maxStartDelayMs"`
}

func calibrationPool(c *graphState, endpoint, id string) error {
	var requests []json.RawMessage
	if err := json.Unmarshal(c.get("requestPool"), &requests); err != nil {
		return err
	}
	for i, raw := range requests {
		request, err := readGraphState(raw)
		if err != nil {
			return err
		}
		request.set("url", endpoint+"/"+id+"/"+strconv.Itoa(i))
		requests[i] = request.wire()
	}
	c.set("requestPool", requests)
	return nil
}

func (r throughputStageRequest) profile() (throughputStageReply, error) {
	var reply throughputStageReply
	limit := min(r.MaxTraceBytes, r.MaxTotalTraceBytes-r.UsedTraceBytes)
	if limit < 4096 {
		return reply, invalidConfig("THROUGHPUT_TRACE_BUDGET", "Whole-run trace budget exhausted; completed evidence retained")
	}
	base, err := readGraphState(r.Base)
	if err != nil {
		return reply, err
	}
	c, err := readGraphState(r.Case)
	if err != nil {
		return reply, err
	}
	var id, endpoint string
	if json.Unmarshal(c.get("id"), &id) != nil || !referenceParameterID.MatchString(id) || json.Unmarshal(base.get("endpoint"), &endpoint) != nil {
		return reply, errors.New("Invalid throughput stage input")
	}
	graph := base.get("graph") != nil
	window := r.Window
	var loads []any
	var prefix string
	switch r.Stage {
	case "calibration":
		prefix = "cal-"
		window = stageWindow{WarmupMs: 10000, DurationMs: 30000, Repeats: 1}
		loads = []any{openStageLoad{"probe", "open", r.Rate, 64, 50}}
		if graph && r.Endpoint != endpoint {
			if err := calibrationPool(c, r.Endpoint, id); err != nil {
				return reply, err
			}
		}
		endpoint = r.Endpoint
	case "exploration", "confirmation":
		prefix = "explore-"
		if r.Stage == "confirmation" {
			prefix = "confirm-"
		}
		loads = make([]any, 0, len(window.Concurrency))
		for _, n := range window.Concurrency {
			loads = append(loads, closedStageLoad{"c" + strconv.Itoa(n), "closed", n})
		}
	default:
		return reply, fmt.Errorf("Unknown throughput stage: %s", r.Stage)
	}
	label := prefix + id
	reply.Entry = throughputStageEntry{Label: label, ProfileFile: filepath.Join(r.Directory, label+".json"), CaseIDs: []string{id}, Loads: loads, Stage: r.Stage, Status: "preparing"}
	base.set("name", label)
	base.set("endpoint", endpoint)
	base.set("serviceChecks", true)
	if !graph {
		binding, err := readGraphState(base.get("benchmark"))
		if err != nil {
			return reply, err
		}
		if raw := binding.get("traversalSource"); raw != nil {
			var source string
			if json.Unmarshal(raw, &source) != nil || !validHTTPSource(source) {
				return reply, errors.New("Invalid HTTP traversal source")
			}
			body, err := httpCaseBody(c.get("body"), source)
			if err != nil {
				return reply, err
			}
			c.set("body", body)
		}
		coverage := "subset"
		if r.SuiteSize == 1 {
			coverage = "full"
		}
		binding.set("caseIds", reply.Entry.CaseIDs)
		binding.set("coverage", coverage)
		binding.set("purpose", "functional")
		base.set("benchmark", binding.wire())
	} else if base.get("benchmark") != nil {
		// A graph stage omits an inherited HTTP suite binding.
		base.remove("benchmark")
	}
	base.set("cases", []json.RawMessage{c.wire()})
	base.set("loads", reply.Entry.Loads)
	base.set("warmupMs", window.WarmupMs)
	base.set("durationMs", window.DurationMs)
	base.set("repeats", window.Repeats)
	base.set("maxRequestsPerPhase", r.MaxRequestsPerPhase)
	base.set("maxTraceBytes", limit)
	reply.Candidate = base.wire()
	return reply, nil
}

func prepareThroughputStage(contracts map[string]json.RawMessage, r throughputStageRequest) (throughputStageReply, error) {
	reply, err := r.profile()
	if err != nil {
		return reply, err
	}
	var v struct{ SchemaVersion int }
	if err := json.Unmarshal(reply.Candidate, &v); err != nil {
		return reply, err
	}
	schema := "http-profile"
	if v.SchemaVersion == 2 {
		schema = "http-go-profile"
	}
	if escapedSurrogate.Match(reply.Candidate) {
		return reply, nil
	}
	wire, err := normalizeConfig(contracts, schema, reply.Candidate)
	if errors.Is(err, errProtocolCompatibility) {
		return reply, nil
	}
	if err != nil {
		return reply, err
	}
	var config httpConfig
	if err = json.Unmarshal(wire, &config); err != nil {
		return reply, err
	}
	if err = config.validateBase(wire, false); errors.Is(err, errProtocolCompatibility) {
		return reply, nil
	}
	if err != nil {
		return reply, err
	}
	if err = publishNewHTTPConfig(reply.Entry.ProfileFile, wire); err != nil {
		if errors.Is(err, os.ErrExist) {
			reply.File = artifactIO("open", reply.Entry.ProfileFile, err)
			reply.Candidate = nil
			return reply, nil
		}
		// The destination was not published; the SDK preserves its original
		// exclusive-write diagnostics on filesystems that cannot hard link.
		return reply, nil
	}
	reply.Candidate = nil
	return reply, nil
}

func throughputStageCommand(dist string) int {
	var r throughputStageRequest
	if err := json.NewDecoder(os.Stdin).Decode(&r); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	reply, err := prepareThroughputStage(installedConfigContracts(dist), r)
	if err != nil {
		var p *configProblem
		if errors.As(err, &p) {
			return detailedCommandError(p.Code, p.Message, p.ExitCode, false, p.Details)
		}
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err = enc.Encode(reply); err != nil {
		return 6
	}
	return 0
}
