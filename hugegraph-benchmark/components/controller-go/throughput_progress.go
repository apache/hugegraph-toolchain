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
	"time"
)

// A single owner holds a newly reserved attempt until its caller closes the
// pipe. Each acknowledgement follows its durable checkpoint. EOF leaves the
// last published state (including any running child) available to inspectors.
type throughputProgress struct {
	calibration           *calibrationCacheRequest
	submissionContext     context.Context
	provider              *runningCalibrationProvider
	providerAttempted     bool
	taskRoot, ownedTask   string
	dist                  string
	stageTemplate         throughputStageRequest
	contracts             map[string]json.RawMessage
	directory             string
	doc                   *graphState
	stages                []json.RawMessage
	stage, initialization *graphState
	selections            []json.RawMessage
	pending               []pendingThroughputCase
	used, reserved        int64
	finalized, reported   bool
	initClock             time.Time
	initProfile           json.RawMessage
	waitingForInitProfile bool
	initExecutionClaimed  bool
	workDeadline          time.Time
	cleanupReserve        time.Duration
	minFreeBytes          int64
}

type stagePreparation struct {
	Case            json.RawMessage
	Stage, Endpoint string
	Rate            int
	Window          stageWindow
}

type progressEvent struct {
	RepresentativeIDs                                                                        []string
	Cases                                                                                    []json.RawMessage
	Prepare                                                                                  *stagePreparation
	Action, Purpose, Node, Label, TaskID, RawDirectory, Status, CaseID, ProfileSHA256        string
	PostcheckFailed, Confirmed, ConfirmationAttempted, Cancelled                             bool
	TraceBytes                                                                               int64
	Entry, Rows, Verdict, Execution, Selection, Record, Verified, Failure, ElapsedMs, Reason json.RawMessage
	SourceProfile                                                                            json.RawMessage
	ChildReleased                                                                            bool
}

func newThroughputProgress(directory string, state json.RawMessage) (*throughputProgress, error) {
	doc, err := readGraphState(state)
	if err != nil {
		return nil, err
	}
	p := &throughputProgress{directory: directory, doc: doc}
	if err = json.Unmarshal(doc.get("incomplete"), &p.pending); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *throughputProgress) persist() error {
	return syncBytes(filepath.Join(p.directory, "state.json"), append(p.doc.wire(), '\n'))
}

func (p *throughputProgress) stageEvent(e progressEvent) error {
	if e.Action == "stage-planned" {
		if p.stage != nil {
			return errors.New("Previous throughput stage has not been analyzed")
		}
		entry, err := readGraphState(e.Entry)
		if err != nil {
			return err
		}
		p.stage = entry
		p.stages = append(p.stages, nil)
	} else {
		var label string
		if p.stage == nil || json.Unmarshal(p.stage.get("label"), &label) != nil || e.Label != label {
			return errors.New("Throughput stage acknowledgement does not match the active stage")
		}
		switch e.Action {
		case "stage-started":
			if e.TaskID == "" || e.RawDirectory == "" || p.stage.get("taskId") != nil {
				return errors.New("Invalid throughput child acknowledgement")
			}
			p.stage.set("taskId", e.TaskID)
			p.stage.set("rawDirectory", e.RawDirectory)
			p.stage.set("status", "running")
			p.doc.set("activeTask", e.TaskID)
		case "stage-exited":
			if string(p.stage.get("status")) != `"running"` || e.Status == "" {
				return errors.New("Missing running throughput child")
			}
			p.stage.set("status", e.Status)
			p.doc.set("activeTask", nil)
		case "stage-analyzed":
			if p.stage.get("taskId") == nil || string(p.doc.get("activeTask")) != "null" || e.TraceBytes < 0 || len(e.Rows) == 0 || len(e.Verdict) == 0 {
				return errors.New("Invalid throughput analysis acknowledgement")
			}
			p.stage.set("traceBytes", e.TraceBytes)
			p.stage.set("rows", e.Rows)
			p.stage.set("verdict", e.Verdict)
			if len(e.Execution) > 0 {
				p.stage.set("execution", e.Execution)
			}
			p.used += e.TraceBytes
		}
	}
	p.stages[len(p.stages)-1] = p.stage.wire()
	p.doc.set("stages", p.stages)
	if e.Action == "stage-analyzed" {
		p.doc.set("usedTraceBytes", p.used)
		p.stage = nil
	}
	return nil
}

