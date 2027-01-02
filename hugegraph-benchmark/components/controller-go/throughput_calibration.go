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
	"io"
	"os"
	"path/filepath"
	"time"
)

var errCalibrationSource = errors.New("Calibration source rejected the evidence")

type cacheDiagnostic struct{ Code, Text string }

func (d *cacheDiagnostic) Error() string { return d.Text }

func (p *throughputProgress) recordCalibration(action string, effect throughputEffect) (progressReply, error) {
	if p.finalized || p.calibration == nil {
		return progressReply{}, errors.New("Missing active calibration binding")
	}
	source := calibrationSource(func(fact, dest any) error {
		step := stageEffect{Action: "calibration-source", Operation: action, Fact: fact}
		if f, ok := fact.(map[string]any); ok && f["action"] == "analyze" {
			budget, err := p.timeBudget("reader", false, time.Now())
			if err != nil {
				return err
			}
			step.Limits = budget.Limits
		}
		ack, err := effect(step)
		if err != nil {
			return err
		}
		if ack.Failed {
			return errCalibrationSource
		}
		if ack.Diagnostic != nil {
			return ack.Diagnostic
		}
		return json.Unmarshal(ack.Value, dest)
	})
	if action == "check-calibration" {
		// Failure to create the destination is a run error. A missing, stale or
		// unverifiable record triggers the two fresh calibration measurements.
		dir := filepath.Dir(p.calibration.File)
		if err := os.MkdirAll(dir, 0700); err != nil {
			// A dangling link or intermediate file has platform-specific
			// recursive mkdir diagnostics. Reopening the same directory is idempotent.
			err = source(map[string]any{"action": "cache-directory", "file": dir}, &struct{}{})
			if errors.Is(err, errCalibrationSource) {
				return progressReply{}, nil
			}
			if err != nil {
				return progressReply{}, err
			}
		}
		var record json.RawMessage
		var err error
		if string(p.doc.get("refreshCalibration")) == "true" {
			err = errors.New("explicit-refresh-requested")
		} else {
			record, err = p.calibration.check(source)
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, errCalibrationSource) {
				return progressReply{}, err
			}
			reason := "Error: " + err.Error()
			var file *os.PathError
			var diagnostic *cacheDiagnostic
			if errors.As(err, &file) {
				// V8 supplies the original platform-specific error string.
				fault := artifactIO(file.Op, file.Path, file.Err)
				diagErr := source(map[string]any{"action": "file-error", "fault": fault}, &struct{}{})
				if diagErr != nil && !errors.As(diagErr, &diagnostic) {
					return progressReply{}, diagErr
				}
				reason = loaderFileDiagnostic(fault)
				if fault.Code == "ENOENT" {
					return progressReply{}, nil
				}
			} else {
				errors.As(err, &diagnostic)
			}
			if diagnostic != nil {
				if diagnostic.Code == "ENOENT" {
					return progressReply{}, nil
				}
				reason = diagnostic.Text
			}
			raw, _ := jsJSON(reason)
			return progressReply{}, p.apply(progressEvent{Action: "cache-miss", Reason: raw})
		}
		return progressReply{CacheHit: true}, p.apply(progressEvent{Action: "cache-hit", Record: record})
	}
	p.stopProvider()
	record, err := p.newCalibrationRecord(source)
	if errors.Is(err, errCalibrationSource) {
		return progressReply{}, nil
	}
	if err != nil {
		var path *os.PathError
		var problem *configProblem
		if errors.As(err, &path) || errors.As(err, &problem) {
			return progressReply{}, err
		}
		return progressReply{}, invalidConfig("THROUGHPUT_CACHE", err.Error())
	}
	return progressReply{Used: p.used}, p.apply(progressEvent{Action: "calibrated", Record: record})
}

