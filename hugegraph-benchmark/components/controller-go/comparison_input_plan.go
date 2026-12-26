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
	"regexp"
	"slices"
	"strings"
	"time"
)

var reportID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func reportInputError(message string) error {
	return &archivePublicationError{reportFault{Code: "REPORT_INPUT", Message: message}}
}

func reportFields(raw json.RawMessage, where, fields string) (viewObject, error) {
	var obj viewObject
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, reportInputError(where + " must be an object")
	}
	keys := strings.Fields(fields)
	for key := range obj {
		if !slices.Contains(keys, key) {
			return nil, reportInputError(where + ": unknown fields (accepted: " + strings.Join(keys, ", ") + ")")
		}
	}
	return obj, nil
}

// Decode only after checking the file type and size. Report errors omit
// the "SyntaxError:" prefix used by the other command inputs.
func reportSpecFile(file string) (json.RawMessage, error) {
	info, err := os.Stat(file)
	if err != nil {
		f := artifactIO("stat", file, err)
		if f.Code == "UNKNOWN" {
			return nil, errProtocolCompatibility
		}
		return nil, reportInputError("Cannot read JSON " + file + ": " + strings.TrimPrefix(loaderFileDiagnostic(f), "Error: "))
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, reportInputError("JSON must be a regular file <=1 MiB: " + file)
	}
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	f, err := openEvidenceInput(real)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return nil, errProtocolCompatibility
	}
	b, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(b) > 1<<20 || unpairedJSONSurrogate(b) {
		return nil, errProtocolCompatibility
	}
	doc, err := reportInputJSON(b)
	if err != nil {
		if message := jsonDiagnostic(b); message != "" {
			return nil, reportInputError("Cannot read JSON " + file + ": " + message)
		}
	}
	return doc, err
}

func resolveReportPath(base, path string) (string, error) {
	if needsDriveContext(path) || strings.ContainsRune(path, '\x00') {
		return "", errProtocolCompatibility
	}
	if base == "" || filepath.IsAbs(path) {
		return configAbs(path)
	}
	return configAbs(filepath.Join(base, path))
}

func reportSpecification(opts viewObject, single bool) (viewObject, string, error) {
	if single {
		group := map[string]any{"id": "run", "runs": []any{map[string]any{"id": "run", "path": opts["directory"]}}}
		groups, _ := jsJSON([]any{group})
		return viewObject{"title": opts["title"], "baseline": json.RawMessage(`"run"`), "groups": groups}, "", nil
	}
	var pairs []string
	if raw := opts["input"]; raw != nil && json.Unmarshal(raw, &pairs) != nil {
		return nil, "", errProtocolCompatibility
	}
	if file := reportInputString(opts["manifest"]); file != "" {
		if len(pairs) != 0 {
			return nil, "", reportInputError("Use --manifest or --input, not both")
		}
		path, err := resolveReportPath("", file)
		if err != nil {
			return nil, "", err
		}
		raw, err := reportSpecFile(path)
		if err != nil {
			return nil, "", err
		}
		spec, err := reportFields(raw, "manifest", "title baseline groups changedFactors eventsFile")
		return spec, filepath.Dir(path), err
	}
	if len(pairs) == 0 {
		return nil, "", reportInputError("Provide --manifest or repeated --input group=path")
	}
	type run struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	}
	type group struct {
		ID   string `json:"id"`
		Runs []run  `json:"runs"`
	}
	groups := []group{}
	indices := map[string]int{}
	for i, item := range pairs {
		key, path, ok := strings.Cut(item, "=")
		if !ok || key == "" || path == "" {
			return nil, "", reportInputError("--input requires group=path")
		}
		if !reportID.MatchString(key) {
			return nil, "", reportInputError("Group must be 1–64 ASCII letters/digits/._- and start with a letter/digit")
		}
		j, ok := indices[key]
		if !ok {
			j = len(groups)
			indices[key] = j
			groups = append(groups, group{ID: key})
		}
		groups[j].Runs = append(groups[j].Runs, run{fmt.Sprintf("input-%d", i+1), path})
	}
	list, err := jsJSON(groups)
	return viewObject{"groups": list}, "", err
}