// Assign decoded object fields in source order, as in Object.assign.
func (s *graphState) assign(other *graphState) {
	for _, field := range other.fields {
		var key string
		_ = json.Unmarshal(field.key, &key) // readGraphState already decoded this object key.
		s.set(key, field.value)
	}
}

func (p *throughputProgress) initEvent(e progressEvent) error {
	if e.Action == "init-preparing" {
		if p.initialization != nil || e.TraceBytes < 0 {
			return errors.New("Invalid graph initialization reservation")
		}
		p.initialization = newGraphState()
		p.initialization.set("status", "preparing")
		p.initialization.set("rawDirectory", e.RawDirectory)
		p.initialization.set("profileSha256", e.ProfileSHA256)
		p.reserved = e.TraceBytes
		p.used += p.reserved
	} else {
		if p.initialization == nil || p.initialization.get("controllerElapsedMs") != nil {
			return errors.New("No open graph initialization reservation")
		}
		switch e.Action {
		case "init-started":
			if e.TaskID == "" || p.initialization.get("taskId") != nil {
				return errors.New("Invalid initialization child acknowledgement")
			}
			p.initialization.set("taskId", e.TaskID)
			p.initialization.set("status", "running")
			p.doc.set("activeTask", e.TaskID)
		case "init-finished":
			e.ChildReleased = e.ChildReleased && p.ownedTask == ""
			if len(e.ElapsedMs) == 0 && !p.initClock.IsZero() {
				e.ElapsedMs, _ = json.Marshal(float64(time.Since(p.initClock)) / float64(time.Millisecond))
			}
			if len(e.ElapsedMs) == 0 {
				return errors.New("Missing initialization elapsed time")
			}
			if len(e.Reason) > 0 {
				p.initialization.set("status", "failed")
				p.initialization.set("error", e.Reason)
			} else {
				verified, err := readGraphState(e.Verified)
				var bytes int64
				if err != nil || !e.ChildReleased || p.initialization.get("taskId") == nil || json.Unmarshal(verified.get("traceBytes"), &bytes) != nil || bytes < 0 {
					return errors.New("Invalid initialization evidence acknowledgement")
				}
				p.initialization.assign(verified)
				p.initialization.set("status", "completed")
				p.used += bytes - p.reserved
			}
			if e.ChildReleased {
				p.doc.set("activeTask", nil)
			}
			p.initialization.set("controllerElapsedMs", e.ElapsedMs)
		}
	}
	p.doc.set("initialization", p.initialization.wire())
	p.doc.set("usedTraceBytes", p.used)
	return nil
}

func (p *throughputProgress) checkWindow(action string, cancelled bool, now time.Time) error {
	if !cancelled && (p.workDeadline.IsZero() || p.workDeadline.Sub(now) >= time.Second) {
		return nil
	}
	switch action {
	case "init-budget":
		return invalidConfig("THROUGHPUT_CANCELLED", "Stopped before target initialization")
	case "init-submit":
		return invalidConfig("THROUGHPUT_CANCELLED", "Stopped during initialization preparation")
	case "provider-start":
		return invalidConfig("THROUGHPUT_CANCELLED", "Stopped before provider startup")
	default:
		code := "THROUGHPUT_DEADLINE"
		if cancelled {
			code = "THROUGHPUT_CANCELLED"
		}
		return invalidConfig(code, "Stopped with partial results; no measurement windows were shortened")
	}
}

// Only the final report can spend the reserved cleanup time. Return a wall
// deadline at handoff for child processes; admission and elapsed time use
// the attempt owner's monotonic clock.
type throughputLimits struct {
	TimeoutMs  int64 `json:"timeoutMs"`
	DeadlineMs int64 `json:"deadlineMs,omitempty"`
	StartupMs  int64 `json:"startupMs,omitempty"`
}

