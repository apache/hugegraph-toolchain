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
	"io"
	"slices"
	"strings"
)

type viewObject map[string]json.RawMessage

func (obj viewObject) copyTo(out *graphState, names string) {
	for _, key := range strings.Fields(names) {
		if raw := obj[key]; raw != nil {
			out.set(key, raw)
		}
	}
}

func (obj viewObject) child(key string) viewObject {
	var value viewObject
	_ = json.Unmarshal(obj[key], &value)
	return value
}

func (obj viewObject) list(key string) ([]json.RawMessage, error) {
	var items []json.RawMessage
	err := json.Unmarshal(obj[key], &items)
	return items, err
}

func viewDefault(raw, fallback json.RawMessage) json.RawMessage {
	if raw == nil || string(raw) == "null" {
		return fallback
	}
	return raw
}

func viewTruthy(raw json.RawMessage) bool {
	switch string(raw) {
	case "", "null", "false", "0", `""`:
		return false
	}
	return true
}

type viewInput struct {
	Directory string          `json:"directory,omitempty"`
	ID        string          `json:"id"`
	Group     string          `json:"group"`
	Label     *string         `json:"label"`
	Round     json.RawMessage `json:"round"`
	Analysis  viewObject      `json:"analysis"`
	Windows   viewObject      `json:"windows"`
}
type viewOptions struct {
	inspect        bool
	Baseline       *string           `json:"baseline,omitempty"`
	Title          *string           `json:"title,omitempty"`
	Events         []json.RawMessage `json:"events"`
	ChangedFactors json.RawMessage   `json:"changedFactors,omitempty"`
}
type viewRun struct {
	raw    json.RawMessage
	fields viewObject
}
type preparedViewInput struct {
	layout  comparisonInput
	cells   []json.RawMessage
	runs    []viewRun
	meta    json.RawMessage
	windows map[string]json.RawMessage
}

func viewConfig(p viewObject, question, load, timing, identities json.RawMessage) json.RawMessage {
	config := newGraphState()
	config.set("question", question)
	if graph := p["graph"]; viewTruthy(graph) {
		config.set("track", "graph")
		config.set("graph", graph)
	}
	config.set("load", load)
	if encoding := p["responseEncoding"]; encoding != nil {
		config.set("encoding", encoding)
	}
	p.copyTo(config, "warmupMs durationMs requestTimeoutMs drainMs maxResponseBytes maxRequestsPerPhase maxTraceBytes serviceChecks")
	executor := p.child("executor")
	config.set("engine", viewDefault(executor["engine"], json.RawMessage(`"node-http"`)))
	config.set("runner", executor.child("binary")["sha256"])
	var driver json.RawMessage
	if viewTruthy(p["executor"]) {
		obj := newGraphState()
		executor.copyTo(obj, "gomaxprocs cpuQuotaCores maxRssBytes maxPendingBytes")
		obj.set("hostIdentityGate", viewDefault(executor["hostIdentityGate"], json.RawMessage("false")))
		driver = obj.wire()
	}
	config.set("driver", driver)
	if timing != nil {
		config.set("timing", timing)
	}
	config.set("runnerIdentities", identities)
	return config.wire()
}

type viewFactor struct{ id, settings json.RawMessage }

func viewFactors(profile viewObject, key string) ([]viewFactor, error) {
	items, err := profile.list(key)
	if err != nil {
		return nil, err
	}
	result := make([]viewFactor, 0, len(items))
	for _, raw := range items {
		o, err := readGraphState(raw)
		if err != nil {
			return nil, err
		}
		id := o.get("id")
		if id == nil {
			return nil, errors.New("Missing comparison " + key + " id")
		}
		o.remove("id")
		result = append(result, viewFactor{id, o.wire()})
	}
	return result, nil
}