func reportGroups(spec viewObject, base string, minimum int) ([]viewInput, error) {
	groups, err := spec.list("groups")
	if err != nil || len(groups) < minimum || len(groups) > 8 {
		return nil, reportInputError("Use 2–8 groups (one for http report)")
	}
	if title := spec["title"]; title != nil && !referenceText(reportInputString(title), 1, 160) {
		return nil, reportInputError("title must contain 1–160 characters")
	}
	if factors := spec["changedFactors"]; factors != nil {
		var list []string
		if json.Unmarshal(factors, &list) != nil || list == nil || len(list) > 16 {
			return nil, reportInputError("Invalid changedFactors")
		}
		for _, f := range list {
			if !referenceText(f, 1, 160) {
				return nil, reportInputError("Invalid changedFactors")
			}
		}
	}
	seenGroups, seenIDs := map[string]bool{}, map[string]bool{}
	var inputs []viewInput
	for _, raw := range groups {
		g, err := reportFields(raw, "group", "id label runs")
		if err != nil {
			return nil, err
		}
		id := reportInputString(g["id"])
		if !reportID.MatchString(id) || seenGroups[id] {
			return nil, reportInputError("Group IDs must be valid and unique")
		}
		seenGroups[id] = true
		label := id
		if v := g["label"]; v != nil {
			label = reportInputString(v)
			if !referenceText(label, 1, 80) {
				return nil, reportInputError("Group label must contain 1–80 characters")
			}
		}
		items, err := g.list("runs")
		if err != nil || len(items) < 1 || len(items) > 32 {
			return nil, reportInputError("Each group requires 1–32 runs")
		}
		for _, item := range items {
			r, err := reportFields(item, "run", "id path round")
			if err != nil {
				return nil, err
			}
			runID := reportInputString(r["id"])
			if !reportID.MatchString(runID) || seenIDs[runID] {
				return nil, reportInputError("Run IDs must be valid and unique")
			}
			seenIDs[runID] = true
			path := reportInputString(r["path"])
			if !referenceText(path, 1, 4096) {
				return nil, reportInputError("Each run needs its raw directory path")
			}
			if round := r["round"]; round != nil && !referenceText(reportInputString(round), 1, 64) {
				return nil, reportInputError("Invalid round label")
			}
			directory, err := resolveReportPath(base, path)
			if err != nil {
				return nil, err
			}
			inputs = append(inputs, viewInput{ID: runID, Group: id, Label: &label, Round: r["round"], Directory: directory})
		}
	}
	if len(inputs) > 32 {
		return nil, reportInputError("At most 32 raw inputs are supported; split comparisons")
	}
	return inputs, nil
}