func (p *throughputProgress) timeBudget(purpose string, cancelled bool, now time.Time) (progressReply, error) {
	if p.workDeadline.IsZero() || (p.finalized && purpose != "report") {
		return progressReply{}, errors.New("No active throughput work budget")
	}
	left := p.workDeadline.Sub(now)
	ms := left.Milliseconds()
	limits := throughputLimits{}
	switch purpose {
	case "child", "init-submit":
		if purpose == "init-submit" {
			if err := p.checkWindow(purpose, cancelled, now); err != nil {
				return progressReply{}, err
			}
		}
		limits.TimeoutMs = max(1000, ms)
		limits.DeadlineMs = now.Add(left).UnixMilli()
	case "provider":
		if cancelled {
			return progressReply{}, invalidConfig("THROUGHPUT_CANCELLED", "Stopped before provider startup")
		}
		limits.TimeoutMs = max(1000, min(86400000, ms))
		limits.StartupMs = max(1, min(10000, ms))
	case "reader", "report":
		if purpose == "report" {
			ms = (left + p.cleanupReserve).Milliseconds()
		}
		if ms < 1 {
			return progressReply{}, invalidConfig("THROUGHPUT_DEADLINE", "Whole-run deadline reached")
		}
		limits.TimeoutMs = ms
	default:
		return progressReply{}, errors.New("Invalid throughput budget purpose")
	}
	return progressReply{Limits: &limits}, nil
}

func (p *throughputProgress) checkDisk(message string) error {
	available, err := availableDiskBytes(p.directory)
	if err != nil {
		return &os.PathError{Op: "statfs", Path: p.directory, Err: err}
	}
	if available < float64(p.minFreeBytes) {
		return invalidConfig("THROUGHPUT_DISK", message)
	}
	return nil
}

func (p *throughputProgress) apply(e progressEvent) error {
	if p.finalized && e.Action != "report-failed" {
		return errors.New("Throughput attempt is already finalized")
	}
	switch e.Action {
	case "provider-start":
		return p.checkWindow(e.Action, e.Cancelled, time.Now())
	case "init-budget":
		if err := p.checkWindow(e.Action, e.Cancelled, time.Now()); err != nil {
			return err
		}
		var policy struct{ MaxTraceBytes int64 }
		if err := json.Unmarshal(p.doc.get("targetInitialization"), &policy); err != nil {
			return err
		}
		if policy.MaxTraceBytes > p.stageTemplate.MaxTotalTraceBytes-p.used {
			return invalidConfig("THROUGHPUT_TRACE_BUDGET", "No trace budget for target initialization")
		}
		return p.checkDisk("Free disk is below minFreeBytes before initialization")
	case "stage-planned", "stage-started", "stage-exited", "stage-analyzed":
		if err := p.stageEvent(e); err != nil {
			return err
		}
	case "init-preparing", "init-started", "init-finished":
		if err := p.initEvent(e); err != nil {
			return err
		}
	case "cache-miss":
		p.doc.set("cacheMissReason", e.Reason)
		return nil // The existing layout publishes this at the next work checkpoint.
	case "cache-hit":
		p.doc.set("calibration", e.Record)
		return nil
	case "calibrated":
		var cache, key string
		if json.Unmarshal(p.doc.get("cache"), &cache) != nil || json.Unmarshal(p.doc.get("cacheKey"), &key) != nil || !digestPattern.MatchString(key) || len(e.Record) == 0 {
			return errors.New("Invalid calibration cache destination")
		}
		p.doc.set("calibration", e.Record)
		if err := syncBytes(filepath.Join(cache, key+".json"), append(e.Record, '\n')); err != nil {
			return err
		}
	case "selected":
		selection, err := readGraphState(e.Selection)
		if err != nil {
			return err
		}
		row := newGraphState()
		row.set("caseId", e.CaseID)
		row.assign(selection)
		p.selections = append(p.selections, row.wire())
		p.doc.set("selections", p.selections)
	case "case-finished":
		pending := make([]pendingThroughputCase, 0, len(p.pending))
		for _, c := range p.pending {
			if c.CaseID != e.CaseID {
				pending = append(pending, c)
			}
		}
		if !e.Confirmed {
			stage := "no-eligible-candidate"
			if e.PostcheckFailed {
				stage = "postcheck"
			} else if e.ConfirmationAttempted {
				stage = "confirmation"
			}
			pending = append(pending, pendingThroughputCase{e.CaseID, stage})
		}
		p.pending = pending
		p.doc.set("incomplete", p.pending)
	case "finished":
		if len(e.ElapsedMs) == 0 {
			return errors.New("Missing attempt elapsed time")
		}
		status := "completed"
		if len(e.Failure) > 0 && string(e.Failure) != "null" {
			status = "partial"
			p.doc.set("failure", e.Failure)
		} else {
			if string(p.doc.get("calibrationOnly")) == "true" {
				p.pending = []pendingThroughputCase{}
				p.doc.set("incomplete", p.pending)
			}
			if len(p.pending) > 0 {
				status = "partial"
			}
		}
		p.doc.set("status", status)
		p.doc.set("activeTask", nil)
		p.doc.set("elapsedMs", e.ElapsedMs)
		p.finalized = true
	case "report-failed":
		if !p.finalized {
			return errors.New("Throughput attempt is not finalized")
		}
		p.doc.set("reportFailure", e.Reason)
		p.doc.set("status", "partial")
	default:
		return fmt.Errorf("Unknown throughput progress action %q", e.Action)
	}
	return p.persist()
}

