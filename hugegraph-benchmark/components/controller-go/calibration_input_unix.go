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
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
)

func calibrationIssue(code string) error {
	code = "CALIBRATION_" + code
	return &studyProblem{code, code}
}

// Study inputs and report artifacts are read once through an immutable,
// size-bounded handle. Never follow a symlink or block on a FIFO.
func calibrationRead(ctx context.Context, path string, cap int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > cap {
		return nil, calibrationIssue("INPUT_FILE")
	}
	buf, err := io.ReadAll(io.LimitReader(cancellableFileReader{ctx, f}, before.Size()+1))
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if int64(len(buf)) != before.Size() || !sameAckFile(before, after) {
		return nil, calibrationIssue("INPUT_CHANGED")
	}
	return buf, nil
}

func calibrationJSON(ctx context.Context, path string, cap int64) (json.RawMessage, error) {
	raw, err := calibrationRead(ctx, path, cap)
	if err != nil {
		return nil, err
	}
	return studyJSON(raw)
}
func studyJSON(raw []byte) (json.RawMessage, error) {
	wire, err := comparisonJSON(raw, "input")
	if err != nil {
		return nil, calibrationIssue("IO_OR_INPUT")
	}
	return wire, nil
}
func calibrationInventory(ctx context.Context, root string, cap int64, excluded string) ([]presetFile, int64, error) {
	items := []presetFile{}
	entries := 0
	var total int64
	var visit func(string, int) error
	visit = func(prefix string, depth int) error {
		if depth > 64 || len(utf16.Encode([]rune(prefix))) > 2048 {
			return calibrationIssue("INVENTORY_DEPTH")
		}
		d, err := os.OpenFile(filepath.Join(root, prefix), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer d.Close()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			batch, err := d.ReadDir(64)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			for _, item := range batch {
				name := filepath.Join(prefix, item.Name())
				if name == excluded {
					continue
				}
				entries++
				if entries > 100000 {
					return calibrationIssue("INVENTORY_COUNT")
				}
				info, err := item.Info()
				if err != nil {
					return err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return calibrationIssue("INVENTORY_SYMLINK")
				}
				if !utf8.ValidString(name) {
					return calibrationIssue("INVENTORY_TYPE")
				}
				if info.IsDir() {
					if err := visit(name, depth+1); err != nil {
						return err
					}
					continue
				}
				if !info.Mode().IsRegular() {
					return calibrationIssue("INVENTORY_TYPE")
				}
				if info.Size() > cap-total {
					return calibrationIssue("BYTE_BUDGET")
				}
				raw, err := calibrationRead(ctx, filepath.Join(root, name), cap-total)
				if err != nil {
					return err
				}
				total += int64(len(raw))
				items = append(items, lockedFile(name, raw))
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
		}
	}
	if err := visit("", 1); err != nil {
		return nil, 0, err
	}
	slices.SortFunc(items, func(a, b presetFile) int {
		return slices.Compare(utf16.Encode([]rune(a.Path)), utf16.Encode([]rune(b.Path)))
	})
	return items, total, nil
}

type calibrationSpec struct {
	wire                                 viewObject
	request, assessment, budgets, policy evidenceObject
	studies                              []evidenceObject
	v2                                   bool
	sourceSHA                            string
}

func validateAcceptancePolicy(v any) error {
	p, ok := loaderFields(v, "id empiricalFalsePositiveCertification", "")
	if !ok {
		return calibrationIssue("ACCEPTANCE_POLICY_FIELDS")
	}
	if p["id"] != "engineering-v1" || p["empiricalFalsePositiveCertification"] != "optional" && p["empiricalFalsePositiveCertification"] != "required" {
		return calibrationIssue("ACCEPTANCE_POLICY")
	}
	return nil
}

func readCalibrationSpec(raw []byte) (*calibrationSpec, error) {
	wire, err := studyJSON(raw)
	if err != nil {
		return nil, err
	}
	var r evidenceObject
	_ = json.Unmarshal(wire, &r)
	s := &calibrationSpec{request: r, v2: r["schemaVersion"] == 2.0, sourceSHA: evidenceSHA(raw)}
	keys := "schemaVersion kind id purpose scenario comparison experiments assessment budgets"
	if s.v2 {
		keys += " acceptancePolicy"
	}
	if _, ok := loaderFields(r, keys, ""); !ok {
		return nil, calibrationIssue("REQUEST_FIELDS")
	}
	if !s.v2 && r["schemaVersion"] != 1.0 || r["kind"] != "http-calibration-request" || !matchesString(comparisonID, r["id"]) || r["purpose"] != "calibration" || r["scenario"] != "repeatability-aa" {
		return nil, calibrationIssue("REQUEST_IDENTITY")
	}
	if s.v2 {
		if err := validateAcceptancePolicy(r["acceptancePolicy"]); err != nil {
			return nil, err
		}
		s.policy = evidenceChild(r, "acceptancePolicy")
	}
	if err := json.Unmarshal(wire, &s.wire); err != nil {
		return nil, err
	}
	cmp, err := readComparisonSpec(s.wire["comparison"])
	if err != nil {
		return nil, err
	}
	if cmp.obj["purpose"] != "calibration" || cmp.obj["comparison"] != "aa" || cmp.modes["A"] != cmp.modes["B"] {
		return nil, calibrationIssue("AA_REQUIRED")
	}
	list := asList(r["experiments"])
	if len(list) < 1 || len(list) > 100 {
		return nil, calibrationIssue("EXPERIMENT_COUNT")
	}
	ids := map[string]bool{}
	for _, entry := range list {
		e, ok := loaderFields(entry, "id orderSeed resampleSeed", "")
		if !ok {
			return nil, calibrationIssue("EXPERIMENT_FIELDS")
		}
		id := asText(e["id"])
		if !comparisonID.MatchString(id) || ids[id] || !validPairedText(e["orderSeed"], 128) || !validPairedText(e["resampleSeed"], 128) {
			return nil, calibrationIssue("EXPERIMENT_IDENTITY")
		}
		ids[id] = true
		s.studies = append(s.studies, e)
	}
	a, ok := loaderFields(r["assessment"], "confidence maximumFamilyFalsePositiveRate minimumExperiments", "")
	if !ok {
		return nil, calibrationIssue("ASSESSMENT_FIELDS")
	}
	confidence, rate := evidenceNumber(a, "confidence"), evidenceNumber(a, "maximumFamilyFalsePositiveRate")
	if !(confidence >= 0.8 && confidence <= 0.999999 && rate > 0 && rate < 0.5 && withinInt(a["minimumExperiments"], 1, 10000)) {
		return nil, calibrationIssue("ASSESSMENT_PARAMETERS")
	}
	b, ok := loaderFields(r["budgets"], "maxPlanBytes maxReportBytes maxReportMilliseconds", "")
	if !ok {
		return nil, calibrationIssue("BUDGET_FIELDS")
	}
	if !withinInt(b["maxPlanBytes"], 1<<20, 512<<20) || !withinInt(b["maxReportBytes"], 1<<20, 512<<20) || !withinInt(b["maxReportMilliseconds"], 1000, 86400000) {
		return nil, calibrationIssue("BUDGET")
	}
	if evidenceNumber(b, "maxReportMilliseconds") < float64(len(list))*max(60000, evidenceNumber(cmp.budgets, "sealAndAnalyzeMs"))+60000 {
		return nil, calibrationIssue("REPORT_TIME_RESERVE")
	}
	if evidenceNumber(b, "maxReportBytes") < 66<<20 {
		return nil, calibrationIssue("REPORT_BYTE_RESERVE")
	}
	s.assessment, s.budgets = a, b
	return s, nil
}