// Only unambiguous UTC ISO instants are evaluated here. Date.parse also
// accepts host-dependent strings, which retain the original source semantics.
var reportUTC = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$`)

func reportMillis(raw json.RawMessage) (int64, bool) {
	s := reportInputString(raw)
	if !reportUTC.MatchString(s) {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t.UnixMilli(), err == nil
}

func readReportEvents(file string, inputs []viewInput) ([]json.RawMessage, error) {
	if file == "" {
		return []json.RawMessage{}, nil
	}
	raw, err := reportSpecFile(file)
	if err != nil {
		return nil, err
	}
	var events []json.RawMessage
	if json.Unmarshal(raw, &events) != nil || events == nil || len(events) > 256 {
		return nil, reportInputError("events must be an array of at most 256 annotations")
	}
	for _, raw := range events {
		e, err := reportFields(raw, "event", "inputId kind message source startUtc endUtc caseId loadId runId")
		if err != nil {
			return nil, err
		}
		id := reportInputString(e["inputId"])
		if !slices.ContainsFunc(inputs, func(in viewInput) bool { return in.ID == id }) {
			if id == "" {
				return nil, errProtocolCompatibility
			}
			return nil, reportInputError("Unknown event inputId: " + id)
		}
		if !referenceText(reportInputString(e["message"]), 1, 2000) || !referenceText(reportInputString(e["source"]), 1, 1024) {
			return nil, reportInputError("Each event requires a message and source reference")
		}
		if kind := e["kind"]; kind != nil && !referenceText(reportInputString(kind), 1, 64) {
			return nil, reportInputError("Invalid event kind")
		}
		for _, k := range []string{"caseId", "loadId", "runId"} {
			if e[k] != nil && !reportID.MatchString(reportInputString(e[k])) {
				return nil, reportInputError("Invalid event " + k)
			}
		}
		var start, end int64
		for _, k := range []string{"startUtc", "endUtc"} {
			if e[k] == nil {
				continue
			}
			s := reportInputString(e[k])
			if !referenceText(s, 1, 40) || !strings.HasSuffix(s, "Z") {
				return nil, reportInputError("Invalid event " + k + "; use UTC ending Z")
			}
			millis, ok := reportMillis(e[k])
			if !ok {
				return nil, errProtocolCompatibility
			}
			if k == "startUtc" {
				start = millis
			} else {
				end = millis
			}
		}
		if e["endUtc"] != nil && (e["startUtc"] == nil || end < start) {
			return nil, reportInputError("Event endUtc requires startUtc and must not precede it")
		}
	}
	return events, nil
}

func planOfflineReport(raw json.RawMessage, single bool) (req offlineReportRequest, err error) {
	var opts viewObject
	if json.Unmarshal(raw, &opts) != nil {
		return req, errProtocolCompatibility
	}
	req.Single = single
	req.DryRun = viewTruthy(opts["dryRun"])
	req.Windows = viewTruthy(opts["windows"])
	req.WindowMs = 1000
	out := reportInputString(opts["out"])
	if !req.DryRun && !referenceText(out, 1, 4096) {
		return req, reportInputError("--out is required unless --dry-run is used")
	}
	if v := opts["windowMs"]; v != nil && (string(v) == "null" || json.Unmarshal(v, &req.WindowMs) != nil || req.WindowMs < 1 || req.WindowMs > 300000) {
		return req, reportInputError("window-ms must be an integer in 1..300000")
	}
	spec, base, err := reportSpecification(opts, single)
	if err != nil {
		return req, err
	}
	minimum := 2
	if single {
		minimum = 1
	}
	req.Inputs, err = reportGroups(spec, base, minimum)
	if err != nil {
		return req, err
	}
	baseline := req.Inputs[0].Group
	if v := viewDefault(opts["baseline"], spec["baseline"]); viewDefault(v, nil) != nil {
		baseline = reportInputString(v)
	}
	if !slices.ContainsFunc(req.Inputs, func(in viewInput) bool { return in.Group == baseline }) {
		return req, reportInputError("Baseline must name an input group")
	}
	eventFile := reportInputString(opts["events"])
	if eventFile != "" && viewTruthy(spec["eventsFile"]) {
		return req, reportInputError("Choose CLI --events or manifest eventsFile")
	}
	if v := spec["eventsFile"]; v != nil && !referenceText(reportInputString(v), 1, 4096) {
		return req, reportInputError("Invalid eventsFile")
	}
	if eventFile != "" {
		eventFile, err = resolveReportPath("", eventFile)
	} else if name := reportInputString(spec["eventsFile"]); name != "" {
		eventFile, err = resolveReportPath(base, name)
	}
	if err != nil {
		return req, err
	}
	req.Options.Events, err = readReportEvents(eventFile, req.Inputs)
	if err != nil {
		return req, err
	}
	req.Options.Baseline = &baseline
	if v := viewDefault(opts["title"], spec["title"]); v != nil {
		title := reportInputString(v)
		req.Options.Title = &title
	}
	req.Options.ChangedFactors = spec["changedFactors"]
	if !req.DryRun {
		req.Directory, err = resolveReportPath("", out)
	}
	return req, err
}

func reportEvidenceAt(path string) (string, error) {
	var found []string
	for _, dir := range []string{path, filepath.Join(path, "evidence"), filepath.Join(path, "output")} {
		name := filepath.Join(dir, "raw.lock.json")
		info, err := os.Stat(name)
		if err != nil {
			code := filesystemCode(err)
			if code == "ENOENT" || code == "ENOTDIR" {
				continue
			}
			return "", &rawStageFileError{artifactIO("stat", name, err)}
		}
		if info.Mode().IsRegular() {
			real, err := filepath.EvalSymlinks(dir)
			if err != nil {
				return "", errProtocolCompatibility
			}
			found = append(found, real)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("Expected one raw.lock.json in %s, evidence/ or output/; found %d", path, len(found))
	}
	return found[0], nil
}

func readComparisonArchive(ctx context.Context, in viewInput, req offlineReportRequest) (offlineReading, error) {
	var result offlineReading
	directory, err := reportEvidenceAt(in.Directory)
	cause := "REPORT_INPUT"
	if err == nil {
		var stage rawStageResult
		var windows *archiveWindows
		if req.Windows {
			if req.WindowMs < 1 || req.WindowMs > 300000 {
				return result, errProtocolCompatibility
			}
			windows = &archiveWindows{policy: arrivalPolicy{req.WindowMs, 100, 1000}, runs: []json.RawMessage{}}
		}
		stage, err = readNativeRawStage(ctx, directory, windows)
		cause = "RAW_VERIFICATION"
		if err == nil {
			clocks, err := comparisonArchiveClocks(stage.Analysis, req.Options.Events)
			if err != nil {
				return result, err
			}
			return offlineReading{Analysis: stage.Analysis, Windows: windows.view(), Clocks: clocks}, nil
		}
	} else {
		directory = in.Directory
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if errors.Is(err, errProtocolCompatibility) {
		return result, err
	}
	var clock directClockFault
	if errors.As(err, &clock) {
		cause = clock.Error()
	}
	var file *rawStageFileError
	if errors.As(err, &file) {
		cause = file.fault.Code
	}
	return result, &archivePublicationError{reportFault{Code: "REPORT_EVIDENCE", Message: fmt.Sprintf("Input %s (%s): %s", in.ID, directory, err),
		Details: orderedObjectJSON(map[string]any{"inputId": in.ID, "cause": cause}, "inputId cause")}}
}

func comparisonArchiveClocks(analysis json.RawMessage, events []json.RawMessage) (viewClocks, error) {
	clocks := viewClocks{}
	remember := func(raw json.RawMessage) error {
		if viewDefault(raw, nil) == nil {
			return nil
		}
		ms, ok := reportMillis(raw)
		if !ok {
			return errProtocolCompatibility
		}
		clocks[string(raw)] = &ms
		return nil
	}
	for _, raw := range events {
		var event viewObject
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		for _, key := range []string{"startUtc", "endUtc"} {
			if err := remember(event[key]); err != nil {
				return nil, err
			}
		}
	}
	if len(clocks) == 0 {
		return nil, nil
	}
	var rows struct {
		Runs []struct{ Diagnostics viewObject }
	}
	if err := json.Unmarshal(analysis, &rows); err != nil {
		return nil, err
	}
	for _, r := range rows.Runs {
		for _, key := range []string{"startedAt", "finishedAt"} {
			if err := remember(r.Diagnostics[key]); err != nil {
				return nil, err
			}
		}
	}
	return clocks, nil
}
