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
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

var errFactsDisconnected = errors.New("Throughput facts process disconnected")

type throughputFacts struct {
	nativeDist    string
	pendingBind   map[string]any
	send          func(any) error
	read          func(any) error
	node          string
	startup       time.Duration
	childReleased bool
	failed        error
}

func (p *throughputFacts) fact(step, value any) (err error) {
	defer func() {
		if errors.Is(err, io.EOF) || errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed) {
			err = errFactsDisconnected
		}
	}()
	// Only a legacy input needs the source adapter. Bind it once, after
	// planning but before its first effect, even if the attempt is partial.
	if p.pendingBind != nil {
		bind := p.pendingBind
		p.pendingBind = nil
		if _, err := exchangeWorkflowFact(p.send, p.read, bind, &struct{}{}); err != nil {
			return err
		}
	}
	reply, err := exchangeWorkflowFact(p.send, p.read, step, value)
	if reply != nil {
		p.childReleased = reply.ChildReleased
	}
	return err
}

func (p *throughputFacts) effect(step stageEffect) (stageAcknowledgement, error) {
	var ack stageAcknowledgement
	if p.nativeDist != "" {
		if result, ok, err := nativeThroughputRead(p.nativeDist, step); ok {
			return result, err
		}
	}
	if err := p.fact(step, &ack); err != nil {
		if step.Action == "publish-report" && errors.Is(err, errFactsDisconnected) {
			reason := "Error: " + err.Error()
			ack.ReportFailure = &reason
			return ack, nil
		}
		p.failed = err
		ack.Failed = true
		var source *workflowSourceFault
		if !errors.As(err, &source) {
			return ack, err
		}
	}
	return ack, nil
}

func (p *throughputFacts) outcome(reply progressReply, err error) error {
	if p.failed != nil {
		err = p.failed
		p.failed = nil
		return err
	}
	if err != nil {
		var source *workflowSourceFault
		if errors.As(err, &source) {
			return source
		}
		reply = progressError(err)
	}
	if issue := reply.Issue; issue != nil {
		return &workflowFault{Code: issue.Code, Message: issue.Message, ExitCode: issue.ExitCode, Retryable: reply.Retryable, Details: issue.Details}
	}
	if reply.File == nil && !reply.Aborted && reply.ProviderFailure == "" && (reply.CompletedStage == nil || !reply.CompletedStage.Partial) {
		return nil
	}
	if p.nativeDist != "" {
		switch {
		case reply.ProviderFailure != "":
			return errors.New(reply.ProviderFailure)
		case reply.Aborted:
			return &workflowFault{Code: "THROUGHPUT_CANCELLED", Message: "Stopped before submission", ExitCode: 2}
		case reply.File != nil:
			return errors.New(loaderFileDiagnostic(reply.File))
		case reply.CompletedStage != nil:
			var e struct{ Reason *string }
			_ = json.Unmarshal(reply.CompletedStage.Execution, &e)
			reason := "Child did not complete; its full planned denominator and raw evidence are retained"
			if e.Reason != nil {
				reason = *e.Reason
			}
			return &workflowFault{Code: "THROUGHPUT_CHILD_PARTIAL", Message: limitedMessage(reply.CompletedStage.Label+": "+reason, 1000), ExitCode: 2}
		}
	}
	return p.fact(map[string]any{"action": "diagnose", "reply": reply}, &struct{}{})
}

func (w throughputWorkload) runBound(work context.Context, dist string, peer *throughputFacts, started time.Time) (json.RawMessage, error) {
	plan, err := w.compile(dist, func(step planSourceStep, dest any) error { return peer.fact(step, dest) })
	if err != nil {
		var path *os.PathError
		if errors.As(err, &path) {
			err = peer.fact(map[string]any{"action": "file-error", "fault": artifactIO(path.Op, path.Path, path.Err)}, &struct{}{})
		}
		return nil, err
	}
	path, ok := w.Options["out"].(string)
	if !ok {
		if err := peer.fact(planSourceStep{Action: "output-directory"}, &path); err != nil {
			return nil, err
		}
	}
	dir, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if w.Options["dryRun"] == true {
		preview, err := readGraphState(plan.Preview)
		if err != nil {
			return nil, err
		}
		preview.set("written", false)
		preview.set("dispatched", false)
		return preview.wire(), nil
	}
	var cases []json.RawMessage
	if plan.Input.Suite != nil {
		for _, c := range plan.Input.Suite.Cases {
			raw, err := jsJSON(c)
			if err != nil {
				return nil, err
			}
			cases = append(cases, raw)
		}
	} else {
		var graph struct{ Cases []json.RawMessage }
		if err := json.Unmarshal(plan.Input.Base, &graph); err != nil {
			return nil, err
		}
		cases = graph.Cases
	}
	bind := map[string]any{"action": "bind", "profile": plan.Input.Base, "preview": plan.Preview}
	var profile measurementProfile
	if json.Unmarshal(plan.Input.Base, &profile) == nil && profile.goRunner() && (runtime.GOOS == "darwin" || runtime.GOOS == "linux") {
		warnTimeNamespace()
		peer.nativeDist, peer.pendingBind = dist, bind
	} else if err := peer.fact(bind, &struct{}{}); err != nil {
		return nil, err
	}
	// Preserve the original budget origin: startup of the facts process was
	// outside the measured planning/attempt time before on-demand startup.
	started = started.Add(peer.startup)
	ms := started.UnixMilli()
	req := throughputAttemptRequest{
		Preview: plan.Preview, Profile: plan.Input.Base, Directory: dir,
		InputSHA256: plan.Input.InputSHA256, TaskRoot: w.Root, SuiteSize: len(cases),
		ControllerSubmissions: runtime.GOOS == "darwin" || runtime.GOOS == "linux", StartedAtMs: &ms,
		Calibration: &attemptCalibration{plan.Identity, plan.Representatives},
	}
	state, err := req.start()
	if err != nil {
		return nil, peer.outcome(progressReply{}, err)
	}
	p, err := req.progress(dist, state, work)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	defer p.stopProvider()
	defer p.stopOwnedTask(ctx)
	runErr := p.measureBound(ctx, work, req, cases, peer)
	if err := peer.release(); err != nil {
		if !errors.Is(err, errFactsDisconnected) {
			return nil, err
		}
		if runErr == nil {
			runErr = err
		}
	}
	finish := progressEvent{Action: "finish-run"}
	if runErr != nil {
		finish.Failure, err = jsJSON(runFailure(runErr))
		if err != nil {
			return nil, err
		}
	}
	finish.ElapsedMs, err = jsJSON(float64(time.Since(started)) / float64(time.Millisecond))
	if err != nil {
		return nil, err
	}
	if err := p.finish(ctx, finish, peer.effect); err != nil {
		return nil, peer.outcome(progressReply{}, err)
	}
	return p.result()
}

