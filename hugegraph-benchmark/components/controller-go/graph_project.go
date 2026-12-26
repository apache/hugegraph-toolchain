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
	"io"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

type graphProjectPlan struct {
	Out         string               `json:"out"`
	Dataset     string               `json:"dataset"`
	Preset      string               `json:"preset"`
	BudgetMs    int                  `json:"budgetMs"`
	ScaleFactor int                  `json:"scaleFactor"`
	Prepared    bool                 `json:"prepared"`
	DryRun      bool                 `json:"dryRun"`
	Resume      bool                 `json:"resume"`
	Existing    bool                 `json:"existing,omitempty"`
	Identity    json.RawMessage      `json:"identity,omitempty"`
	Workspace   *graphProjectSources `json:"workspace,omitempty"`
	leaseID     string
	ownerPID    int
	sdkIdentity bool
	StartedAtMs int64 `json:"startedAtMs,omitempty"`
}

// An older JavaScript caller can include an unpaired UTF-16 surrogate in a
// project path. Preserve its original serialized identity on that input.
func (p *graphProjectPlan) UnmarshalJSON(raw []byte) error {
	type wire graphProjectPlan
	if err := json.Unmarshal(raw, (*wire)(p)); err != nil {
		return err
	}
	p.sdkIdentity = escapedSurrogate.Match(raw)
	return nil
}

func (p graphProjectPlan) stages() ([]string, error) {
	first := "prepare-dataset"
	if p.Prepared {
		first = "reuse-prepared-dataset"
	}
	stages := []string{first, "import-by-acknowledgements", "prepare-graph-profile"}
	switch p.Preset {
	case "both":
		return append(stages, "quick", "standard"), nil
	case "quick", "standard":
		return append(stages, p.Preset), nil
	default:
		return nil, fmt.Errorf("invalid graph project preset")
	}
}

func (p graphProjectPlan) preview(stages []string) any {
	return struct {
		ScaleFactor  int      `json:"scaleFactor"`
		Dataset      string   `json:"dataset"`
		Out          string   `json:"out"`
		Preset       string   `json:"preset"`
		BudgetMs     int      `json:"budgetMs"`
		Stages       []string `json:"stages"`
		Verification string   `json:"verification"`
		Dispatched   bool     `json:"dispatched"`
		Written      bool     `json:"written"`
	}{p.ScaleFactor, p.Dataset, p.Out, p.Preset, p.BudgetMs, stages,
		"source digest and counts, Loader acknowledgements, complete knows relation, query answers; full target scans are opt-in", false, false}
}

// Drive the project in preview order. The adapter returns one receipt per
// completed operation; the scheduler owns the aggregate and its publication.
func graphProjectSchedule(input io.Reader, output io.Writer) error {
	return exchangeGraphProject(json.NewDecoder(input), json.NewEncoder(output), nil)
}

type projectStep struct {
	Action   string          `json:"action"`
	Preset   string          `json:"preset,omitempty"`
	State    json.RawMessage `json:"state,omitempty"`
	BudgetMs int64           `json:"budgetMs,omitempty"`
	Existing *bool           `json:"existing,omitempty"`
	Fault    *artifactFault  `json:"fault,omitempty"`
	Status   string          `json:"status,omitempty"`
}

type graphProjectSteps struct {
	deadline time.Time
	call     func(projectStep, any) error
}

func projectWire(in *json.Decoder, out *json.Encoder) graphProjectSteps {
	return graphProjectSteps{call: func(step projectStep, reply any) error {
		if err := out.Encode(step); err != nil {
			return err
		}
		return readWorkflowFrame(in, reply)
	}}
}

func (w graphProjectSteps) ask(action, preset string, state json.RawMessage, reply any) error {
	step := projectStep{Action: action, Preset: preset, State: state}
	if !w.deadline.IsZero() && (action == "import-by-acknowledgements" || action == "measure" || action == "prepare-dataset") {
		left := time.Until(w.deadline)
		if left <= 0 {
			if err := w.call(projectStep{Action: "project-expired"}, &struct{}{}); err != nil {
				return err
			}
			return fmt.Errorf("Expired graph project cannot dispatch another stage")
		}
		step.BudgetMs = max(1, left.Milliseconds())
	}
	return w.call(step, reply)
}

