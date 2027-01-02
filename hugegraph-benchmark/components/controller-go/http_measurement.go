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
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
)

func warnTimeNamespace() {
	if runtime.GOOS == "linux" {
		if _, err := os.Readlink("/proc/self/ns/time"); err != nil {
			fmt.Fprintln(os.Stderr, "HG-Bench: timeNamespace unavailable (/proc/self/ns/time). Local intervals only; process clock identity unverified.")
		}
	}
}

const serviceProbeFailure = "HTTP service probe failed; inspect partial probe evidence"

type measurementSchedule struct {
	Cases, Loads, Repeats int
	ServiceChecks         bool
	MaxTraceBytes         int64
}

type measurementStep struct {
	Action     string                 `json:"action"`
	ID         string                 `json:"id,omitempty"`
	Phase      string                 `json:"phase,omitempty"`
	Case       int                    `json:"case"`
	Load       int                    `json:"load"`
	Repeat     int                    `json:"repeat"`
	Remaining  int64                  `json:"remainingTraceBytes"`
	Message    string                 `json:"message,omitempty"`
	ChildError *measurementChildError `json:"childError,omitempty"`
}

type measurementReceipt struct {
	Bytes  *int64
	Passed bool
}

// Advance only after the workload acknowledges the current probe or measured
// run. Completion is published before a late child error is propagated.
func (s measurementSchedule) run(exchange func(measurementStep, *measurementReceipt) error) error {
	remaining := s.MaxTraceBytes
	probe := func(phase string) error {
		if !s.ServiceChecks {
			return nil
		}
		var r measurementReceipt
		if err := exchange(measurementStep{Action: "probe", Phase: phase, Remaining: remaining}, &r); err != nil {
			return err
		}
		if r.Bytes == nil || *r.Bytes < 0 {
			return errors.New("Invalid service probe trace byte count")
		}
		remaining -= *r.Bytes
		if remaining < 0 {
			return errors.New("Probe exhausted workflow trace budget")
		}
		if !r.Passed {
			return errors.New(serviceProbeFailure)
		}
		return nil
	}
	if err := probe("preflight"); err != nil {
		return err
	}
	n := 0
	for repeat := 0; repeat < s.Repeats; repeat++ {
		for c := 0; c < s.Cases; c++ {
			for load := 0; load < s.Loads; load++ {
				if remaining <= 0 {
					return errors.New("Workflow trace budget exhausted")
				}
				n++
				step := measurementStep{Action: "measure", ID: fmt.Sprintf("r%04d", n), Case: c, Load: load, Repeat: repeat, Remaining: remaining}
				var r measurementReceipt
				if err := exchange(step, &r); err != nil {
					return err
				}
				if r.Bytes == nil || *r.Bytes < 0 {
					return errors.New("Invalid measurement trace byte count")
				}
				remaining -= *r.Bytes
				if remaining < 0 {
					return errors.New("Workflow trace budget exceeded")
				}
				step.Action = "completed"
				if err := exchange(step, &measurementReceipt{}); err != nil {
					return err
				}
			}
		}
	}
	return probe("postcheck")
}

// Keep the exact v1/v2 request on disk before invoking any executor. The
// profile/case/load documents are the single snapshot supplied by the adapter.
type measurementExecution struct {
	Directory, Node, Component string
	Profile                    json.RawMessage
}
type measurementProfile struct {
	SchemaVersion    int
	Cases, Loads     []json.RawMessage
	Repeats          int
	ServiceChecks    bool
	MaxTraceBytes    int64
	AuthorizationEnv string
	Executor         struct {
		Engine           string
		Binary           struct{ Path string }
		Gomaxprocs       int
		HostIdentityGate bool
	}
}

func (p measurementProfile) goRunner() bool {
	return p.SchemaVersion == 2 && p.Executor.Engine == "go-http-v1"
}

func (p measurementProfile) nativeDispatch() bool {
	// Relative Go commands supplied directly to the component use Node's PATH lookup.
	return !p.goRunner() || filepath.IsAbs(p.Executor.Binary.Path)
}

func (e measurementExecution) publish(ctx context.Context, p measurementProfile, step measurementStep) error {
	version := 1
	if p.goRunner() {
		version = 2
	}
	wire, err := jsJSON(struct {
		Version   int             `json:"schemaVersion"`
		ID        string          `json:"id"`
		Profile   json.RawMessage `json:"profile"`
		Case      json.RawMessage `json:"case"`
		Load      json.RawMessage `json:"load"`
		Repeat    int             `json:"repeat"`
		Remaining int64           `json:"remainingTraceBytes"`
	}{version, step.ID, e.Profile, p.Cases[step.Case], p.Loads[step.Load], step.Repeat, step.Remaining})
	if err != nil {
		return err
	}
	body, err := prettyHTTPDocument(wire)
	if err != nil {
		return err
	}
	return publishWorkflowBytes(ctx, filepath.Join(e.Directory, "requests", step.ID+".json"), body)
}

