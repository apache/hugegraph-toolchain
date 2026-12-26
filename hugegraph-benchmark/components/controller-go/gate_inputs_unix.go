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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const calibrationSourceSelection = "2b878425d6b5f9968777a14c3bd1622a6fc3349b7d5f88c139c773556dfde89a"
const headroomCriteria = "71fe2c244e0308d451e2759c06a457d576cf9afb73c526b00dfb978d4b524a0a"

type gateProtocol struct {
	name, code, operation, gate string
	inputLimit                  int64
	reserve, grace              time.Duration
}

var gateProtocols = map[string]gateProtocol{
	"known-regression": {"known-regression", "KNOWN", "aa005-async-end-to-end-p99-v1", "known-regression-detection", 8 << 30, 1200 * time.Millisecond, time.Second},
	"driver-headroom":  {"driver-headroom", "HEADROOM", "http-driver-headroom-002", "driver-headroom", 16 << 30, 4200 * time.Millisecond, 4 * time.Second},
	"observer-cost":    {"observer-cost", "OBSERVER", "http-observer-cost-003", "observer-cost", 32 << 30, 3500 * time.Millisecond, 3 * time.Second},
}

func (p gateProtocol) kind() string              { return "http-" + p.name + "-evidence" }
func (p gateProtocol) failure(code string) error { return evIssue(p.code + "_" + code) }
func (p gateProtocol) limitIssue() error {
	if p.code == "OBSERVER" {
		return p.failure("OUTPUT_BOUND")
	}
	return p.failure("OUTPUT_BYTE_LIMIT")
}

type gateInput struct {
	gateProtocol
	ctx             context.Context
	dist, file, out string
	raw, snapshot   json.RawMessage
	ref             evidenceObject
	plan, execution evidenceRoot
	assets          map[string]string
}

func gatePath(v any) bool {
	return validPairedText(v, 4096) && !strings.ContainsAny(asText(v), "\r\n\x00")
}
func gateAbsolute(v any) bool { return gatePath(v) && filepath.IsAbs(asText(v)) }

var headroomAssets = []string{"assessmentBindingFile", "preDispatchLaunchRecordFile", "controllerStartEvidenceFile"}

func (p gateProtocol) validate(input evidenceObject) error {
	members := "schemaVersion kind operationVersion planDirectory executionDirectory reference"
	refs := "planLockSha256 executionSpecSha256 sourceSelectionSha256"
	code := "INPUT_FIELDS"
	if p.code == "HEADROOM" {
		members += " " + strings.Join(headroomAssets, " ")
		refs += " assessmentCriteriaSha256 assessmentBindingSha256 preDispatchLaunchRecordSha256 controllerStartEvidenceSha256"
		code = "FIELDS"
	}
	ref := asObject(input["reference"])
	if !evOnly(input, members) || !evOnly(ref, refs) {
		return p.failure(code)
	}
	identity := evidenceFields(input, evidenceObject{"schemaVersion": 1., "kind": p.kind() + "-input", "operationVersion": p.operation})
	paths := gatePath(input["planDirectory"]) && gatePath(input["executionDirectory"])
	valid := ref["sourceSelectionSha256"] == calibrationSourceSelection
	for _, v := range ref {
		valid = valid && evSHA(v)
	}
	if p.code == "HEADROOM" {
		if !identity {
			return p.failure("INPUT")
		}
		for _, k := range headroomAssets {
			paths = paths && gatePath(input[k])
		}
		if !paths {
			return p.failure("INPUT_PATH")
		}
		if !valid || ref["assessmentCriteriaSha256"] != headroomCriteria {
			return p.failure("REFERENCE")
		}
	} else if !identity || !paths || !valid {
		return p.failure("INPUT_IDENTITY")
	}
	return nil
}
func (p gateProtocol) read(ctx context.Context, dist, file string) (*gateInput, error) {
	if !gatePath(file) {
		return nil, p.failure("INPUT_PATH")
	}
	actual, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, err
	}
	path := file
	if p.code == "HEADROOM" {
		path = actual
	}
	raw, err := calibrationRead(ctx, path, 1<<20)
	if err != nil {
		return nil, err
	}
	input := evDecode(raw)
	if err = p.validate(input); err != nil {
		return nil, err
	}
	base := filepath.Dir(actual)
	g := &gateInput{gateProtocol: p, ctx: ctx, dist: dist, file: actual, raw: raw, ref: asObject(input["reference"]), assets: map[string]string{}}
	snapshot, err := readGraphState(raw)
	if err != nil {
		return nil, err
	}
	for _, row := range []struct {
		key  string
		dest *evidenceRoot
	}{{"planDirectory", &g.plan}, {"executionDirectory", &g.execution}} {
		path, err := filepath.EvalSymlinks(resolveStudyFile(base, asText(input[row.key])))
		if err != nil {
			return nil, err
		}
		*row.dest = evidenceRoot{ctx, path}
		if p.code != "OBSERVER" {
			snapshot.set(row.key, path)
		}
	}
	if p.code == "HEADROOM" {
		for _, name := range headroomAssets {
			path, err := confirmationCanonical(resolveStudyFile(base, asText(input[name])))
			if err != nil {
				return nil, err
			}
			g.assets[name] = path
			snapshot.set(name, path)
		}
	}
	g.snapshot = snapshot.wire()
	return g, nil
}

var gateProtectedNames = []string{"components", "src", "dist", "node_modules", "benchmarks", "presets", "release", "package.json", "tools", "examples", "docs", "tests-normative", "adapters", "package-lock.json"}

