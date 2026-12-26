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
	"path/filepath"
	"strconv"
	"time"
)

// Use the policy and graph binding already frozen in the attempt. The SDK
// supplies its normalized profile only when source-specific values require it.
func (p *throughputProgress) prepareInitialization(ctx context.Context, base json.RawMessage, event progressEvent) (progressReply, error) {
	if p.finalized || p.initialization != nil || p.waitingForInitProfile != (len(event.SourceProfile) != 0) {
		return progressReply{}, errors.New("Cannot prepare another graph initialization")
	}
	policy := p.doc.get("targetInitialization")
	var trace struct{ MaxTraceBytes int64 }
	if err := json.Unmarshal(policy, &trace); err != nil {
		return progressReply{}, err
	}
	profile := event.SourceProfile
	if !p.waitingForInitProfile {
		if err := p.apply(progressEvent{Action: "init-budget", Cancelled: event.Cancelled}); err != nil {
			return progressReply{}, err
		}
		p.initClock = time.Now()
		req := graphQueryProfileRequest{Profile: base, MaxTraceBytes: json.RawMessage(strconv.FormatInt(trace.MaxTraceBytes, 10))}
		if err := json.Unmarshal(policy, &req.Policy); err != nil {
			return progressReply{}, err
		}
		compiled := graphQueryProfile(p.dist, "initialize", req)
		if compiled.Error != nil {
			return progressReply{}, compiled.Error
		}
		if !compiled.Handled {
			p.waitingForInitProfile = true
			return progressReply{NeedsSource: true}, nil
		}
		profile = compiled.Profile
	}
	path := filepath.Join(p.directory, "initialization.json")
	digest, err := publishHTTPReceipt(ctx, path, profile)
	if err != nil {
		return progressReply{}, err
	}
	if err = p.apply(progressEvent{Action: "init-preparing", RawDirectory: filepath.Join(p.directory, "initialization", "evidence"), ProfileSHA256: digest, TraceBytes: trace.MaxTraceBytes}); err != nil {
		return progressReply{}, err
	}
	p.initProfile = profile
	p.waitingForInitProfile = false
	return progressReply{Used: p.used}, nil
}

// Freeze the probe in place, with the trace allowance already reserved by the
// live attempt. A declined snapshot is still unreserved. A finishTask reply is
// different: its directory exists and only the final task needs SDK handling.
func (p *throughputProgress) freezeInitialization(ctx context.Context, node string) (progressReply, error) {
	if p.finalized || len(p.initProfile) == 0 || p.initialization == nil || string(p.initialization.get("status")) != `"preparing"` {
		return progressReply{}, errors.New("No prepared graph initialization to freeze")
	}
	declined := progressReply{Preparation: &httpPrepareReply{}}
	var config httpConfig
	if escapedSurrogate.Match(p.initProfile) || json.Unmarshal(p.initProfile, &config) != nil {
		return declined, nil
	}
	if err := config.validateGoBudget(p.initProfile); errors.Is(err, errProtocolCompatibility) {
		return declined, nil
	} else if err != nil {
		return progressReply{}, err
	}
	var policy struct{ BudgetMs int }
	if err := json.Unmarshal(p.doc.get("targetInitialization"), &policy); err != nil {
		return progressReply{}, err
	}
	req := httpPrepareRequest{
		Profile:   p.initProfile,
		File:      filepath.Join(p.directory, "initialization.json"),
		Directory: filepath.Join(p.directory, "initialization", "evidence"),
		Node:      node, InPlace: true, InspectGo: true,
		ProbeTraceBytes: &p.reserved, TimeoutMs: policy.BudgetMs, TerminateGraceMs: 5000,
	}
	snapshot := prepareHTTPSnapshot(ctx, p.dist, req, nil)
	return progressReply{Preparation: &snapshot}, nil
}