func (p *throughputFacts) release() error {
	if p.pendingBind != nil {
		return nil
	}
	return p.fact(map[string]string{"action": "release"}, &struct{}{})
}

type attemptFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func runFailure(err error) attemptFailure {
	var source *workflowSourceFault
	if errors.As(err, &source) {
		return attemptFailure{source.RunCode, source.Text}
	}
	var fault *workflowFault
	if errors.As(err, &fault) {
		return attemptFailure{fault.Code, "Error: " + fault.Message}
	}
	return attemptFailure{"INTERNAL_ERROR", "Error: " + err.Error()}
}

func (p *throughputProgress) measureBound(ctx, work context.Context, req throughputAttemptRequest, cases []json.RawMessage, peer *throughputFacts) error {
	event := progressEvent{Node: peer.node, Cases: cases, Cancelled: work.Err() != nil}
	if err := peer.outcome(p.runCalibration(ctx, work, req.TaskRoot, req.Profile, event, peer.effect)); err != nil {
		return err
	}
	if string(p.doc.get("calibrationOnly")) == "true" {
		return nil
	}
	if policy := p.doc.get("targetInitialization"); len(policy) > 0 && string(policy) != "null" {
		event.Cancelled = work.Err() != nil
		prepared, err := p.prepareInitialization(ctx, req.Profile, event)
		if err := peer.outcome(prepared, err); err != nil {
			return err
		}
		if prepared.NeedsSource {
			var supplied stageAcknowledgement
			if err := peer.fact(stageEffect{Action: "initialization-profile"}, &supplied); err != nil {
				return err
			}
			event.SourceProfile = supplied.Value
			if err := peer.outcome(p.prepareInitialization(ctx, req.Profile, event)); err != nil {
				return err
			}
		}
		reply, err := p.executeInitialization(ctx, work, req.TaskRoot, event, peer.effect)
		err = peer.outcome(reply, err)
		finished := progressEvent{Action: "init-finished", ChildReleased: peer.childReleased, Verified: reply.VerifiedInitialization}
		if err != nil {
			finished.Reason, _ = jsJSON(runFailure(err).Message)
		}
		if checkpoint := p.apply(finished); checkpoint != nil {
			return peer.outcome(progressReply{}, checkpoint)
		}
		if err != nil {
			return err
		}
	}
	byID := make(map[string]json.RawMessage, len(cases))
	for _, c := range cases {
		var item struct{ ID string }
		if err := json.Unmarshal(c, &item); err != nil {
			return err
		}
		byID[item.ID] = c
	}
	var ids []string
	if err := json.Unmarshal(p.doc.get("cases"), &ids); err != nil {
		return err
	}
	for i, id := range ids {
		c, ok := byID[id]
		if !ok {
			return fmt.Errorf("Missing planned throughput case %q", id)
		}
		reply, err := p.executeCase(ctx, work, req.TaskRoot, progressEvent{Prepare: &stagePreparation{Case: c}}, peer.effect)
		if err == nil && i+1 < len(ids) && reply.CompletedStage != nil && reply.CompletedStage.failedPostcheck {
			passed, err := p.isolatePostcheck(work, req.Profile, id)
			if err != nil {
				return err
			}
			if passed {
				continue
			}
		}
		if err := peer.outcome(reply, err); err != nil {
			return err
		}
	}
	return nil
}

// SDK callers supply the same domain facts on their existing Node runtime.
// An abort frame stops new work while the pipe remains available for cleanup.
func throughputSDKCommand(dist string) int {
	defer workloadSignals()()
	ctx, release := context.WithCancelCause(context.Background())
	defer release(context.Canceled)
	work, abort := context.WithCancel(ctx)
	defer abort()
	read := readWorkFrames(ctx, release, json.NewDecoder(os.Stdin), abort)
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	var request struct {
		throughputWorkload
		Node        string
		StartedAtMs int64
	}
	if err := read(&request); err != nil {
		return 1
	}
	if !filepath.IsAbs(request.Node) || !filepath.IsAbs(request.Root) || request.StartedAtMs <= 0 {
		return 1
	}
	now := time.Now()
	started := now.Add(time.UnixMilli(request.StartedAtMs).Sub(now))
	peer := &throughputFacts{send: out.Encode, read: read, node: request.Node, childReleased: true}
	result, err := request.runBound(work, dist, peer, started)
	return writeSDKResult(out, result, err)
}
