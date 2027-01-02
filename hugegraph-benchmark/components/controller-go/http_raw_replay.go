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
	"path/filepath"
	"strconv"
	"strings"
)

// Retain verified in-window counts for study bindings. A second read of an
// unlocked trace would decouple the observation count from the actual rate.
type runAccounting struct {
	successes int
	elapsedMs float64
}
type rawStageResult struct {
	observations map[string]runAccounting
	Analysis     json.RawMessage `json:"analysis"`
	TraceBytes   int64           `json:"traceBytes"`
}

// Unavailable legacy shapes return errProtocolCompatibility so the caller can
// retain that protocol's diagnostics. Integrity failures are terminal evidence.
func readNativeRawStage(ctx context.Context, directory string, windows *archiveWindows) (rawStageResult, error) {
	var result rawStageResult
	root, err := filepath.EvalSymlinks(directory)
	if err != nil || !filepath.IsAbs(root) {
		return result, errProtocolCompatibility
	}
	manifest, ok := readProtocolMetadata(filepath.Join(root, "raw.lock.json"), 8<<20)
	var m struct{ SchemaVersion float64 }
	if !ok || decodeReportFields(manifest, "schemaVersion", &m) != nil || (m.SchemaVersion < 1 || m.SchemaVersion > 3) {
		return result, errProtocolCompatibility
	}
	inv := verifyRawHTTPInventory(ctx, root, manifest)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if inv.File != nil {
		return result, &rawStageFileError{inv.File}
	}
	if inv.Problem != "" {
		return result, errors.New(inv.Problem)
	}
	if !inv.Handled {
		return result, errProtocolCompatibility
	}
	r := runEvidenceReader{root: root, inventory: &inv, windows: windows, observations: make(map[string]runAccounting)}
	result, err = r.replayStage(ctx, false)
	if ctx.Err() != nil {
		return rawStageResult{}, ctx.Err()
	}
	if err == nil && windows != nil && windows.problem != nil {
		return rawStageResult{}, windows.problem
	}
	return result, err
}

type rawStageFileError struct{ fault *artifactFault }

func (e *rawStageFileError) Error() string {
	return strings.TrimPrefix(loaderFileDiagnostic(e.fault), "Error: ")
}

func requireBundle(proof bundleEvidenceReply) error {
	if proof.Problem != "" {
		return errors.New(proof.Problem)
	}
	if !proof.Handled {
		return errProtocolCompatibility
	}
	return nil
}