func (g *gateInput) destination(output string) error {
	if !gatePath(output) {
		return g.failure("INPUT_PATH")
	}
	out, err := confirmationCanonical(output)
	if err != nil {
		return err
	}
	spec, err := g.execution.object("execution-spec.json")
	if err != nil {
		return err
	}
	protected := []string{g.file, g.plan.root, g.execution.root}
	selected := []any{spec["sourceRoot"]}
	names := gateProtectedNames
	if g.code == "HEADROOM" {
		names = names[:8]
		runtime, err := g.plan.object("runtime-selection.json")
		if err != nil {
			return err
		}
		settings, err := g.plan.object("settings.json")
		if err != nil {
			return err
		}
		selected = append(selected, runtime["nodeHome"], settings["distribution"], settings["javaHome"])
		for _, name := range headroomAssets {
			protected = append(protected, g.assets[name])
		}
	}
	for _, value := range selected {
		if !gateAbsolute(value) {
			if g.code == "HEADROOM" {
				return g.failure("SELECTED_SOURCE_PATH")
			}
			return g.failure("SOURCE_PATH")
		}
		protected = append(protected, asText(value))
	}
	for _, name := range names {
		protected = append(protected, filepath.Join(filepath.Dir(g.dist), name))
	}
	if !noStudyOverlap(g.plan.root, g.execution.root) {
		if g.code == "OBSERVER" {
			return g.failure("OUTPUT_OVERLAP")
		}
		return g.failure("INPUT_ROOT_OVERLAP")
	}
	for _, path := range protected {
		actual, err := confirmationCanonical(path)
		if err != nil {
			return err
		}
		if !noStudyOverlap(out, actual) {
			return g.failure("OUTPUT_OVERLAP")
		}
	}
	g.out = out
	return nil
}

type gateInventory struct {
	files []presetFile
	bytes int64
}

func (g *gateInput) inventory(root string, limit int64) (gateInventory, error) {
	result := gateInventory{files: []presetFile{}}
	depth, members, maxFile := 20, 32768, int64(256<<20)
	issue := "INPUT_TYPE_OR_BUDGET"
	if g.code == "OBSERVER" {
		depth, members, maxFile = 24, 100000, 512<<20
		issue = "FILE_BOUND"
	}
	buffer := make([]byte, 64<<10)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if err := g.ctx.Err(); err != nil {
			return err
		}
		if path == root {
			if !entry.IsDir() {
				return g.failure(issue)
			}
			return nil
		}
		members--
		if members < 0 {
			return g.failure("INPUT_MEMBERS")
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if strings.Count(name, "/") >= depth {
				return g.failure("INPUT_DEPTH")
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > maxFile || info.Size() > limit-result.bytes {
			return g.failure(issue)
		}
		digest, err := confirmationFileHash(g.ctx, path, info.Size(), buffer)
		if err != nil {
			return g.failure("INPUT_CHANGED")
		}
		result.files = append(result.files, presetFile{name, int(info.Size()), digest})
		result.bytes += info.Size()
		return nil
	})
	return result, err
}

type gateEvidence struct {
	*gateInput
	beforePlan, beforeExecution gateInventory
	budget                      int64
}

func (g *gateInput) freeze() (*gateEvidence, error) {
	s := &gateEvidence{gateInput: g, budget: g.inputLimit}
	if g.code == "HEADROOM" {
		criterion, err := studyRead(g.ctx, filepath.Join(filepath.Dir(g.dist), "presets/http/headroom-engineering-3case-v1.json"), 1<<20)
		if err != nil || evidenceSHA(criterion) != headroomCriteria {
			return nil, g.failure("CRITERIA_CHANGED")
		}
		s.budget -= int64(len(g.raw) + len(criterion))
	}
	var err error
	s.beforePlan, err = g.inventory(g.plan.root, s.budget)
	if err != nil {
		return nil, err
	}
	s.beforeExecution, err = g.inventory(g.execution.root, s.budget-s.beforePlan.bytes)
	return s, err
}

func (s *gateEvidence) recheck() error {
	for _, row := range []struct {
		name, root string
		before     gateInventory
		limit      int64
	}{
		{"PLAN", s.plan.root, s.beforePlan, s.budget}, {"EXECUTION", s.execution.root, s.beforeExecution, s.budget - s.beforePlan.bytes},
	} {
		after, err := s.inventory(row.root, row.limit)
		if err != nil {
			return err
		}
		if !slices.Equal(after.files, row.before.files) {
			return s.failure(row.name + "_CHANGED")
		}
	}
	data, err := calibrationRead(s.ctx, s.file, 1<<20)
	if err != nil || evidenceSHA(data) != evidenceSHA(s.raw) {
		return s.failure("INPUT_CHANGED")
	}
	return s.ctx.Err()
}
func (g *gateInput) references() *graphState {
	v := newGraphState()
	v.set("inputSha256", evidenceSHA(g.raw))
	ref, _ := readGraphState(evView(g.raw)["reference"])
	v.assign(ref)
	return v
}
func (g *gateInput) readerFiles(names ...string) ([]json.RawMessage, error) {
	files := []json.RawMessage{}
	for _, name := range names {
		raw, err := studyRead(g.ctx, filepath.Join(filepath.Dir(g.dist), "components/http", name), 16<<20)
		if err != nil {
			return nil, err
		}
		files = append(files, evRecord("path sha256", name, evidenceSHA(raw)))
	}
	return files, nil
}
func gateIssue(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "DEADLINE"
	}
	return studyFailure(err, err.Error()).code
}