// Compile every child from the profile and limits captured when the attempt
// was reserved. Only this case and its window cross the pipe. Source-specific
// inputs still get their original SDK validation before their checkpoint.
func (p *throughputProgress) prepareStage(event progressEvent) (progressReply, error) {
	if p.finalized || p.stage != nil || event.Prepare == nil {
		return progressReply{}, errors.New("Cannot prepare another throughput stage")
	}
	if err := p.checkWindow("prepare-stage", event.Cancelled, time.Now()); err != nil {
		return progressReply{}, err
	}
	if err := p.checkDisk("Free disk is below minFreeBytes; preserving completed evidence"); err != nil {
		return progressReply{}, err
	}
	r := p.stageTemplate
	spec := event.Prepare
	r.Case, r.Stage, r.Endpoint, r.Rate, r.Window = spec.Case, spec.Stage, spec.Endpoint, spec.Rate, spec.Window
	r.UsedTraceBytes = p.used
	if p.contracts == nil {
		p.contracts = installedConfigContracts(p.dist)
	}
	stage, err := prepareThroughputStage(p.contracts, r)
	if err != nil {
		return progressReply{}, err
	}
	if stage.File != nil {
		return progressReply{File: stage.File}, nil
	}
	if len(stage.Candidate) == 0 {
		entry, err := jsJSON(stage.Entry)
		if err != nil {
			return progressReply{}, err
		}
		if err = p.apply(progressEvent{Action: "stage-planned", Entry: entry}); err != nil {
			return progressReply{}, err
		}
	}
	return progressReply{Used: p.used, Stage: &stage}, nil
}

// The report reads the durable terminal state. Its failure can make a run
// partial, but must preserve the original measurement failure and receipts.
func (p *throughputProgress) publishReport(effect throughputEffect) error {
	budget, err := p.timeBudget("report", false, time.Now())
	var reason *string
	if err != nil {
		message := "Error: " + err.Error()
		reason = &message
	} else {
		ack, err := effect(stageEffect{Action: "publish-report", Directory: p.directory, Output: filepath.Join(p.directory, "report"), Limits: budget.Limits})
		if err != nil {
			return err
		}
		if ack.Published == (ack.ReportFailure != nil) {
			return errors.New("Missing throughput report outcome")
		}
		reason = ack.ReportFailure
	}
	if reason != nil {
		raw, err := jsJSON(*reason)
		if err != nil {
			return err
		}
		if err := p.apply(progressEvent{Action: "report-failed", Reason: raw}); err != nil {
			return err
		}
	}
	p.reported = true
	return nil
}

type progressReply struct {
	CalibrationReady       bool                  `json:"calibrationReady,omitempty"`
	CacheHit               bool                  `json:"cacheHit,omitempty"`
	ProviderLine           string                `json:"providerLine,omitempty"`
	ProviderFailure        string                `json:"providerFailure,omitempty"`
	Aborted                bool                  `json:"aborted,omitempty"`
	Retryable              bool                  `json:"retryable,omitempty"`
	StageEffect            *stageEffect          `json:"stageEffect,omitempty"`
	CompletedStage         *completedStage       `json:"completedStage,omitempty"`
	VerifiedInitialization json.RawMessage       `json:"verifiedInitialization,omitempty"`
	Preparation            *httpPrepareReply     `json:"preparation,omitempty"`
	NeedsSource            bool                  `json:"needsSource,omitempty"`
	Limits                 *throughputLimits     `json:"limits,omitempty"`
	Stage                  *throughputStageReply `json:"stage,omitempty"`
	Used                   int64                 `json:"usedTraceBytes"`
	ChildState             string                `json:"childState,omitempty"`
	State                  json.RawMessage       `json:"state,omitempty"`
	File                   *artifactFault        `json:"file,omitempty"`
	Issue                  *configProblem        `json:"error,omitempty"`
}