// A live read can use the already bound profile when the plan on disk is
// still the one the attempt published. Other inputs use the offline reader,
// which checks the supplied plan and preserves its original diagnostics.
func (p *throughputProgress) verifyInitialization(ctx context.Context) (progressReply, error) {
	if p.initialization == nil || len(p.initProfile) == 0 || string(p.initialization.get("status")) != `"running"` {
		return progressReply{}, errors.New("No running graph initialization to verify")
	}
	budget, err := p.timeBudget("reader", false, time.Now())
	if err != nil {
		return progressReply{}, err
	}
	ctx, stop := context.WithTimeout(ctx, time.Duration(budget.Limits.TimeoutMs)*time.Millisecond)
	defer stop()
	plan, ok := readProtocolMetadata(filepath.Join(p.directory, "plan.json"), 8<<20)
	if !ok || string(p.doc.get("planSha256")) != fmt.Sprintf(`"%x"`, sha256.Sum256(plan)) {
		return progressReply{}, nil
	}
	receipt := graphProbeReceipt(ctx, filepath.Join(p.directory, "initialization", "evidence"), p.initProfile, p.doc.get("targetInitialization"))
	return progressReply{VerifiedInitialization: receipt}, nil
}

// Keep the ordinary frozen initialization plan in the owner process. A source
// adapter may finish a declined snapshot, but may never dispatch a second probe.
func (p *throughputProgress) executeInitialization(ctx, work context.Context, root string, event progressEvent, effect throughputEffect) (progressReply, error) {
	if p.initExecutionClaimed || !filepath.IsAbs(root) {
		return progressReply{}, errors.New("Cannot execute another graph initialization")
	}
	p.initExecutionClaimed = true
	prepared, err := p.freezeInitialization(ctx, event.Node)
	if err != nil {
		return progressReply{}, err
	}
	snapshot := prepared.Preparation
	var plan json.RawMessage
	if snapshot.Handled && snapshot.Data != nil && snapshot.Task == nil && len(snapshot.Data.Frozen) > 0 {
		plan = snapshot.Data.Frozen
	} else {
		ack, err := effect(stageEffect{Action: "prepare-initialization", Preparation: snapshot})
		if err != nil || ack.Failed {
			return progressReply{}, err
		}
		plan = ack.Frozen
	}
	var policy struct{ BudgetMs int64 }
	if err := json.Unmarshal(p.doc.get("targetInitialization"), &policy); err != nil {
		return progressReply{}, err
	}
	admission, err := p.timeBudget("init-submit", event.Cancelled || work.Err() != nil, time.Now())
	if err != nil {
		return progressReply{}, err
	}
	task, err := submitWindowedTask(work, p.dist, root, plan, policy.BudgetMs, p.workDeadline, true)
	if err != nil {
		return progressReply{}, commandFault(err)
	}
	var child struct{ TaskID string }
	if json.Unmarshal(task, &child) != nil || child.TaskID == "" {
		return progressReply{}, errors.New("Missing initialization child task identity")
	}
	p.taskRoot, p.ownedTask = root, child.TaskID
	if err = p.apply(progressEvent{Action: "init-started", TaskID: child.TaskID}); err != nil {
		return progressReply{}, err
	}
	status, err := followThroughputChild(ctx, root, child.TaskID, p.workDeadline, false, work.Done())
	if err != nil {
		return progressReply{}, err
	}
	if status == "" {
		ack, err := effect(stageEffect{Action: "follow", TaskID: child.TaskID, Limits: admission.Limits})
		if err != nil || ack.Failed {
			return progressReply{}, err
		}
		status = ack.Status
	}
	p.ownedTask = ""
	if status != "completed" {
		return progressReply{}, invalidConfig("GRAPH_INITIALIZATION_FAILED", "Initialization task "+status+"; raw evidence retained")
	}
	result, err := p.verifyInitialization(ctx)
	if err != nil || len(result.VerifiedInitialization) > 0 {
		return result, err
	}
	budget, err := p.timeBudget("reader", false, time.Now())
	if err != nil {
		return progressReply{}, err
	}
	ack, err := effect(stageEffect{Action: "verify-initialization", Directory: p.directory, Limits: budget.Limits})
	if err != nil || ack.Failed {
		return progressReply{}, err
	}
	if len(ack.Verified) == 0 {
		return progressReply{}, errors.New("Missing initialization verification")
	}
	return progressReply{VerifiedInitialization: ack.Verified}, nil
}
