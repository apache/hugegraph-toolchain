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
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func validateEngineeringInput(input evidenceObject) error {
	g := gateChecks{prefix: "ENGINEERING_INPUT"}
	g.need(evOnly(input, "schemaVersion kind evidence comparison"), "FIELDS")
	g.need(input["schemaVersion"] == 1. && input["kind"] == "http-engineering-acceptance-input", "VERSION")
	evidence := asObject(input["evidence"])
	g.need(evOnly(evidence, strings.Join(engineeringIDs, " ")), "FIELDS")
	for _, id := range append(slices.Clone(engineeringIDs), "comparison") {
		field := evidence[id]
		if id == "comparison" {
			field = input["comparison"]
		}
		if field == nil {
			continue
		}
		paths, sums := "inputFile", "sha256"
		switch id {
		case "aa005":
			paths, sums = "evidenceRoot", ""
		case "repeatabilityAa":
			paths, sums = "planDirectory executionSetFile", "planLockSha256 executionSetSha256"
		case "comparison":
			paths, sums = "planDirectory calibrationIndexFile", "planLockSha256 calibrationIndexSha256"
		}
		row := asObject(field)
		g.need(evOnly(row, strings.TrimSpace(paths+" "+sums)), "FIELDS")
		for _, key := range strings.Fields(paths) {
			g.need(gatePath(row[key]), "PATH")
		}
		for _, key := range strings.Fields(sums) {
			g.need(evSHA(row[key]), "SHA")
		}
		if id == "repeatabilityAa" && evidence["aa005"] != nil && g.err == nil {
			return evIssue("ENGINEERING_AA_EXCLUSIVE")
		}
	}
	return g.err
}

type engineeringRequest struct {
	gateChecks
	ctx                context.Context
	dist, input, out   string
	source             []byte
	snapshot, evidence evidenceObject
	protected          []string
	timeout, limit     int64
}