func progressError(err error) progressReply {
	var fault *workflowFault
	if errors.As(err, &fault) {
		return progressReply{Issue: &configProblem{Code: fault.Code, Message: fault.Message, ExitCode: fault.ExitCode, Details: fault.Details}, Retryable: fault.Retryable}
	}
	var issue *configProblem
	if errors.As(err, &issue) {
		return progressReply{Issue: issue}
	}
	var file *os.PathError
	if errors.As(err, &file) {
		return progressReply{File: artifactIO(file.Op, file.Path, file.Err)}
	}
	var rename *os.LinkError
	if errors.As(err, &rename) {
		fault := artifactIO(rename.Op, rename.Old, rename.Err)
		fault.Dest = rename.New
		return progressReply{File: fault}
	}
	return progressReply{Issue: &configProblem{Code: "INTERNAL_ERROR", Message: err.Error(), ExitCode: 6}}
}

func (req throughputAttemptRequest) progress(dist string, state json.RawMessage, work context.Context) (*throughputProgress, error) {
	progress, err := newThroughputProgress(req.Directory, state)
	if err != nil {
		return nil, err
	}
	var settings throughputSettings
	if raw := progress.doc.get("settings"); raw != nil {
		if err = json.Unmarshal(raw, &settings); err != nil {
			return nil, err
		}
	}
	progress.minFreeBytes = settings.MinFreeBytes
	if req.StartedAtMs != nil {
		var budget struct{ BudgetMs, CleanupReserveMs int64 }
		if err = json.Unmarshal(req.Preview, &budget); err != nil {
			return nil, err
		}
		// The preview freezes the whole budget. The original start includes
		// input validation and planning, before the live attempt was reserved.
		now := time.Now()
		start := now.Add(time.UnixMilli(*req.StartedAtMs).Sub(now))
		progress.cleanupReserve = time.Duration(budget.CleanupReserveMs) * time.Millisecond
		progress.workDeadline = start.Add(time.Duration(budget.BudgetMs)*time.Millisecond - progress.cleanupReserve)
	}
	base, err := readGraphState(req.Profile)
	if err != nil {
		return nil, err
	}
	if req.Calibration != nil {
		var cache, key string
		if json.Unmarshal(progress.doc.get("cache"), &cache) != nil || !filepath.IsAbs(cache) || json.Unmarshal(progress.doc.get("cacheKey"), &key) != nil || !digestPattern.MatchString(key) || len(req.Calibration.Representatives) != 2 || len(req.Calibration.Identity) == 0 {
			return nil, errors.New("Missing throughput calibration binding")
		}
		progress.calibration = &calibrationCacheRequest{File: filepath.Join(cache, key+".json"), Key: key, Graph: base.get("graph"), Identity: req.Calibration.Identity, Representatives: req.Calibration.Representatives}
	}
	base.remove("cases")
	progress.stageTemplate = throughputStageRequest{Base: base.wire(), Directory: req.Directory, SuiteSize: req.SuiteSize,
		MaxRequestsPerPhase: int64(settings.MaxRequestsPerPhase), MaxTraceBytes: settings.MaxTraceBytes, MaxTotalTraceBytes: settings.MaxTotalTraceBytes}
	progress.dist = dist
	if req.ControllerSubmissions {
		if !filepath.IsAbs(req.TaskRoot) {
			return nil, errors.New("Missing throughput task root")
		}
		progress.taskRoot = req.TaskRoot
		progress.submissionContext = work
	}
	return progress, nil
}

func (p *throughputProgress) result() (json.RawMessage, error) {
	if !p.finalized {
		return nil, errors.New("Throughput attempt is not finalized")
	}
	if p.reported {
		dir := filepath.Join(p.directory, "report")
		p.doc.set("reportJson", filepath.Join(dir, "report.json"))
		p.doc.set("reportHtml", filepath.Join(dir, "report.html"))
	}
	return p.doc.wire(), nil
}