func (in viewInput) prepare() (*preparedViewInput, error) {
	p := in.Analysis.child("profile")
	cases, err := viewFactors(p, "cases")
	if err != nil {
		return nil, err
	}
	loads, err := viewFactors(p, "loads")
	if err != nil {
		return nil, err
	}
	runs, err := in.Analysis.list("runs")
	if err != nil {
		return nil, err
	}
	out := &preparedViewInput{layout: comparisonInput{Group: in.Group}}
	if err = json.Unmarshal(p["repeats"], &out.layout.Repeats); err != nil {
		return nil, err
	}
	if in.Windows != nil {
		var runs []viewObject
		if err := json.Unmarshal(in.Windows["runs"], &runs); err != nil {
			return nil, err
		}
		out.windows = make(map[string]json.RawMessage, len(runs))
		for _, w := range runs {
			key := string(w["id"])
			if _, exists := out.windows[key]; !exists {
				out.windows[key] = w["phases"]
			}
		}
	}
	ids := map[string]json.RawMessage{}
	for _, raw := range runs {
		var obj viewObject
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		var run comparisonRun
		if err := decodeReportFields(raw, "caseId loadId correctCompletedInWindowPerSecond correctResponseMs validationMs sent scheduled failed dropped late", &run); err != nil {
			return nil, err
		}
		out.layout.Runs = append(out.layout.Runs, run)
		out.runs = append(out.runs, viewRun{raw, obj})
		identity := viewDefault(obj.child("diagnostics")["runnerIdentity"], json.RawMessage("null"))
		key, err := comparisonDigest(identity)
		if err != nil {
			return nil, err
		}
		ids[key] = identity
	}
	keys := make([]string, 0, len(ids))
	for key := range ids {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	values := make([]json.RawMessage, 0, len(keys))
	for _, key := range keys {
		values = append(values, ids[key])
	}
	identities := joinConfigArray(values)
	for _, q := range cases {
		for _, l := range loads {
			cfg := viewConfig(p, q.settings, l.settings, in.Analysis["timing"], identities)
			hash, err := comparisonDigest(cfg)
			if err != nil {
				return nil, err
			}
			fingerprint, _ := jsJSON(hash)
			key, err := comparisonDigest(joinConfigArray([]json.RawMessage{q.id, l.id, fingerprint}))
			if err != nil {
				return nil, err
			}
			d := comparisonDefinition{key[:16], reportInputString(q.id), reportInputString(l.id), hash}
			out.layout.Cells = append(out.layout.Cells, d)
			out.cells = append(out.cells, orderedObjectJSON(map[string]any{"id": d.ID, "caseId": q.id, "loadId": l.id, "config": cfg, "fingerprint": hash}, "id caseId loadId config fingerprint"))
		}
	}
	meta := newGraphState()
	meta.set("id", in.ID)
	meta.set("group", in.Group)
	meta.set("round", in.Round)
	in.Analysis.copyTo(meta, "rawManifestSha256 target gates verdict")
	meta.set("benchmark", in.Analysis["benchmark"])
	planned := in.Analysis.child("execution")["plannedRuns"]
	if viewDefault(planned, nil) == nil {
		meta.set("plannedRuns", len(cases)*len(loads)*out.layout.Repeats)
	} else {
		meta.set("plannedRuns", planned)
	}
	meta.set("verifiedRuns", len(runs))
	in.Analysis.copyTo(meta, "timing")
	out.meta = meta.wire()
	return out, nil
}

type viewAnnotation struct {
	raw    json.RawMessage
	fields viewObject
}
type viewClocks map[string]*int64

func (in viewInput) hydrate(run viewRun, windows json.RawMessage, annotations []viewAnnotation, clocks viewClocks) (json.RawMessage, error) {
	row, err := readGraphState(run.raw)
	if err != nil {
		return nil, err
	}
	row.set("inputId", in.ID)
	row.set("round", in.Round)
	events := []json.RawMessage{}
	diag := run.fields.child("diagnostics")
	for _, note := range annotations {
		e := note.fields
		if reportInputString(e["inputId"]) != in.ID {
			continue
		}
		if (viewTruthy(e["caseId"]) && string(e["caseId"]) != string(run.fields["caseId"])) ||
			(viewTruthy(e["loadId"]) && string(e["loadId"]) != string(run.fields["loadId"])) ||
			(viewTruthy(e["runId"]) && string(e["runId"]) != string(run.fields["id"])) {
			continue
		}
		association := "operator-supplied annotation"
		if viewTruthy(e["startUtc"]) {
			a, b := clocks[string(diag["startedAt"])], clocks[string(diag["finishedAt"])]
			start, end := clocks[string(e["startUtc"])], clocks[string(viewDefault(e["endUtc"], e["startUtc"]))]
			if a != nil && b != nil && (start == nil || end == nil || *start > *b || *end < *a) {
				continue
			}
			association = "diagnostic-UTC; includes warmup/drain; not causal proof"
		}
		obj, err := readGraphState(note.raw)
		if err != nil {
			return nil, err
		}
		obj.set("association", association)
		events = append(events, obj.wire())
	}
	row.set("events", events)
	if windows != nil {
		var list []viewObject
		if err := json.Unmarshal(windows, &list); err != nil {
			return nil, err
		}
		phases := []json.RawMessage{}
		for _, p := range list {
			obj := newGraphState()
			p.copyTo(obj, "name durationMs")
			var windows []viewObject
			if err := json.Unmarshal(p["windows"], &windows); err != nil {
				return nil, err
			}
			points := make([]json.RawMessage, 0, len(windows))
			for _, window := range windows {
				point := newGraphState()
				window.copyTo(point, "startMs endMs counts")
				metrics := window.child("metrics").child("correctResponseMs")
				metrics.copyTo(point, "p50 p95")
				if v := metrics["count"]; v != nil {
					point.set("samples", v)
				}
				points = append(points, point.wire())
			}
			obj.set("windows", points)
			if v := in.Windows["policy"]; v != nil {
				obj.set("policy", v)
			}
			p.copyTo(obj, "drain")
			phases = append(phases, obj.wire())
		}
		row.set("windows", phases)
	}
	return row.wire(), nil
}

type viewGroup struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Color string `json:"color"`
}