// Use only verified rows already checkpointed by this attempt.
func (p *throughputProgress) newCalibrationRecord(source calibrationSource) (json.RawMessage, error) {
	binding := p.calibration
	request := calibrationFinishRequest{Key: binding.Key, ProviderRoot: filepath.Join(p.directory, "calibration-provider"), Graph: len(binding.Graph) > 0, Identity: binding.Identity}
	if len(p.stages) != len(binding.Representatives) {
		return nil, errors.New("Invalid calibration representative count")
	}
	for i, raw := range p.stages {
		var stage struct {
			Stage, Status, RawDirectory, Verdict string
			CaseIDs                              []string
			Loads                                []struct{ RatePerSecond int }
			Rows                                 json.RawMessage
		}
		if err := json.Unmarshal(raw, &stage); err != nil {
			return nil, err
		}
		if stage.Stage != "calibration" || stage.Status != "completed" || stage.Verdict == "" || stage.Verdict == "partial" || len(stage.CaseIDs) != 1 || len(stage.Loads) != 1 || len(stage.Rows) == 0 {
			return nil, errors.New("Incomplete calibration stage evidence")
		}
		rep := binding.Representatives[i]
		if stage.CaseIDs[0] != rep.CaseID || stage.Loads[0].RatePerSecond != rep.Rate {
			return nil, errors.New("Calibration representative differs from the plan")
		}
		request.Probes = append(request.Probes, calibrationProbe{CaseID: rep.CaseID, Rate: rep.Rate, RawDirectory: stage.RawDirectory, Runs: stage.Rows})
	}
	result, err := request.finish(source)
	if err != nil {
		return nil, err
	}
	return jsJSON(result)
}

// A cache miss admits exactly the two probes in the frozen calibration plan.
// Each must have a verified receipt before the owner publishes their record.
func (p *throughputProgress) runCalibration(ctx, work context.Context, root string, profile json.RawMessage, event progressEvent, effect throughputEffect) (progressReply, error) {
	if !filepath.IsAbs(root) || p.calibration == nil || len(p.stages) != 0 || p.providerAttempted || p.finalized || string(p.doc.get("calibration")) != "null" {
		return progressReply{}, errors.New("Cannot start another throughput calibration")
	}
	failed := false
	checked := func(step stageEffect) (stageAcknowledgement, error) {
		ack, err := effect(step)
		failed = ack.Failed
		return ack, err
	}
	result, err := p.recordCalibration("check-calibration", checked)
	if err != nil || failed || result.CacheHit {
		result.CalibrationReady = result.CacheHit
		return result, err
	}
	// The frozen graph profile already contains its verified request pools.
	// An HTTP profile can select a subset, so use its verified full suite.
	if len(p.calibration.Graph) != 0 {
		var pool struct{ Cases []json.RawMessage }
		if err := json.Unmarshal(profile, &pool); err != nil {
			return progressReply{}, err
		}
		event.Cases = pool.Cases
	}
	cases := make(map[string]json.RawMessage, len(event.Cases))
	for _, raw := range event.Cases {
		var c struct{ ID string }
		if json.Unmarshal(raw, &c) != nil || c.ID == "" || cases[c.ID] != nil {
			return progressReply{}, errors.New("Invalid calibration case set")
		}
		cases[c.ID] = raw
	}
	for _, rep := range p.calibration.Representatives {
		if cases[rep.CaseID] == nil {
			return progressReply{}, errors.New("Missing calibration case: " + rep.CaseID)
		}
	}
	result, err = p.startProvider(work, profile, event)
	if err != nil || result.ProviderFailure != "" {
		return result, err
	}
	defer p.stopProvider()
	var provider struct{ Endpoint string }
	if json.Unmarshal([]byte(result.ProviderLine), &provider) != nil || provider.Endpoint == "" {
		return progressReply{}, errors.New("Missing calibration provider endpoint")
	}
	for _, rep := range p.calibration.Representatives {
		prepare := stagePreparation{Case: cases[rep.CaseID], Stage: "calibration", Rate: rep.Rate, Endpoint: provider.Endpoint}
		result, err = p.executeStage(ctx, root, progressEvent{Prepare: &prepare, Cancelled: event.Cancelled || work.Err() != nil}, checked)
		if err != nil || failed || result.CompletedStage == nil || result.CompletedStage.Partial {
			return result, err
		}
	}
	result, err = p.recordCalibration("finish-calibration", checked)
	result.CalibrationReady = err == nil && !failed
	return result, err
}