func projectIdentity(p graphProjectPlan, w graphProjectSteps) error {
	path := filepath.Join(p.Out, "project.json")
	if !p.Existing {
		return p.publish("project.json", p.Identity)
	}
	saved, err := os.ReadFile(path)
	var left, right any
	if err == nil && !escapedSurrogate.Match(saved) && !escapedSurrogate.Match(p.Identity) &&
		json.Unmarshal(saved, &left) == nil && json.Unmarshal(p.Identity, &right) == nil {
		if !reflect.DeepEqual(left, right) {
			return &workflowFault{Code: "GRAPH_PROJECT_CHANGED", Message: "Project, profile or selected presets changed; use a new workspace", ExitCode: 2}
		}
		return nil
	}
	// Preserve v1 diagnostics and JS-only string identity for older files.
	var ack struct{}
	return w.ask("verify-identity", "", p.Identity, &ack)
}

// A missing attempt directory permits one new measurement. Once the directory
// exists, damaged state or a different input can never select a fresh run.
func projectMeasurement(p graphProjectPlan, name string, w graphProjectSteps) (json.RawMessage, error) {
	dir := filepath.Join(p.Out, name)
	_, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		var measured json.RawMessage
		err = w.ask("measure", name, nil, &measured)
		return measured, err
	}
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "state.json")
	raw, err := os.ReadFile(path)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || fields == nil {
		// The adapter can reproduce the original JSON/OS error. It may only
		// supply existing state here, never dispatch a replacement measurement.
		var saved struct{ State json.RawMessage }
		if err := w.ask("read-state", name, nil, &saved); err != nil {
			return nil, err
		}
		raw = saved.State
		_ = json.Unmarshal(raw, &fields)
	}
	var status, claimed string
	_ = json.Unmarshal(fields["status"], &status)
	_ = json.Unmarshal(fields["inputSha256"], &claimed)
	if p.Resume && status == "completed" {
		actual, _, err := fileDigest(filepath.Join(p.Out, "graph.json"))
		if err != nil {
			var reply struct{ Digest string }
			if err := w.ask("profile-digest", "", nil, &reply); err != nil {
				return nil, err
			}
			actual = reply.Digest
		}
		if claimed == actual && actual != "" {
			if p.Workspace != nil {
				if result, ok := reusedProjectReport(raw, dir); ok {
					return result, nil
				}
			}
			var reused json.RawMessage
			err := w.ask("reuse", name, raw, &reused)
			return reused, err
		}
	}
	return nil, &workflowFault{Code: "GRAPH_MEASUREMENT_EXISTS", ExitCode: 4, Message: "Inspect " + dir + "/state.json and its active task. Incomplete measurement attempts are not replayed; graph run can use a NEW output"}
}

type graphProjectResponse struct {
	inputs *graphProjectInputs
	dryRun bool
	data   json.RawMessage
}

func exchangeGraphProject(in *json.Decoder, out *json.Encoder, response *graphProjectResponse) error {
	// Tell the domain adapter about native failures so it can release its lease
	// and propagate the same diagnostic through both entry points.
	reject := func(err error) error {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
			return err
		}
		var fault *workflowFault
		if errors.As(err, &fault) && fault.fromAdapter {
			return err
		}
		if fault == nil {
			fault = &workflowFault{Code: "INTERNAL_ERROR", Message: err.Error(), ExitCode: 6}
		}
		return out.Encode(map[string]any{"action": "error", "code": fault.Code, "exitCode": fault.ExitCode, "message": fault.Message})
	}
	out.SetEscapeHTML(false)
	var p graphProjectPlan
	if err := readWorkflowFrame(in, &p); err != nil {
		return err
	}
	if response != nil && p.DryRun != response.dryRun {
		return fmt.Errorf("graph project preview flag changed")
	}
	if response != nil && response.inputs != nil {
		confirmed := p
		confirmed.Existing, confirmed.Identity, confirmed.Workspace, confirmed.sdkIdentity, confirmed.StartedAtMs = false, nil, nil, false, 0
		if !reflect.DeepEqual(confirmed, response.inputs.Plan) {
			return reject(fmt.Errorf("Graph project plan changed before execution"))
		}
		if p.Workspace != nil {
			p.Workspace = &response.inputs.graphProjectSources
		}
	}
	wire, err := runGraphProjectPlan(p, projectWire(in, out))
	if err != nil {
		return reject(err)
	}
	if response != nil {
		response.data = wire
		if !p.DryRun {
			return out.Encode(map[string]string{"action": "done"})
		}
	}
	return out.Encode(struct {
		Action string          `json:"action"`
		Result json.RawMessage `json:"result"`
	}{"done", wire})
}

