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
	"path/filepath"
	"time"
)

// The attempt owner issues one effect at a time. A rejected effect returns
// control to the caller's ordinary failure cleanup without advancing the stage.
type stageEffect struct {
	Output      string            `json:"output,omitempty"`
	Operation   string            `json:"operation,omitempty"`
	Fact        any               `json:"fact,omitempty"`
	Preparation *httpPrepareReply `json:"preparation,omitempty"`
	Action      string            `json:"action"`
	File        string            `json:"file,omitempty"`
	Directory   string            `json:"directory,omitempty"`
	TaskID      string            `json:"taskId,omitempty"`
	Limits      *throughputLimits `json:"limits,omitempty"`
	Candidate   json.RawMessage   `json:"candidate,omitempty"`
}
type stageAcknowledgement struct {
	ServiceChecks                                     []stageCheck
	Published                                         bool
	ReportFailure                                     *string
	Diagnostic                                        *cacheDiagnostic
	Failed, Cancelled                                 bool
	Action, TaskID, RawDirectory, Status              string
	Rows, Verdict, Execution, Frozen, Verified, Value json.RawMessage
	TraceBytes                                        int64
}
type completedStage struct {
	failedPostcheck bool
	Label           string          `json:"label"`
	RawDirectory    string          `json:"rawDirectory"`
	Rows            json.RawMessage `json:"runs"`
	Points          []point         `json:"points"`
	Partial         bool            `json:"partial"`
	Execution       json.RawMessage `json:"execution,omitempty"`
}

type throughputEffect func(stageEffect) (stageAcknowledgement, error)

func throughputEffects(out *json.Encoder, read func(any) error) throughputEffect {
	return func(step stageEffect) (stageAcknowledgement, error) {
		var ack stageAcknowledgement
		if err := out.Encode(progressReply{StageEffect: &step}); err != nil {
			return ack, err
		}
		if err := read(&ack); err != nil {
			return ack, err
		}
		if ack.Action != step.Action {
			return ack, errors.New("Throughput stage effect acknowledgement does not match the active operation")
		}
		return ack, nil
	}
}