// The archive owns a single inventory. Every scientific input is opened by its
// declared member name, and the manifest digest is checked again before return.
func (r *runEvidenceReader) replayStage(ctx context.Context, goOnly bool) (rawStageResult, error) {
	var result rawStageResult
	inv := r.inventory
	if inv.TraceBytes == nil || inv.SHA256 == "" {
		return result, errProtocolCompatibility
	}
	raw, p, err := r.object(ctx, "profile.json", 8<<20)
	if err != nil {
		return result, err
	}
	runner := rawRunner{goHTTP: p["schemaVersion"] == 2.0 && evidenceChild(p, "executor")["engine"] == "go-http-v1"}
	if goOnly && !runner.goHTTP {
		return result, errProtocolCompatibility
	}
	r.profile = p
	_, implementation, err := r.object(ctx, "implementation.json", 8<<20)
	if err != nil {
		return result, err
	}
	if !runner.goHTTP {
		runner.nodeSource, err = nodeRunnerSource(implementation)
		if err != nil {
			return result, err
		}
		if p["schemaVersion"] != 1.0 {
			return result, errors.New("Unsupported HTTP profile version/engine")
		}
	}
	var manifest viewObject
	if json.Unmarshal(inv.Manifest, &manifest) != nil {
		return result, errProtocolCompatibility
	}
	var version int
	if json.Unmarshal(manifest["schemaVersion"], &version) != nil {
		return result, errProtocolCompatibility
	}
	if runner.goHTTP != (version == 3) {
		return result, errors.New("Raw profile/manifest engine differs")
	}
	_, registration := inv.members["executor.json"]
	if runner.goHTTP && (!registration || reportInputString(manifest["engine"]) != "go-http-v1") {
		return result, errors.New("Missing Go registration")
	}
	// Non-run unfinished members need the legacy validator's original error
	// ordering; valid partial runs are included in both identity and byte checks.
	for k := range inv.unfinished {
		if !runArtifact(k) {
			return result, errProtocolCompatibility
		}
	}
	if runner.goHTTP {
		if err := requireBundle(r.registration(ctx)); err != nil {
			return result, err
		}
	} else if registration {
		return result, errors.New("Undeclared Go registration")
	}
	gated := runner.goHTTP && jsTruthy(evidenceChild(p, "executor")["hostIdentityGate"])
	if !gated {
		for k := range inv.members {
			if strings.Contains(k, ".json.identity/") {
				return result, errors.New("Undeclared identity gate files")
			}
		}
	}
	if err := r.target(ctx); err != nil {
		return result, err
	}
	if !withinInt(p["maxTraceBytes"], 4096, 1<<30) {
		return result, errors.New("Invalid workflow trace budget")
	}
	if float64(*inv.TraceBytes) > evidenceNumber(p, "maxTraceBytes") {
		return result, errors.New("Workflow trace budget exceeded")
	}
	checks := jsTruthy(p["serviceChecks"])
	if version >= 2 && string(manifest["serviceChecks"]) != strconv.FormatBool(checks) {
		return result, errors.New("Service-check declaration differs")
	}
	if checks && version == 1 {
		return result, errors.New("Service checks require raw protocol v2/v3")
	}
	service, pre, post, err := r.serviceChecks(ctx, checks)
	if err != nil {
		return result, err
	}
	var profile viewObject
	if json.Unmarshal(raw, &profile) != nil {
		return result, errProtocolCompatibility
	}
	var suite json.RawMessage
	if jsTruthy(p["benchmark"]) {
		proof := r.suite(ctx)
		if err := requireBundle(proof); err != nil {
			return result, err
		}
		b, err := readGraphState(profile["benchmark"])
		if err != nil {
			return result, errProtocolCompatibility
		}
		if proof.Answers == nil {
			proof.Answers = []json.RawMessage{}
		}
		b.set("answers", proof.Answers)
		b.set("release", proof.Release)
		b.set("performanceAccepted", false)
		suite = b.wire()
	} else if r.countPrefix("benchmark/") > 0 {
		return result, errors.New("Unbound benchmark evidence")
	}
	if err := r.runInventory(manifest, gated); err != nil {
		return result, err
	}
	rows, err := r.replayRows(ctx, pre, runner)
	if err != nil {
		return result, err
	}
	total := rows.Used + post
	for name, f := range inv.unfinished {
		if strings.HasSuffix(name, ".ndjson") {
			total += f.Bytes
		}
	}
	if total != *inv.TraceBytes {
		return result, errors.New("Workflow trace byte accounting differs")
	}
	analysis, err := r.analysisResult(profile, raw, manifest, service, suite, rows.Rows, runner)
	if err != nil {
		return result, err
	}
	sha, _, err := fileDigestContext(ctx, filepath.Join(r.root, "raw.lock.json"))
	if err != nil {
		return result, errProtocolCompatibility
	}
	if sha != inv.SHA256 {
		return result, errors.New("Evidence manifest changed during analysis")
	}
	return rawStageResult{Analysis: analysis, TraceBytes: total, observations: r.observations}, nil
}

func (r *runEvidenceReader) countPrefix(prefix string) int {
	n := 0
	for k := range r.inventory.members {
		if strings.HasPrefix(k, prefix) {
			n++
		}
	}
	return n
}
func runArtifact(name string) bool {
	return strings.HasPrefix(name, "requests/") || strings.HasPrefix(name, "runs/") || strings.HasPrefix(name, "traces/")
}

func (r *runEvidenceReader) runInventory(manifest viewObject, gated bool) error {
	cases, ok := r.profile["cases"].([]any)
	loads, lok := r.profile["loads"].([]any)
	if !ok || !lok || !withinInt(r.profile["repeats"], 0, maxJSSafeInteger) {
		return errProtocolCompatibility
	}
	planned := float64(len(cases)) * float64(len(loads)) * evidenceNumber(r.profile, "repeats")
	if r.inventory.execution != "" {
		var expected float64
		if json.Unmarshal(manifest.child("execution")["plannedRuns"], &expected) != nil || expected != planned {
			return errors.New("Changed planned run denominator")
		}
	}
	var runs []json.RawMessage
	if json.Unmarshal(manifest["runs"], &runs) != nil || runs == nil || planned > 5120 || float64(len(runs)) > planned || r.inventory.execution != "partial" && float64(len(runs)) != planned {
		return errors.New("Incomplete run inventory")
	}
	id := fmt.Sprintf("r%04d", len(runs)+1)
	for k := range r.inventory.unfinished {
		_, base, _ := strings.Cut(k, "/")
		if !runArtifact(k) || (base != id+".json" && base != id+".ndjson") {
			return errors.New("Unfinished files do not belong to the next planned run")
		}
	}
	per := 3
	if gated {
		per = 7
	}
	n := 0
	for k := range r.inventory.members {
		if runArtifact(k) {
			n++
		}
	}
	if n != len(runs)*per {
		return errors.New("Unexpected run evidence inventory")
	}
	return nil
}

