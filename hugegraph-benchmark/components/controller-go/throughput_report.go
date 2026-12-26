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

type archiveReportRequest struct {
	Directory   string                `json:"directory"`
	Out         string                `json:"out"`
	Diagnostics string                `json:"diagnostics,omitempty"`
	Input       throughputReportInput `json:"input"`
}
type reportSourceStep struct {
	Action    string              `json:"action"`
	Index     int                 `json:"index"`
	Directory string              `json:"directory,omitempty"`
	Windows   *[]diagnosticWindow `json:"windows,omitempty"`
}
type archiveReportSource func(reportSourceStep, any) error
type reportInitialization struct {
	Receipt json.RawMessage `json:"receipt,omitempty"`
	Issue   string          `json:"issue,omitempty"`
}
type archiveDiagnostics struct {
	TargetDiagnostics json.RawMessage
	Attachments       []throughputAttachment
}
type archiveReportResult struct {
	Status   string `json:"status"`
	JSON     string `json:"reportJson"`
	HTML     string `json:"reportHtml"`
	Accepted bool   `json:"performanceAccepted"`
}

// Compare the published policy and re-create the expected profile before
// reading the probe manifest. A saved "completed" value supplies no proof.
func reportGraphProbe(ctx context.Context, dist, dir string, plan *graphState) (reportInitialization, bool) {
	policy := plan.get("targetInitialization")
	var current struct{ Policy string }
	var catalog struct {
		ThroughputPolicy struct{ Initialization, LegacyInitialization json.RawMessage }
	}
	var limits struct{ MaxTraceBytes int64 }
	raw, err := os.ReadFile(filepath.Join(dist, "command-catalog.json"))
	if err != nil || json.Unmarshal(raw, &catalog) != nil || json.Unmarshal(policy, &current) != nil || decodeReportFields(plan.get("settings"), "maxTraceBytes", &limits) != nil {
		return reportInitialization{}, false
	}
	base := catalog.ThroughputPolicy.Initialization
	if current.Policy == "graph-gremlin-once-v1" {
		base = catalog.ThroughputPolicy.LegacyInitialization
	}
	var standard struct{ MaxTraceBytes int64 }
	spec, err := readGraphState(base)
	if err != nil || json.Unmarshal(base, &standard) != nil {
		return reportInitialization{}, false
	}
	spec.set("maxTraceBytes", min(limits.MaxTraceBytes, standard.MaxTraceBytes))
	same, err := reportInputEqual(policy, spec.wire())
	if err != nil {
		return reportInitialization{}, false
	}
	if !same || string(plan.get("track")) != `"graph"` {
		return reportInitialization{Issue: "Error: Graph initialization policy differs"}, true
	}
	root := filepath.Join(dir, "initialization", "evidence")
	file := filepath.Join(root, "profile.json")
	info, err := os.Stat(file)
	if err != nil {
		fault := artifactIO("stat", file, err)
		if fault.Code != "UNKNOWN" {
			return reportInitialization{Issue: loaderFileDiagnostic(fault)}, true
		}
		return reportInitialization{}, false
	}
	if info.Size() > 4<<20 {
		return reportInitialization{Issue: "Error: Input exceeds 4194304 bytes: " + file}, true
	}
	req := graphQueryProfileRequest{Profile: plan.get("profile"), MaxTraceBytes: spec.get("maxTraceBytes")}
	if json.Unmarshal(policy, &req.Policy) != nil {
		return reportInitialization{}, false
	}
	profile := graphQueryProfile(dist, "initialize", req)
	if !profile.Handled || profile.Error != nil {
		return reportInitialization{}, false
	}
	receipt := graphProbeReceipt(ctx, root, profile.Profile, spec.wire())
	return reportInitialization{Receipt: receipt}, len(receipt) > 0
}