func (p *throughputProgress) executeStage(ctx context.Context, root string, event progressEvent, effect throughputEffect) (progressReply, error) {
	reply, err := p.prepareStage(event)
	if err != nil || reply.Stage == nil {
		return reply, err
	}
	stage := reply.Stage
	entry := stage.Entry
	if len(stage.Candidate) > 0 {
		ack, err := effect(stageEffect{Action: "publish-profile", File: entry.ProfileFile, Candidate: stage.Candidate})
		if err != nil || ack.Failed {
			return progressReply{}, err
		}
		raw, err := jsJSON(entry)
		if err != nil {
			return progressReply{}, err
		}
		if err = p.apply(progressEvent{Action: "stage-planned", Entry: raw}); err != nil {
			return progressReply{}, err
		}
	}
	budget, err := p.timeBudget("child", false, time.Now())
	if err != nil {
		return progressReply{}, err
	}
	var child stageAcknowledgement
	var abort <-chan struct{}
	if p.submissionContext != nil {
		if p.submissionContext.Err() != nil {
			return progressReply{Aborted: true}, nil
		}
		child, err = p.submitMeasurement(entry, budget.Limits)
	}
	if p.submissionContext == nil || errors.Is(err, errProtocolCompatibility) {
		child, err = effect(stageEffect{Action: "submit", File: entry.ProfileFile, Directory: filepath.Join(p.directory, entry.Label), Limits: budget.Limits})
	}
	if err != nil || child.Failed {
		return progressReply{}, err
	}
	// A compatibility submitter may have created this child. Once it
	// acknowledges the ID, the live owner can also cancel and join it.
	if p.submissionContext != nil {
		p.ownedTask = child.TaskID
		abort = p.submissionContext.Done()
	}
	if err = p.apply(progressEvent{Action: "stage-started", Label: entry.Label, TaskID: child.TaskID, RawDirectory: child.RawDirectory}); err != nil {
		return progressReply{}, err
	}
	status, err := followThroughputChild(ctx, root, child.TaskID, p.workDeadline, child.Cancelled, abort)
	if err != nil {
		return progressReply{}, err
	}
	if status == "" {
		ack, err := effect(stageEffect{Action: "follow", TaskID: child.TaskID, Limits: budget.Limits})
		if err != nil || ack.Failed {
			return progressReply{}, err
		}
		status = ack.Status
	}
	p.ownedTask = ""
	if err = p.apply(progressEvent{Action: "stage-exited", Label: entry.Label, Status: status}); err != nil {
		return progressReply{}, err
	}
	budget, err = p.timeBudget("reader", false, time.Now())
	if err != nil {
		return progressReply{}, err
	}
	evidence, err := effect(stageEffect{Action: "read-evidence", Directory: child.RawDirectory, Limits: budget.Limits})
	if err != nil || evidence.Failed {
		return progressReply{}, err
	}
	var verdict string
	if json.Unmarshal(evidence.Verdict, &verdict) != nil {
		return progressReply{}, errors.New("Missing stage verdict")
	}
	if err = p.apply(progressEvent{Action: "stage-analyzed", Label: entry.Label, Rows: evidence.Rows, Verdict: evidence.Verdict, Execution: evidence.Execution, TraceBytes: evidence.TraceBytes}); err != nil {
		return progressReply{}, err
	}
	done := &completedStage{Label: entry.Label, RawDirectory: child.RawDirectory, Partial: status != "completed" || verdict == "partial",
		Execution: evidence.Execution, Rows: json.RawMessage(`[]`), Points: []point{}}
	// Full rows stay in state.json. Only calibration reuses them; the
	// scheduler consumes one health-qualified point per measurement window.
	if done.Partial && verdict == "partial" && entry.Stage != "calibration" {
		done.failedPostcheck = evidence.failedPostcheck(status, len(entry.Loads)*event.Prepare.Window.Repeats)
	}
	if !done.Partial {
		switch entry.Stage {
		case "calibration":
			if p.calibration == nil {
				done.Rows = evidence.Rows
			}
		case "exploration", "confirmation":
			var rows []struct {
				throughputObservation
				Rate float64 `json:"correctCompletedInWindowPerSecond"`
			}
			if err := json.Unmarshal(evidence.Rows, &rows); err != nil {
				return progressReply{}, err
			}
			for _, row := range rows {
				row.Goodput = row.Rate
				done.Points = append(done.Points, row.point(entry.Stage == "exploration"))
			}
		}
	}
	return progressReply{CompletedStage: done}, nil
}

// Run both stages against the settings frozen at reservation. The caller gets
// the original partial receipt if a stage stops before confirmation.
func (p *throughputProgress) executeCase(ctx, work context.Context, root string, event progressEvent, effect throughputEffect) (progressReply, error) {
	var item struct{ ID string }
	if json.Unmarshal(event.Prepare.Case, &item) != nil || len(p.pending) == 0 || p.pending[0] != (pendingThroughputCase{item.ID, "exploration-and-confirmation"}) {
		return progressReply{}, errors.New("Measurement case differs from the next planned case")
	}
	var settings scheduleRequest
	if err := json.Unmarshal(p.doc.get("settings"), &settings); err != nil {
		return progressReply{}, err
	}
	var last progressReply
	interrupted := errors.New("Throughput stage was interrupted")
	err := settings.measureCase(caseActions{
		measure: func(stage string, window stageWindow) ([]point, error) {
			event.Prepare.Stage, event.Prepare.Window = stage, window
			event.Cancelled = event.Cancelled || work.Err() != nil
			var err error
			last, err = p.executeStage(ctx, root, event, effect)
			if err != nil {
				return nil, err
			}
			if last.CompletedStage == nil || last.CompletedStage.Partial {
				return nil, interrupted
			}
			return last.CompletedStage.Points, nil
		},
		selected: func(s selection) error {
			raw, err := jsJSON(s)
			if err != nil {
				return err
			}
			return p.apply(progressEvent{Action: "selected", CaseID: item.ID, Selection: raw})
		},
		finished: func(confirmed bool) error {
			return p.apply(progressEvent{Action: "case-finished", CaseID: item.ID, Confirmed: confirmed,
				ConfirmationAttempted: event.Prepare.Stage == "confirmation"})
		},
	})
	if err == interrupted {
		return last, nil
	}
	return last, err
}
