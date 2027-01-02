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
	"os"
	"path/filepath"
)

type probeCaseResult struct {
	ID     string          `json:"id"`
	CaseID json.RawMessage `json:"caseId,omitempty"`
	OK     bool            `json:"ok"`
}

type probeReport struct {
	Version  int               `json:"schemaVersion"`
	Engine   string            `json:"engine,omitempty"`
	Kind     string            `json:"kind"`
	Phase    string            `json:"phase"`
	Passed   bool              `json:"passed"`
	Cases    []probeCaseResult `json:"cases"`
	Files    []httpAttachment  `json:"files"`
	Bytes    int64             `json:"traceBytes"`
	Accepted bool              `json:"performanceAccepted"`
	Scope    string            `json:"scope"`
}

func newProbeReport(p measurementProfile, phase string) probeReport {
	result := probeReport{
		Version: 1, Kind: "http-service-probe", Phase: phase, Passed: true,
		Cases: []probeCaseResult{}, Files: []httpAttachment{},
		Scope: "HTTP protocol/complete-answer reachability only; actual build/mode/environment require independent proof",
	}
	if p.goRunner() {
		result.Version, result.Engine = 2, "go-http-v1"
	}
	return result
}

func probeRequest(profile, item json.RawMessage, id, phase string, remaining int64, version int) (json.RawMessage, error) {
	return jsJSON(struct {
		Version   int             `json:"schemaVersion,omitempty"`
		Profile   json.RawMessage `json:"profile"`
		Case      json.RawMessage `json:"case"`
		Load      json.RawMessage `json:"load"`
		ID        string          `json:"id"`
		Repeat    int             `json:"repeat"`
		Phase     string          `json:"probePhase"`
		Remaining int64           `json:"remainingTraceBytes"`
	}{version, profile, item, json.RawMessage(`{"id":"probe-one","model":"closed","concurrency":1}`), id, 0, phase, remaining})
}

func (r *probeReport) record(ctx context.Context, dir string, p measurementProfile, step measurementStep, receipt measurementReceipt) error {
	if receipt.Bytes == nil || *receipt.Bytes < 0 {
		return errors.New("Invalid service probe trace byte count")
	}
	var item struct{ ID json.RawMessage }
	if err := json.Unmarshal(p.Cases[step.Case], &item); err != nil {
		return err
	}
	r.Passed = receipt.Passed
	r.Bytes += *receipt.Bytes
	r.Cases = append(r.Cases, probeCaseResult{step.ID, item.ID, receipt.Passed})
	result := step.ID + ".json"
	names := []string{step.ID + ".ndjson", result}
	if p.goRunner() {
		names = append(names, step.ID+".request.json")
		if p.Executor.HostIdentityGate {
			for _, gate := range []string{"ready.json", "ready-release.json", "finished.json", "finished-release.json"} {
				names = append(names, result+".identity/"+gate)
			}
		}
	}
	for _, name := range names {
		sum, size, err := fileDigestContext(ctx, filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		r.Files = append(r.Files, httpAttachment{name, sum, size})
	}
	return nil
}

// The owner admits a phase once. Retain the v1 in-process Node probe and use
// the registered native process for v2. Each response is observed before the
// next request can start. A failed case is included in the phase evidence.
func (e measurementExecution) probePhase(ctx context.Context, p measurementProfile, phase measurementStep, total *measurementReceipt, out *json.Encoder, read func(any) error) error {
	phase.Action = "probe-open"
	if err := out.Encode(phase); err != nil {
		return err
	}
	var admission struct{ Start bool }
	if err := read(&admission); err != nil {
		return err
	}
	report := newProbeReport(p, phase.Phase)
	total.Bytes, total.Passed = &report.Bytes, true
	if !admission.Start {
		return nil
	}
	err := e.probeCases(ctx, p, phase, &report, func(dir string, step measurementStep, receipt *measurementReceipt) error {
		if err := out.Encode(step); err != nil {
			return err
		}
		if !p.goRunner() {
			return read(receipt)
		}
		var approval struct{ Dispatch bool }
		if err := read(&approval); err != nil {
			return err
		}
		if !approval.Dispatch {
			return errors.New("Missing probe dispatch acknowledgement")
		}
		return e.runGoProbeCase(ctx, p, dir, step, receipt, out, read)
	})
	if err != nil {
		return err
	}
	total.Passed = report.Passed
	if err := out.Encode(struct {
		Action string           `json:"action"`
		Phase  string           `json:"phase"`
		Files  []httpAttachment `json:"files"`
	}{"probe-finished", phase.Phase, report.Files}); err != nil {
		return err
	}
	return read(&struct{}{})
}

func (e measurementExecution) probeCases(ctx context.Context, p measurementProfile, phase measurementStep, report *probeReport, dispatch func(string, measurementStep, *measurementReceipt) error) error {
	dir := filepath.Join(e.Directory, phase.Phase)
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	for index := range p.Cases {
		id := fmt.Sprintf("p%04d", index+1)
		step := measurementStep{Action: "probe-case", Phase: phase.Phase, ID: id, Case: index, Remaining: phase.Remaining - report.Bytes}
		var receipt measurementReceipt
		if err := dispatch(dir, step, &receipt); err != nil {
			return err
		}
		if err := report.record(ctx, dir, p, step, receipt); err != nil {
			return err
		}
		if !report.Passed {
			break
		}
	}
	wire, err := jsJSON(report)
	if err != nil {
		return err
	}
	if _, err = publishHTTPReceipt(ctx, filepath.Join(dir, "result.json"), wire); err != nil {
		return err
	}
	return nil
}

// The adapter authorizes each dispatch against its current cancellation state.
func (e measurementExecution) runGoProbeCase(ctx context.Context, p measurementProfile, dir string, step measurementStep, receipt *measurementReceipt, out *json.Encoder, read func(any) error) error {
	wire, err := probeRequest(e.Profile, p.Cases[step.Case], step.ID, step.Phase, step.Remaining, 2)
	if err != nil {
		return err
	}
	request := filepath.Join(dir, step.ID+".request.json")
	if _, err := publishHTTPReceipt(ctx, request, wire); err != nil {
		return err
	}
	result := filepath.Join(dir, step.ID+".json")
	step.ChildError = e.runFiles(ctx, p, request, filepath.Join(dir, step.ID+".ndjson"), result, out)
	if err := ctx.Err(); err != nil {
		return err
	}
	if step.ChildError == nil {
		*receipt = readProbeReceipt(result)
		if receipt.Bytes != nil {
			return nil
		}
	}
	if read == nil {
		if step.ChildError != nil {
			return errors.New(step.ChildError.Message)
		}
		return fmt.Errorf("Invalid Go probe result: %s", step.ID)
	}
	// Preserve the source diagnostic without repeating the request.
	step.Action = "probe-observe"
	if err := out.Encode(step); err != nil {
		return err
	}
	return read(receipt)
}