func (r *runEvidenceReader) serviceChecks(ctx context.Context, enabled bool) ([]json.RawMessage, int64, int64, error) {
	service := []json.RawMessage{}
	if !enabled {
		if r.countPrefix("preflight/")+r.countPrefix("postcheck/") > 0 {
			return nil, 0, 0, errors.New("Undeclared service checks")
		}
		return service, 0, 0, nil
	}
	var traces [2]int64
	for i, phase := range []string{"preflight", "postcheck"} {
		value, bytes, err := r.servicePhase(ctx, phase)
		if err != nil {
			return nil, 0, 0, err
		}
		service = append(service, value)
		traces[i] = bytes
	}
	return service, traces[0], traces[1], nil
}

func (r *runEvidenceReader) servicePhase(ctx context.Context, phase string) (json.RawMessage, int64, error) {
	prefix := phase + "/"
	file := prefix + "result.json"
	_, present := r.inventory.members[file]
	var probe map[string]any
	if present {
		var err error
		_, probe, err = r.object(ctx, file, 8<<20)
		if err != nil {
			return nil, 0, err
		}
	}
	if r.inventory.execution == "partial" && !jsTruthy(probe["passed"]) {
		var size int64
		for k, v := range r.inventory.members {
			if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, ".ndjson") {
				size += v.Bytes
			}
		}
		status := "not-completed"
		if present {
			status = "incomplete-or-failed"
		}
		return orderedObjectJSON(map[string]any{"phase": phase, "passed": false, "verified": false, "status": status, "traceBytes": size}, "phase passed verified status traceBytes"), size, nil
	}
	if !present {
		return nil, 0, errors.New("Missing locked service check")
	}
	files, ok := probe["files"].([]any)
	if !ok {
		return nil, 0, errProtocolCompatibility
	}
	names := map[string]bool{file: true}
	for _, item := range files {
		f, ok := item.(map[string]any)
		if !ok {
			return nil, 0, errProtocolCompatibility
		}
		path, ok := f["path"].(string)
		if !ok {
			return nil, 0, errProtocolCompatibility
		}
		name := prefix + path
		if _, ok := r.inventory.members[name]; !ok {
			return nil, 0, errors.New("Missing locked probe evidence")
		}
		names[name] = true
	}
	if len(names) != len(files)+1 || r.countPrefix(prefix) != len(names) {
		return nil, 0, errors.New("Probe file inventory differs")
	}
	cases, ok := r.profile["cases"].([]any)
	if !ok {
		return nil, 0, errProtocolCompatibility
	}
	sums := make([][]string, 0, len(cases))
	for _, v := range cases {
		c, ok := v.(map[string]any)
		if !ok {
			return nil, 0, errProtocolCompatibility
		}
		s, err := caseCheckDigests(c)
		if err != nil {
			return nil, 0, err
		}
		sums = append(sums, s)
	}
	settings, err := jsJSON(sums)
	if err != nil {
		return nil, 0, err
	}
	proof := r.probe(ctx, phase, settings)
	if proof.Code != "" {
		code := directClockFault(proof.Code)
		if suffix, ok := strings.CutPrefix(proof.Problem, proof.Code+" "); ok {
			return nil, 0, fmt.Errorf("%w %s", code, suffix)
		}
		return nil, 0, code
	}
	if proof.Problem != "" {
		return nil, 0, errors.New(proof.Problem)
	}
	if !proof.Handled || proof.Data == nil {
		return nil, 0, errProtocolCompatibility
	}
	data, err := jsJSON(proof.Data)
	return data, proof.Data.TraceBytes, err
}