type builtComparison struct {
	data          json.RawMessage
	groups, cells int
}

func inspectComparisonCell(d comparisonDefinition, c comparisonCell) json.RawMessage {
	groups := make([]alignmentGroup, 0, len(c.Groups))
	for _, g := range c.Groups {
		groups = append(groups, alignmentGroup{g.ID, g.Present, g.Expected, len(g.Runs), g.Missing})
	}
	return orderedObjectJSON(map[string]any{"caseId": d.CaseID, "loadId": d.LoadID, "fingerprint": d.Fingerprint, "alignment": c.Alignment, "groups": groups},
		"caseId loadId fingerprint alignment groups")
}

func buildComparisonView(inputs []viewInput, opts viewOptions, reporter json.RawMessage, clocks viewClocks) (*builtComparison, error) {
	groups := []viewGroup{}
	byID := map[string]int{}
	for _, in := range inputs {
		i, ok := byID[in.Group]
		if !ok {
			i = len(groups)
			byID[in.Group] = i
			groups = append(groups, viewGroup{ID: in.Group, Color: reportContract.Colors[i%len(reportContract.Colors)]})
		}
		groups[i].Label = in.Group
		if in.Label != nil {
			groups[i].Label = *in.Label
		}
	}
	baseline := ""
	if len(groups) > 0 {
		baseline = groups[0].ID
	}
	if opts.Baseline != nil {
		baseline = *opts.Baseline
	}
	if _, ok := byID[baseline]; !ok {
		return nil, &archivePublicationError{reportFault{Code: "COMPARE_BASELINE", Message: "Baseline must name an input group"}}
	}
	notes := make([]viewAnnotation, 0, len(opts.Events))
	for _, e := range opts.Events {
		var obj viewObject
		if err := json.Unmarshal(e, &obj); err != nil {
			return nil, err
		}
		notes = append(notes, viewAnnotation{e, obj})
	}
	prepared := make([]*preparedViewInput, len(inputs))
	layoutInputs := make([]comparisonInput, len(inputs))
	meta := make([]json.RawMessage, len(inputs))
	for i, in := range inputs {
		p, err := in.prepare()
		if err != nil {
			return nil, err
		}
		prepared[i], layoutInputs[i], meta[i] = p, p.layout, p.meta
	}
	cells := []json.RawMessage{}
	for _, c := range layoutComparison(layoutInputs) {
		p := prepared[c.Definition[0]]
		if opts.inspect {
			cells = append(cells, inspectComparisonCell(p.layout.Cells[c.Definition[1]], c))
			continue
		}
		row, _ := readGraphState(p.cells[c.Definition[1]])
		measurements := make([]json.RawMessage, 0, len(c.Groups))
		for _, g := range c.Groups {
			runs := make([]json.RawMessage, 0, len(g.Runs))
			for _, ref := range g.Runs {
				p := prepared[ref[0]]
				run := p.runs[ref[1]]
				r, err := inputs[ref[0]].hydrate(run, p.windows[string(run.fields["id"])], notes, clocks)
				if err != nil {
					return nil, err
				}
				runs = append(runs, r)
			}
			metrics := newGraphState()
			for i, m := range reportContract.Metrics {
				metrics.set(m.ID, g.Metrics[i])
			}
			measurements = append(measurements, orderedObjectJSON(map[string]any{"id": g.ID, "runs": runs, "expected": g.Expected, "presentInProfile": g.Present, "missing": g.Missing, "metrics": metrics.wire()}, "id runs expected presentInProfile missing metrics"))
		}
		row.set("groups", measurements)
		row.set("alignment", c.Alignment)
		cells = append(cells, row.wire())
	}
	result := &builtComparison{groups: len(groups), cells: len(cells)}
	if opts.inspect {
		result.data = orderedObjectJSON(map[string]any{
			"dryRun": true, "groups": groups, "inputs": meta, "cells": cells, "events": len(opts.Events), "performanceAccepted": false,
		}, "dryRun groups inputs cells events performanceAccepted")
		return result, nil
	}
	title := "HG-Bench HTTP 对比"
	if opts.Title != nil {
		title = *opts.Title
	}
	if opts.Events == nil {
		opts.Events = []json.RawMessage{}
	}
	result.data = orderedObjectJSON(map[string]any{
		"schemaVersion": 1, "kind": "http-descriptive-comparison", "reportVersion": 2,
		"title": title, "reporter": reporter, "baseline": baseline, "groups": groups, "cells": cells,
		"performanceAccepted": false, "inferenceAccepted": false, "environment": "not-independently-verified",
		"changedFactors": viewDefault(opts.ChangedFactors, json.RawMessage(`["target.build"]`)),
		"events":         opts.Events, "inputs": meta, "definitions": reportContract.Definitions,
	}, "schemaVersion kind reportVersion title reporter baseline groups cells performanceAccepted inferenceAccepted environment changedFactors events inputs definitions")
	return result, nil
}
func comparisonViewProtocol(r io.Reader, w io.Writer) error {
	var req struct {
		Inputs   []viewInput
		Options  viewOptions
		Reporter json.RawMessage
		Clocks   viewClocks
	}
	if err := json.NewDecoder(r).Decode(&req); err != nil {
		return err
	}
	view, err := buildComparisonView(req.Inputs, req.Options, req.Reporter, req.Clocks)
	var fault *archivePublicationError
	if errors.As(err, &fault) {
		return json.NewEncoder(w).Encode(map[string]any{"error": fault.Fault})
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(map[string]json.RawMessage{"view": view.data})
}
