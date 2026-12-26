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

type offlineReportRequest struct {
	Inputs    []viewInput `json:"inputs"`
	Options   viewOptions `json:"options"`
	Single    bool        `json:"single"`
	DryRun    bool        `json:"dryRun"`
	Directory string      `json:"directory,omitempty"`
	Windows   bool        `json:"windows,omitempty"`
	WindowMs  int         `json:"windowMs,omitempty"`
}

type offlineReading struct {
	Analysis json.RawMessage
	Windows  viewObject
	Clocks   viewClocks
}
type comparisonReadStep struct {
	Action  string                `json:"action"`
	Index   int                   `json:"index"`
	Request *offlineReportRequest `json:"request,omitempty"`
}

func reportSelectors(inputs []viewInput, events []json.RawMessage) error {
	if len(events) == 0 {
		return nil
	}
	byID := make(map[string]viewInput, len(inputs))
	for _, in := range inputs {
		byID[in.ID] = in
	}
	cache := map[[2]string]map[string]bool{}
	for _, raw := range events {
		var event viewObject
		if err := json.Unmarshal(raw, &event); err != nil {
			return err
		}
		in, ok := byID[reportInputString(event["inputId"])]
		if !ok {
			return &archivePublicationError{reportFault{Code: "REPORT_INPUT", Message: "Unknown event inputId: " + reportInputString(event["inputId"])}}
		}
		for _, field := range []struct{ selector, list string }{{"caseId", "cases"}, {"loadId", "loads"}, {"runId", "runs"}} {
			id := event[field.selector]
			if !viewTruthy(id) {
				continue
			}
			key := [2]string{in.ID, field.list}
			if cache[key] == nil {
				obj := in.Analysis
				if field.list != "runs" {
					obj = obj.child("profile")
				}
				var records []viewObject
				if err := json.Unmarshal(obj[field.list], &records); err != nil {
					return err
				}
				ids := make(map[string]bool, len(records))
				for _, r := range records {
					ids[string(r["id"])] = true
				}
				cache[key] = ids
			}
			if !cache[key][string(id)] {
				return &archivePublicationError{reportFault{Code: "REPORT_INPUT", Message: "Unknown event " + field.selector + " " + reportInputString(id)}}
			}
		}
	}
	return nil
}

// Freeze input order and paths once, including when a later input requires a
// source reader. Neither the SDK nor the public CLI reopens the comparison
// manifest after reading has started.
func planAndExecuteOffline(ctx context.Context, params json.RawMessage, single bool, source func(comparisonReadStep, any) error) (json.RawMessage, error) {
	req, err := planOfflineReport(params, single)
	bound := false
	if errors.Is(err, errProtocolCompatibility) {
		err = source(comparisonReadStep{Action: "prepare"}, &req)
		bound = err == nil
	}
	if err != nil {
		return nil, err
	}
	return executeOfflineReport(ctx, req, func(step comparisonReadStep, dest any) error {
		if step.Action != "read" {
			return source(step, dest)
		}
		reading, err := readComparisonArchive(ctx, req.Inputs[step.Index], req)
		if !errors.Is(err, errProtocolCompatibility) {
			if err == nil {
				*dest.(*offlineReading) = reading
			}
			return err
		}
		if !bound {
			if err := source(comparisonReadStep{Action: "bind", Request: &req}, &bound); err != nil {
				return err
			}
			if !bound {
				return errors.New("Missing offline reader binding")
			}
		}
		return source(step, dest)
	})
}

