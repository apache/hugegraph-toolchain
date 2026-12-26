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

//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type fixtureRequest struct {
	ProtocolVersion int             `json:"protocolVersion"`
	Kind            string          `json:"kind"`
	Scope           string          `json:"scope"`
	ExperimentID    string          `json:"experimentId"`
	RunID           string          `json:"runId"`
	CaseID          string          `json:"caseId"`
	VariantID       string          `json:"variantId"`
	Block           int             `json:"block"`
	Seed            uint64          `json:"seed"`
	CaseConfig      json.RawMessage `json:"caseConfig"`
	VariantConfig   json.RawMessage `json:"variantConfig"`
}

func fixtureJSON(path string) (json.RawMessage, error) {
	const limit = 8 << 20
	info, err := os.Stat(path)
	if err == nil && info.Size() > limit {
		return nil, &processError{"INPUT_TOO_LARGE", fmt.Sprintf("File exceeds %d bytes", limit)}
	}
	var raw json.RawMessage
	if err == nil {
		err = readBoundedJSON(path, limit, &raw)
	}
	if err != nil {
		return nil, &processError{"INPUT_UNREADABLE", fmt.Sprintf("Cannot read JSON: %s: %s", path, err)}
	}
	return raw, nil
}

func executionResult(path string, req fixtureRequest) (map[string]any, int, error) {
	raw, err := fixtureJSON(path)
	if err != nil {
		return nil, 0, err
	}
	invalid := &processError{"SCHEMA_INVALID", "Schema validation failed: " + path}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return nil, 0, invalid
	}
	_, ok := objectFields(data, []string{"protocolVersion", "kind", "scope", "experimentId", "runId", "caseId", "variantId", "block", "samples", "validation"}, nil)
	samples, listOK := data["samples"].([]any)
	counts, countOK := objectFields(data["validation"], []string{"checked", "failed"}, nil)
	if !ok || data["protocolVersion"] != float64(1) || data["kind"] != "execution" || data["scope"] != req.Scope || !listOK || len(samples) == 0 || len(samples) > 100000 || !countOK || !withinInt(counts["checked"], 1, 1<<53-1) || !withinInt(counts["failed"], 0, 1<<53-1) || !withinInt(data["block"], 0, 1<<53-1) {
		return nil, 0, invalid
	}
	want := []string{req.ExperimentID, req.RunID, req.CaseID, req.VariantID}
	keys := []string{"experimentId", "runId", "caseId", "variantId"}
	for _, key := range keys {
		if !fixtureName(data[key]) {
			return nil, 0, invalid
		}
	}
	failed := 0
	for _, value := range samples {
		s, ok := objectFields(value, []string{"durationMs", "correct"}, nil)
		ms, msOK := s["durationMs"].(float64)
		correct, boolOK := s["correct"].(bool)
		if !ok || !msOK || ms < 0 || !boolOK {
			return nil, 0, invalid
		}
		if !correct {
			failed++
		}
	}
	for i, key := range keys {
		if data[key] != want[i] {
			return nil, 0, &processError{"RESULT_IDENTITY_MISMATCH", "Result " + key + " mismatch"}
		}
	}
	if data["block"] != float64(req.Block) {
		return nil, 0, &processError{"RESULT_IDENTITY_MISMATCH", "Result block mismatch"}
	}
	if counts["checked"] != float64(len(samples)) || counts["failed"] != float64(failed) {
		return nil, 0, &processError{"RESULT_COUNTS_MISMATCH", "Validation counts do not match sample records"}
	}
	return data, failed, nil
}
func (w *experimentWorker) measure(ctx context.Context, doc frozenExperiment, plan experimentPlan) error {
	p := doc.Plan
	schedule := make([]fixtureRequest, 0, plan.TotalRuns)
	for _, cell := range fixtureCells(p.Seed, len(p.Cases), p.Blocks) {
		item, v := p.Cases[cell.Case], p.Variants[cell.Variant]
		schedule = append(schedule, fixtureRequest{1, "execution", doc.Scope, w.id, cell.RunID, item.ID, v.ID, cell.Block, cell.Seed, item.Config, v.Config})
	}
	if err := writeExperimentJSON(filepath.Join(w.dir, "schedule.json"), schedule); err != nil {
		return err
	}
	if err := w.phase("execute"); err != nil {
		return err
	}
	results := make([]json.RawMessage, 0, len(schedule))
	size, failures := 0, 0
	for i, req := range schedule {
		if err := w.verify(ctx, plan); err != nil {
			return err
		}
		dir := filepath.Join(w.dir, "runs", req.RunID)
		input, output := filepath.Join(dir, "request.json"), filepath.Join(dir, "result.json")
		if err := writeExperimentJSON(input, req); err != nil {
			return err
		}
		if err := w.event("run-started", map[string]any{"runId": req.RunID, "caseId": req.CaseID, "variantId": req.VariantID}); err != nil {
			return err
		}
		if err := w.invoke(ctx, doc.Executor, []string{"--request", input, "--output", output}, filepath.Join(dir, "component"), p.Timeout); err != nil {
			return err
		}
		data, n, err := executionResult(output, req)
		if err != nil {
			return err
		}
		compact, err := jsJSON(data)
		if err != nil {
			return err
		}
		size += len(compact)
		if size > 32<<20 {
			return &processError{"EVIDENCE_BUDGET", "Results exceeded 32 MiB MVP budget"}
		}
		results = append(results, compact)
		failures += n
		w.state["completedRuns"] = i + 1
		if err = w.persist(); err != nil {
			return err
		}
		if err = w.event("run-completed", map[string]any{"runId": req.RunID, "validation": data["validation"]}); err != nil {
			return err
		}
	}
	if err := w.active(ctx); err != nil {
		return err
	}
	if err := w.phase("analyze"); err != nil {
		return err
	}
	if err := w.verify(ctx, plan); err != nil {
		return err
	}
	dir := filepath.Join(w.dir, "analysis")
	input, output := filepath.Join(dir, "request.json"), filepath.Join(dir, "result.json")
	if err := writeExperimentJSON(input, map[string]any{"protocolVersion": 1, "kind": "analysis", "scope": doc.Scope, "experimentId": w.id, "planDigest": plan.Digest, "plan": p, "results": results}); err != nil {
		return err
	}
	if err := w.invoke(ctx, doc.Analyzer, []string{"--request", input, "--output", output}, filepath.Join(dir, "component"), p.Timeout); err != nil {
		return err
	}
	if err := w.active(ctx); err != nil {
		return err
	}
	raw, err := fixtureJSON(output)
	if err != nil {
		return err
	}
	card, ok := analysisCard(raw)
	if !ok {
		return &processError{"SCHEMA_INVALID", "Schema validation failed: " + output}
	}
	if card["experimentId"] != w.id || card["planDigest"] != plan.Digest {
		return &processError{"ANALYSIS_IDENTITY_MISMATCH", "Analyzer returned a result for different inputs"}
	}
	if (card["verdict"] == "correctness-failed") != (failures > 0) {
		return &processError{"ANALYSIS_VALIDATION_MISMATCH", "Analyzer disagrees with executor validation counts"}
	}
	w.state["verdict"] = card["verdict"]
	if err := syncBytes(filepath.Join(w.dir, "report.html"), []byte(card["reportHtml"].(string))); err != nil {
		return err
	}
	delete(card, "reportHtml")
	return writeExperimentJSON(filepath.Join(w.dir, "scorecard.json"), card)
}
