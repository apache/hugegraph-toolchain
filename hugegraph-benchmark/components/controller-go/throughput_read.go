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
	"time"
)

// Raw input is read independently during measurement, cache reuse and final
// report generation. A cached report file cannot substitute for trace replay.
func nativeThroughputRead(dist string, step stageEffect) (stageAcknowledgement, bool, error) {
	var ack stageAcknowledgement
	if step.Action == "calibration-source" {
		fact, ok := step.Fact.(map[string]any)
		if !ok {
			return ack, false, nil
		}
		switch fact["action"] {
		case "file-error":
			fault, ok := fact["fault"].(*artifactFault)
			if !ok {
				return ack, false, nil
			}
			ack.Diagnostic = &cacheDiagnostic{Code: fault.Code, Text: loaderFileDiagnostic(fault)}
			return ack, true, nil
		case "analyze":
			directory, ok := fact["directory"].(string)
			if !ok {
				return ack, false, nil
			}
			step.Directory = directory
		default:
			return ack, false, nil
		}
	} else if step.Action != "read-evidence" && step.Action != "publish-report" {
		return ack, false, nil
	}
	if step.Limits == nil || step.Limits.TimeoutMs < 1 {
		return ack, true, errors.New("Missing throughput reader budget")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(step.Limits.TimeoutMs)*time.Millisecond)
	defer cancel()
	if step.Action == "publish-report" {
		input, err := readThroughputReportInput(step.Directory)
		if err == nil {
			_, err = nativeArchiveReport(ctx, dist, archiveReportRequest{Directory: step.Directory, Out: step.Output, Input: input})
		}
		if err != nil {
			reason := err.Error()
			ack.ReportFailure = &reason
		} else {
			ack.Published = true
		}
		return ack, true, nil
	}
	result, err := readNativeRawStage(ctx, step.Directory, nil)
	if errors.Is(err, errProtocolCompatibility) {
		return ack, false, nil
	}
	if err != nil {
		if step.Action == "calibration-source" {
			ack.Diagnostic = &cacheDiagnostic{Text: "Error: " + err.Error()}
			return ack, true, nil
		}
		return ack, true, err
	}
	var data struct {
		Runs, Verdict, Execution json.RawMessage
		ServiceChecks            []stageCheck
		Profile                  httpConfig
	}
	if err = json.Unmarshal(result.Analysis, &data); err != nil {
		return ack, true, err
	}
	if step.Action == "calibration-source" {
		if len(data.Profile.Loads) == 0 {
			return ack, true, errors.New("Missing calibration load")
		}
		replay := calibrationReplay{WarmupMs: int(data.Profile.WarmupMs), DurationMs: int(data.Profile.DurationMs),
			Rate: int(data.Profile.Loads[0].RatePerSecond), Runs: data.Runs, Graph: data.Profile.Graph}
		if b := data.Profile.Benchmark; b != nil {
			replay.TraversalSource = b.TraversalSource
		}
		for _, raw := range data.Profile.Cases {
			var c struct{ ID string }
			if err = json.Unmarshal(raw, &c); err != nil {
				return ack, true, err
			}
			replay.CaseIDs = append(replay.CaseIDs, c.ID)
		}
		ack.Value, err = jsJSON(replay)
		return ack, true, err
	}
	ack.ServiceChecks = data.ServiceChecks
	ack.Rows, ack.Verdict, ack.Execution, ack.TraceBytes = data.Runs, data.Verdict, data.Execution, result.TraceBytes
	return ack, true, nil
}