func executeOfflineReport(ctx context.Context, req offlineReportRequest, source func(comparisonReadStep, any) error) (json.RawMessage, error) {
	if len(req.Inputs) == 0 || (req.Single && len(req.Inputs) != 1) || (!req.DryRun && !filepath.IsAbs(req.Directory)) {
		return nil, errors.New("Invalid offline report plan")
	}
	// The reader may need the original, immutable plan for a later legacy input.
	req.Inputs = append([]viewInput(nil), req.Inputs...)
	digests := map[string]bool{}
	clocks := viewClocks{}
	var original json.RawMessage
	for i := range req.Inputs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var facts offlineReading
		if err := source(comparisonReadStep{Action: "read", Index: i}, &facts); err != nil {
			return nil, err
		}
		in := &req.Inputs[i]
		if err := json.Unmarshal(facts.Analysis, &in.Analysis); err != nil {
			return nil, err
		}
		in.Windows = facts.Windows
		for k, v := range facts.Clocks {
			clocks[k] = v
		}
		sha := reportInputString(in.Analysis["rawManifestSha256"])
		if digests[sha] {
			return nil, &archivePublicationError{reportFault{Code: "COMPARE_DUPLICATE_RAW",
				Message: fmt.Sprintf("Duplicate raw evidence: %s; each raw manifest may be included once", in.ID),
				Details: orderedObjectJSON(map[string]any{"inputId": in.ID, "sha256": sha}, "inputId sha256"),
			}}
		}
		digests[sha] = true
		if req.Single {
			original = facts.Analysis
		}
	}
	if err := reportSelectors(req.Inputs, req.Options.Events); err != nil {
		return nil, err
	}
	if req.Single {
		in := &req.Inputs[0]
		name := reportInputString(in.Analysis["name"])
		if req.Options.Title == nil || *req.Options.Title == "" {
			req.Options.Title = &name
		}
		label := reportInputString(in.Analysis.child("target")["label"])
		if label == "" {
			label = name
		}
		in.Label = &label
	}
	var reporter json.RawMessage
	if err := source(comparisonReadStep{Action: "reporter"}, &reporter); err != nil {
		return nil, err
	}
	return publishOfflineAnalysis(ctx, req, original, reporter, clocks, func() error {
		var ack bool
		if err := source(comparisonReadStep{Action: "publish"}, &ack); err != nil {
			return err
		}
		if !ack {
			return errors.New("Missing report publication acknowledgement")
		}
		return nil
	})
}

func publishOfflineAnalysis(ctx context.Context, req offlineReportRequest, original, reporter json.RawMessage, clocks viewClocks, admit func() error) (json.RawMessage, error) {
	req.Options.inspect = req.DryRun
	if req.Options.Events == nil {
		req.Options.Events = []json.RawMessage{}
	}
	view, err := buildComparisonView(req.Inputs, req.Options, reporter, clocks)
	if err != nil {
		return nil, err
	}
	if req.DryRun {
		return view.data, nil
	}
	if req.Single {
		analysis, err := readGraphState(original)
		if err != nil {
			return nil, err
		}
		analysis.set("reportVersion", 2)
		analysis.set("reporter", reporter)
		analysis.set("annotations", req.Options.Events)
		analysis.set("reportDefinitions", reportContract.Definitions)
		original = analysis.wire()
	}
	publication, fault, err := preparePublication(view.data, original, nil, nil)
	if err != nil {
		return nil, err
	}
	if fault != nil {
		return nil, &archivePublicationError{*fault}
	}
	if err := admit(); err != nil {
		return nil, err
	}
	receipt, fault, err := publication.publish(ctx, req.Directory)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			return nil, &archivePublicationError{reportFault{Code: filesystemCode(err), Message: pe.Error()}}
		}
		return nil, err
	}
	if fault != nil {
		return nil, &archivePublicationError{*fault}
	}
	return jsJSON(struct {
		comparisonReceipt
		Groups int `json:"groups"`
		Inputs int `json:"inputs"`
		Cells  int `json:"cells"`
	}{receipt, view.groups, len(req.Inputs), view.cells})
}

func offlineReportSDK() int {
	ctx, stop, read := workflowFrames(json.NewDecoder(os.Stdin))
	defer stop()
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	var request struct {
		offlineReportRequest
		Parameters json.RawMessage
	}
	if read(&request) != nil {
		return 1
	}
	source := func(step comparisonReadStep, dest any) error {
		_, err := exchangeWorkflowFact(out.Encode, read, step, dest)
		return err
	}
	var data json.RawMessage
	var err error
	if request.Parameters == nil {
		data, err = executeOfflineReport(ctx, request.offlineReportRequest, source)
	} else {
		data, err = planAndExecuteOffline(ctx, request.Parameters, request.Single, source)
	}
	var fault *archivePublicationError
	if errors.As(err, &fault) {
		raw, _ := jsJSON(map[string]any{"error": fault.Fault})
		return writeSDKResult(out, raw, nil)
	}
	raw, _ := jsJSON(map[string]json.RawMessage{"data": data})
	return writeSDKResult(out, raw, err)
}