func reportInitState(state *graphState, reading reportInitialization) (json.RawMessage, *reportStageIssue, error) {
	original := state.get("initialization")
	previous := newGraphState()
	if len(original) > 0 && string(original) != "null" {
		var err error
		previous, err = readGraphState(original)
		if err != nil {
			return nil, nil, errProtocolCompatibility
		}
	}
	reason := reading.Issue
	if reason == "" && string(previous.get("status")) != `"completed"` {
		reason = "Error: Initialization did not complete"
	}
	if reason != "" {
		previous.set("status", "failed")
		previous.set("evidenceVerified", false)
		previous.set("error", reason)
		return previous.wire(), &reportStageIssue{json.RawMessage(`"initialization"`), reason}, nil
	}
	doc, err := readGraphState(reading.Receipt)
	if err != nil {
		return nil, nil, err
	}
	if elapsed := previous.get("controllerElapsedMs"); elapsed != nil {
		doc.set("controllerElapsedMs", elapsed)
	} else {
		doc.remove("controllerElapsedMs")
	}
	return doc.wire(), nil, nil
}

func reportGraphCoverage(graph json.RawMessage, cases []json.RawMessage) (json.RawMessage, error) {
	pools := make([]json.RawMessage, 0, len(cases))
	for _, q := range cases {
		var c struct {
			CaseID string
			Rows   []json.RawMessage
		}
		if err := json.Unmarshal(q, &c); err != nil {
			return nil, err
		}
		windows := make([]json.RawMessage, 0, len(c.Rows))
		for _, raw := range c.Rows {
			r, err := readGraphState(raw)
			if err != nil {
				return nil, err
			}
			window := newGraphState()
			for _, k := range []string{"stage", "loadId", "repeat"} {
				if val := r.get(k); val != nil {
					window.set(k, val)
				}
			}
			if args := r.get("parameters"); len(args) > 0 && string(args) != "null" {
				fields, err := readGraphState(args)
				if err != nil {
					return nil, errProtocolCompatibility
				}
				window.assign(fields)
			}
			windows = append(windows, window.wire())
		}
		pools = append(pools, orderedObjectJSON(map[string]any{"caseId": c.CaseID, "windows": windows}, "caseId windows"))
	}
	return orderedObjectJSON(map[string]any{"graph": graph, "pools": pools}, "graph pools"), nil
}

// Only stages verified against the frozen plan contribute measurements. The
// original stage index remains the input identity even if earlier stages failed.
func (s *reportStageReplay) comparisonView(dist, track string, preset json.RawMessage) (json.RawMessage, error) {
	if len(s.Accepted) == 0 {
		return nil, nil
	}
	name := "undefined"
	if preset != nil {
		if string(preset) == "null" {
			name = "null"
		} else if err := json.Unmarshal(preset, &name); err != nil {
			return nil, errProtocolCompatibility
		}
	}
	reporter, err := identifyBuild(filepath.Dir(dist))
	if err != nil {
		return nil, err
	}
	raw, err := jsJSON(reporter)
	if err != nil {
		return nil, err
	}
	label := track + "测量"
	inputs := make([]viewInput, 0, len(s.Accepted))
	for i, index := range s.Accepted {
		in := viewInput{ID: fmt.Sprintf("stage-%d", index), Group: "measurement", Label: &label}
		if err := json.Unmarshal(s.analyses[i], &in.Analysis); err != nil {
			return nil, err
		}
		inputs = append(inputs, in)
	}
	title := track + " " + name + " / closed-loop v0.2"
	view, err := buildComparisonView(inputs, viewOptions{Title: &title}, raw, nil)
	if err != nil {
		return nil, err
	}
	return view.data, nil
}

type archivePublicationError struct{ Fault reportFault }

func (e *archivePublicationError) Error() string { return "Error: " + e.Fault.Message }