// Keep ordering, resume decisions and durable publication in the same scheduler
// for local Go operations and adapters using the original component protocol.
func runGraphProjectPlan(p graphProjectPlan, w graphProjectSteps) (json.RawMessage, error) {
	stages, err := p.stages()
	if err != nil {
		return nil, err
	}
	if p.DryRun {
		return jsJSON(p.preview(stages))
	}
	if p.Workspace != nil {
		if p.BudgetMs < 1000 || p.BudgetMs > 604800000 || p.StartedAtMs <= 0 {
			return nil, fmt.Errorf("Invalid graph project clock")
		}
		now := time.Now()
		budget := time.Duration(p.BudgetMs) * time.Millisecond
		// Anchor once to the controller's monotonic clock. A future caller
		// timestamp cannot grant more than the configured whole-project limit.
		start := now.Add(min(0, time.UnixMilli(p.StartedAtMs).Sub(now)))
		w.deadline = start.Add(budget)
		if err := p.open(w); err != nil {
			return nil, err
		}
	}
	if len(p.Identity) == 0 || p.Identity[0] != '{' {
		return nil, fmt.Errorf("missing graph project identity")
	}
	if err := projectIdentity(p, w); err != nil {
		return nil, err
	}
	result := struct {
		Status              string            `json:"status"`
		ScaleFactor         int               `json:"scaleFactor"`
		GraphProfile        string            `json:"graphProfile"`
		Imported            json.RawMessage   `json:"imported"`
		Reports             []json.RawMessage `json:"reports"`
		PerformanceAccepted bool              `json:"performanceAccepted"`
	}{Status: "completed", ScaleFactor: p.ScaleFactor, GraphProfile: filepath.Join(p.Out, "graph.json"), Reports: []json.RawMessage{}}
	var ack struct{}
	var graphInput json.RawMessage
	for _, stage := range stages {
		if err := p.checkLease(); err != nil {
			return nil, err
		}
		switch stage {
		case "reuse-prepared-dataset":
			continue
		case "prepare-dataset", "prepare-graph-profile":
			if err := w.ask(stage, "", graphInput, &ack); err != nil {
				return nil, err
			}
		case "import-by-acknowledgements":
			if p.Workspace != nil {
				if err := p.checkDataset(w); err != nil {
					return nil, err
				}
			}
			if err := w.ask(stage, "", nil, &result.Imported); err != nil {
				return nil, err
			}
			var receipt struct{ Snapshot string }
			if json.Unmarshal(result.Imported, &receipt) != nil || receipt.Snapshot == "" {
				return nil, &workflowFault{Code: "GRAPH_IMPORT", Message: "Import did not return a completed snapshot", ExitCode: 2}
			}
			if p.Workspace != nil {
				graphInput, err = jsJSON(struct {
					Reference string `json:"reference"`
					Snapshot  string `json:"snapshot"`
				}{filepath.Join(p.Dataset, graphReferenceFile), receipt.Snapshot})
				if err != nil {
					return nil, err
				}
			}
		case "quick", "standard":
			report, err := projectMeasurement(p, stage, w)
			if err != nil {
				return nil, err
			}
			var measurement struct{ Status string }
			if len(report) == 0 || report[0] != '{' || json.Unmarshal(report, &measurement) != nil {
				return nil, fmt.Errorf("Invalid graph measurement result")
			}
			result.Reports = append(result.Reports, report)
			if measurement.Status != "completed" {
				result.Status = "partial"
			}
		}
		if result.Status == "partial" {
			break
		}
	}
	// A disconnected adapter cannot authorize publishing over an earlier result.
	var ready struct{ Status string }
	if err := w.call(projectStep{Action: "finish", Status: result.Status}, &ready); err != nil {
		return nil, err
	}
	if ready.Status != result.Status {
		return nil, fmt.Errorf("invalid graph project result")
	}
	wire, err := jsJSON(result)
	if err != nil {
		return nil, err
	}
	if err := p.publish("project-result.json", wire); err != nil {
		return nil, err
	}
	return wire, nil
}