// In-place workflows handle group signals in the adapter and acknowledge
// partial evidence. Its control pipe closes if the task owner disappears.
func workloadSignals() func() {
	signals := make(chan os.Signal, 1)
	// A broken control stdout must allow the owner to stop and reap a live
	// runner before returning its pipe error.
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGPIPE)
	return func() { signal.Stop(signals) }
}

// Monitor the owner during a child process or a large evidence hash. A
// decoded acknowledgement advances exactly one step while EOF cancels work.
func workflowFrames(in *json.Decoder) (context.Context, context.CancelFunc, func(any) error) {
	ctx, cancel := context.WithCancelCause(context.Background())
	return ctx, func() { cancel(context.Canceled) }, readWorkFrames(ctx, cancel, in, nil)
}

// A live attempt may stop new submissions while keeping its control pipe open
// to finish observing an acknowledged task and publish partial results.
func readWorkFrames(ctx context.Context, cancel context.CancelCauseFunc, in *json.Decoder, abort context.CancelFunc) func(any) error {
	frames := make(chan json.RawMessage)
	go func() {
		for {
			var frame json.RawMessage
			if err := in.Decode(&frame); err != nil {
				cancel(err)
				return
			}
			if abort != nil && string(frame) == `"abort-work"` {
				abort()
				continue
			}
			select {
			case frames <- frame:
			case <-ctx.Done():
				return
			}
		}
	}()
	return func(v any) error {
		select {
		case frame := <-frames:
			return json.Unmarshal(frame, v)
		case <-ctx.Done():
			return io.EOF
		}
	}
}

func measurementProtocol(input io.Reader, output io.Writer) error {
	defer workloadSignals()()
	in, out := json.NewDecoder(input), json.NewEncoder(output)
	var exec measurementExecution
	if err := in.Decode(&exec); err != nil {
		return err
	}
	var p measurementProfile
	if !filepath.IsAbs(exec.Directory) || !filepath.IsAbs(exec.Component) || !filepath.IsAbs(exec.Node) || json.Unmarshal(exec.Profile, &p) != nil || p.Cases == nil || p.Loads == nil {
		return errors.New("Invalid workflow measurement snapshot")
	}
	s := measurementSchedule{len(p.Cases), len(p.Loads), p.Repeats, p.ServiceChecks, p.MaxTraceBytes}
	ctx, cancel, read := workflowFrames(in)
	defer cancel()
	exchange := func(step measurementStep, r *measurementReceipt) error {
		if step.Action == "probe" && p.nativeDispatch() {
			return exec.probePhase(ctx, p, step, r, out, read)
		}
		if step.Action == "measure" {
			prep := step
			prep.Action = "prepare"
			if err := out.Encode(prep); err != nil {
				return err
			}
			var ack struct{ Ready bool }
			if err := read(&ack); err != nil {
				return err
			}
			if !ack.Ready {
				return errors.New("Missing measurement preparation acknowledgement")
			}
			if err := exec.publish(ctx, p, step); err != nil {
				return err
			}
			if p.nativeDispatch() {
				// Publishing a request does not authorize a new child once the
				// adapter has observed cancellation. Wait for its live decision.
				launch := step
				launch.Action = "launch"
				if err := out.Encode(launch); err != nil {
					return err
				}
				var approval struct{ Dispatch bool }
				if err := read(&approval); err != nil {
					return err
				}
				if !approval.Dispatch {
					return errors.New("Missing measurement dispatch acknowledgement")
				}
				step.Action = "observe"
				step.ChildError = exec.runChild(ctx, p, step.ID, out)
				if ctx.Err() != nil {
					return io.EOF
				}
				if step.ChildError == nil && !(p.goRunner() && p.Executor.HostIdentityGate) {
					r.Bytes = measuredReceipt(filepath.Join(exec.Directory, "runs", step.ID+".json"))
					if r.Bytes != nil {
						return nil
					}
				}
			}
		}
		if err := out.Encode(step); err != nil {
			return err
		}
		return read(r)
	}
	err := s.run(exchange)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
		return err
	}
	var file *os.PathError
	if errors.As(err, &file) {
		return out.Encode(map[string]any{"action": "file-error", "fault": artifactIO(file.Op, file.Path, file.Err)})
	}
	if err != nil {
		return out.Encode(measurementStep{Action: "failure", Message: err.Error()})
	}
	return out.Encode(measurementStep{Action: "done"})
}