func (r *engineeringRequest) readInput(path string, cap int64) (evidenceObject, []byte) {
	if r.err != nil {
		return nil, nil
	}
	data, err := calibrationRead(r.ctx, path, cap)
	switch evCode(err, "") {
	case "CALIBRATION_INPUT_FILE":
		r.need(false, "INPUT_BYTES")
	case "CALIBRATION_INPUT_CHANGED":
		r.need(false, "INPUT_CHANGED")
	default:
		r.check(err)
	}
	obj := evDecode(data)
	r.need(obj != nil, "INPUT_JSON")
	return obj, data
}
func (r *engineeringRequest) protect(path string) {
	if r.err != nil {
		return
	}
	actual, err := confirmationCanonical(path)
	r.check(err)
	r.protected = append(r.protected, actual)
}
func (r *engineeringRequest) resolve(row evidenceObject, name string, directory bool) string {
	if r.err != nil {
		return ""
	}
	path := resolveStudyFile(filepath.Dir(r.input), asText(row[name]))
	if directory {
		actual, err := filepath.EvalSymlinks(path)
		r.check(err)
		path = actual
	}
	r.protect(path)
	row[name] = path
	return path
}
func (r *engineeringRequest) readerInput(id string, row evidenceObject) {
	path := r.resolve(row, "inputFile", false)
	data, raw := r.readInput(path, 1<<20)
	r.need(evidenceSHA(raw) == row["sha256"], "EVIDENCE_INPUT_SHA")
	r.need(evStrings(data, "planDirectory executionDirectory"), "READER_INPUT")
	if r.err != nil {
		return
	}
	plan, err := filepath.EvalSymlinks(resolveStudyFile(filepath.Dir(path), asText(data["planDirectory"])))
	r.check(err)
	exec, err := filepath.EvalSymlinks(resolveStudyFile(filepath.Dir(path), asText(data["executionDirectory"])))
	r.check(err)
	r.protect(plan)
	r.protect(exec)
	spec, raw := r.readInput(filepath.Join(exec, "execution-spec.json"), 1<<20)
	r.need(evidenceSHA(raw) == evAt(data, "reference.executionSpecSha256"), "EVIDENCE_SPEC_SHA")
	r.need(gateAbsolute(spec["sourceRoot"]), "INPUT_PATH")
	r.protect(asText(spec["sourceRoot"]))
	if id != "driverHeadroom" {
		return
	}
	runtime, _ := r.readInput(filepath.Join(plan, "runtime-selection.json"), 1<<20)
	settings, _ := r.readInput(filepath.Join(plan, "settings.json"), 1<<20)
	for _, v := range []any{runtime["nodeHome"], settings["distribution"], settings["javaHome"]} {
		r.need(gateAbsolute(v), "INPUT_PATH")
		r.protect(asText(v))
	}
	for _, name := range headroomAssets {
		r.need(gatePath(data[name]), "INPUT_PATH")
		r.protect(resolveStudyFile(filepath.Dir(path), asText(data[name])))
	}
}
func (r *engineeringRequest) prepare() error {
	r.prefix = "ENGINEERING"
	r.need(r.timeout >= 1000 && r.timeout <= 86400000 && r.limit >= 1<<20 && r.limit <= 8<<30, "OPTIONS")
	r.snapshot, r.source = r.readInput(r.input, 1<<20)
	r.check(validateEngineeringInput(r.snapshot))
	if r.err != nil {
		return r.err
	}
	r.evidence = asObject(r.snapshot["evidence"])
	r.protect(r.input)
	for _, id := range engineeringIDs {
		row := asObject(r.evidence[id])
		if row == nil {
			continue
		}
		switch id {
		case "aa005":
			r.resolve(row, "evidenceRoot", true)
		case "repeatabilityAa":
			r.resolve(row, "planDirectory", true)
			set := r.resolve(row, "executionSetFile", false)
			obj, raw := r.readInput(set, 8<<20)
			r.need(evidenceSHA(raw) == row["executionSetSha256"], "EVIDENCE_INPUT_SHA")
			experiments := asList(obj["experiments"])
			r.need(obj["kind"] == "http-calibration-execution-set" && obj["schemaVersion"] == 1. && experiments != nil && len(experiments) <= 10000, "AA_EXECUTION_SET")
			for _, v := range experiments {
				path := evText(v, "executionDirectory")
				r.need(gatePath(path) && validPairedText(path, 2048), "INPUT_PATH")
				r.protect(resolveStudyFile(filepath.Dir(set), path))
				if r.err != nil {
					return r.err
				}
			}
		default:
			r.readerInput(id, row)
		}
		if r.err != nil {
			return r.err
		}
	}
	if cmp := asObject(r.snapshot["comparison"]); cmp != nil {
		r.resolve(cmp, "planDirectory", true)
		r.resolve(cmp, "calibrationIndexFile", false)
	}
	for _, name := range gateProtectedNames {
		path, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(r.dist), name))
		if os.IsNotExist(err) {
			continue
		}
		r.check(err)
		r.protected = append(r.protected, path)
	}
	for _, path := range r.protected {
		r.need(noStudyOverlap(r.out, path), "OUTPUT_OVERLAP")
	}
	if r.err != nil {
		return r.err
	}
	return os.Mkdir(r.out, 0700)
}
func (r *engineeringRequest) unchanged(ctx context.Context) error {
	data, err := calibrationRead(ctx, r.input, 1<<20)
	if err != nil {
		return err
	}
	if evidenceSHA(data) != evidenceSHA(r.source) {
		return evIssue("ENGINEERING_INPUT_CHANGED")
	}
	for _, id := range engineeringIDs {
		if _, ok := engineeringProtocols[id]; !ok {
			continue
		}
		row := asObject(r.evidence[id])
		if row == nil {
			continue
		}
		data, err = calibrationRead(ctx, asText(row["inputFile"]), 1<<20)
		if err != nil {
			return err
		}
		if evidenceSHA(data) != row["sha256"] {
			return evIssue("ENGINEERING_EVIDENCE_INPUT_CHANGED")
		}
	}
	return nil
}