func replayThroughputReport(ctx context.Context, dist string, r archiveReportRequest, source archiveReportSource) (archiveReportResult, error) {
	var result archiveReportResult
	doc, err := readGraphState(r.Input.State)
	if err != nil {
		return result, errProtocolCompatibility
	}
	plan, err := readGraphState(r.Input.Plan)
	if err != nil {
		return result, errProtocolCompatibility
	}
	profile, err := readGraphState(plan.get("profile"))
	if err != nil {
		return result, errProtocolCompatibility
	}
	options := throughputPageOptions{Title: r.Input.Title, RequestTimeoutMs: profile.get("requestTimeoutMs")}
	var policy any
	_ = json.Unmarshal(plan.get("targetInitialization"), &policy)
	options.IncludeInitialization = jsTruthy(policy)
	var initialIssue *reportStageIssue
	if options.IncludeInitialization {
		reading, handled := reportGraphProbe(ctx, dist, r.Directory, plan)
		if !handled {
			if err = source(reportSourceStep{Action: "initialization"}, &reading); err != nil {
				return result, err
			}
		}
		var receipt json.RawMessage
		receipt, initialIssue, err = reportInitState(doc, reading)
		if err != nil {
			return result, err
		}
		doc.set("initialization", receipt)
	}
	stages, err := replayReportStages(ctx, r.Directory, r.Input, func(index int, path string) (reportStageReading, error) {
		var reading reportStageReading
		err := source(reportSourceStep{Action: "analyze", Index: index, Directory: path}, &reading)
		return reading, err
	})
	if err != nil {
		return result, err
	}
	var diagnostics archiveDiagnostics
	if r.Diagnostics != "" {
		windows, err := stages.diagnosticWindows()
		if err != nil {
			return result, err
		}
		diagnostics, err = readTargetObservations(ctx, r.Diagnostics, reportInputString(doc.get("planSha256")), windows)
		if errors.Is(err, errProtocolCompatibility) {
			err = source(reportSourceStep{Action: "target-diagnostics", Windows: &windows}, &diagnostics)
		}
		if err != nil {
			return result, err
		}
	}
	view, err := stages.comparisonView(dist, r.Input.Title, doc.get("preset"))
	if err != nil {
		return result, err
	}
	issues := stages.Issues
	if initialIssue != nil {
		issues = append([]reportStageIssue{*initialIssue}, issues...)
	}
	status := "partial"
	if string(doc.get("status")) == `"completed"` && len(issues) == 0 && len(stages.Incomplete) == 0 {
		status = "completed"
	}
	doc.set("evidenceIssues", issues)
	doc.set("stages", stages.Stages)
	doc.set("status", status)
	doc.set("derivedIncomplete", stages.Incomplete)
	doc.set("cases", stages.Cases)
	if string(doc.get("track")) == `"graph"` {
		doc.set("datasetVerification", "reference-declared-target-not-verified-by-this-entry")
		doc.set("propertyValidation", "point identity and label; complete vertex properties are decoded but not independently compared")
		doc.set("referenceScope", "Person/knows projection with independent answers; target import coverage is reported separately from content verification")
		graph := profile.get("graph")
		options.GraphCoverage, err = reportGraphCoverage(graph, stages.Cases)
		if err != nil {
			return result, err
		}
	}
	if graph, err := readGraphState(profile.get("graph")); err == nil && graph.get("imported") != nil {
		if json.Unmarshal(graph.get("imported"), &options.Imported) != nil {
			return result, errProtocolCompatibility
		}
	}
	if len(diagnostics.TargetDiagnostics) > 0 {
		doc.set("targetDiagnostics", diagnostics.TargetDiagnostics)
	}
	doc.set("performanceAccepted", false)
	options.Attachments = diagnostics.Attachments
	pub, fault, err := preparePublication(view, doc.wire(), nil, &options)
	if err != nil {
		return result, err
	}
	if fault != nil {
		return result, &archivePublicationError{*fault}
	}
	out, err := configAbs(r.Out)
	if err != nil {
		return result, err
	}
	receipt, fault, err := pub.publish(ctx, out)
	if fault != nil {
		return result, &archivePublicationError{*fault}
	}
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			return result, &archivePublicationError{reportFault{Code: filesystemCode(err), Message: pe.Error()}}
		}
		return result, fmt.Errorf("Error: %w", err)
	}
	return archiveReportResult{status, receipt.JSON, receipt.Report, false}, nil
}