func (p *throughputProgress) finish(ctx context.Context, event progressEvent, effect throughputEffect) error {
	p.stopProvider()
	if err := p.stopOwnedTask(ctx); err != nil {
		return err
	}
	publish := event.Action == "finish-run"
	event.Action = "finished"
	if err := p.apply(event); err != nil {
		return err
	}
	if publish {
		return p.publishReport(effect)
	}
	return nil
}

func throughputProgressProtocol(dist string, input io.Reader, output io.Writer) (result error) {
	defer workloadSignals()()
	in, out := json.NewDecoder(input), json.NewEncoder(output)
	out.SetEscapeHTML(false)
	var req throughputAttemptRequest
	if err := in.Decode(&req); err != nil {
		return err
	}
	state, err := req.start()
	if err != nil {
		return out.Encode(progressError(err))
	}
	ctx, release := context.WithCancelCause(context.Background())
	defer release(context.Canceled)
	work, abort := context.WithCancel(ctx)
	defer abort()
	read := readWorkFrames(ctx, release, in, abort)
	progress, err := req.progress(dist, state, work)
	if err != nil {
		return err
	}
	defer func() {
		if cleanup := progress.stopOwnedTask(ctx); cleanup != nil && result == nil {
			result = cleanup
		}
	}()
	defer progress.stopProvider()
	effect := throughputEffects(out, read)
	reply := progressReply{}
events:
	for {
		if err = out.Encode(reply); err != nil {
			return err
		}
		var event progressEvent
		if err = read(&event); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		switch event.Action {
		case "result":
			state, err := progress.result()
			if err != nil {
				return err
			}
			return out.Encode(progressReply{State: state, Used: progress.used})
		case "time-budget":
			reply, err = progress.timeBudget(event.Purpose, event.Cancelled, time.Now())
		case "follow-child":
			var id string
			if progress.finalized || !filepath.IsAbs(req.TaskRoot) || json.Unmarshal(progress.doc.get("activeTask"), &id) != nil || id == "" {
				err = errors.New("No acknowledged throughput child to follow")
			} else {
				reply = progressReply{}
				reply.ChildState, err = followThroughputChild(ctx, req.TaskRoot, id, progress.workDeadline, event.Cancelled, nil)
				if ctx.Err() != nil {
					break events
				}
			}
		case "run-calibration":
			reply, err = progress.runCalibration(ctx, work, req.TaskRoot, req.Profile, event, effect)
			if ctx.Err() != nil {
				break events
			}
		case "check-calibration", "finish-calibration":
			reply, err = progress.recordCalibration(event.Action, effect)
			if ctx.Err() != nil {
				break events
			}
		case "start-provider":
			reply, err = progress.startProvider(work, req.Profile, event)
		case "stop-provider":
			progress.stopProvider()
			reply = progressReply{Used: progress.used}
		case "run-initialization":
			reply, err = progress.executeInitialization(ctx, work, req.TaskRoot, event, effect)
			if ctx.Err() != nil {
				break events
			}
		case "verify-initialization":
			reply, err = progress.verifyInitialization(ctx)
		case "freeze-initialization":
			reply, err = progress.freezeInitialization(ctx, event.Node)
		case "prepare-initialization":
			reply, err = progress.prepareInitialization(ctx, req.Profile, event)
		case "run-stage":
			if !filepath.IsAbs(req.TaskRoot) {
				err = errors.New("Missing throughput task root")
			} else {
				if event.Prepare != nil && event.Prepare.Stage == "case" {
					reply, err = progress.executeCase(ctx, work, req.TaskRoot, event, effect)
				} else {
					reply, err = progress.executeStage(ctx, req.TaskRoot, event, effect)
				}
				if ctx.Err() != nil {
					break events
				}
			}
		case "prepare-stage":
			reply, err = progress.prepareStage(event)
		case "finished", "finish-run":
			err = progress.finish(ctx, event, effect)
			reply = progressReply{Used: progress.used}
		default:
			err = progress.apply(event)
			reply = progressReply{Used: progress.used}
		}
		if err != nil {
			reply = progressError(err)
		}
	}
	if cause := context.Cause(ctx); !errors.Is(cause, io.EOF) {
		return cause
	}
	return nil
}
