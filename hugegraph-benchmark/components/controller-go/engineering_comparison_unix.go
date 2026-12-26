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
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var engineeringTarget = regexp.MustCompile(`^target/[0-9]{3}\.json$`)
var engineeringMember = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

const engineeringFreeze = "formal-parameter-freeze"

func engineeringComparison(ctx context.Context, dist string, ref, index evidenceObject, parts []engineeringPart, limit int64) (evidenceObject, error) {
	if limit < 4096 {
		return nil, evIssue("ENGINEERING_COMPARISON_BUDGET")
	}
	gate := evidenceObject{"id": engineeringFreeze, "status": "unknown", "reason": "No formal comparison plan supplied"}
	limits := []string{
		"Parameter freezing and calibration coverage are separate; neither grants performance acceptance",
		"No fine raw-to-host/JVM clock association or whole-host exclusivity is asserted",
		"Source-selection digests bind declared frozen measurement components; binaries are not re-read here",
		"Future preparation must bind the actual runtime to these declarations; no formal execution is evaluated here",
		"Validator/trace counterfactual cost remains unavailable and is not introduced as another engineering gate",
	}
	base := evidenceObject{"gate": gate, "status": "unknown", "mismatches": []any{}, "unknownConditions": []any{}, "methodControlDisclosures": []any{}, "conditions": nil, "evidenceDigests": evidenceObject{}, "limits": limits, "inferenceAccepted": false, "performanceAccepted": false}
	if ref == nil {
		return base, nil
	}
	err := engineeringBind(ctx, dist, ref, index, parts, base, min(limit, 64<<20))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		code := studyFailure(err, "ENGINEERING_COMPARISON_INVALID").code
		status := "failed"
		switch code {
		case "ENGINEERING_COMPARISON_DEADLINE", "ENGINEERING_COMPARISON_CANCELLED":
			return nil, err
		case "COMPARISON_IMPLEMENTATION":
			base["limits"] = append(limits, "Current comparison implementation cannot verify this older plan; its original raw evidence is not classified as invalid")
			status = "unknown"
		case "ENOENT", "ENGINEERING_COMPARISON_WORKER_SPAWN":
			status = "unknown"
		}
		base["status"], gate["status"], gate["reason"] = status, status, code
	} else {
		base["status"], gate["status"], gate["reason"] = "passed", "passed", "Existing comparison verifier passed and exact calibration-index bytes are copied into its frozen target evidence"
		wire, e := jsJSONLine(base, true)
		if e != nil || int64(len(wire)) > limit {
			return nil, evIssue("ENGINEERING_COMPARISON_OUTPUT_BUDGET")
		}
	}
	data, err := jsJSON(base)
	return evDecode(data), err
}

func engineeringSnapshot(ctx context.Context, dir string, limit int64) (studyFiles, error) {
	g := gateChecks{prefix: "ENGINEERING_COMPARISON"}
	lock, err := calibrationRead(ctx, filepath.Join(dir, "plan.lock.json"), min(limit, 1<<20))
	if err != nil {
		return nil, err
	}
	meta := asList(evDecode(lock)["files"])
	g.need(len(meta) > 0 && len(meta) <= 128, "LOCK")
	files := studyFiles{"plan.lock.json": lock}
	used := int64(len(lock))
	for _, v := range meta {
		name := evText(v, "path")
		g.need(engineeringMember.MatchString(name) && localArtifactPath(name) && files[name] == nil && evInt(evAt(v, "bytes"), 0) && evSHA(evAt(v, "sha256")), "LOCK")
		if g.err != nil {
			return nil, g.err
		}
		size := int64(evNumber(v, "bytes"))
		if size > limit-used {
			return nil, evIssue("ENGINEERING_COMPARISON_INPUT_BUDGET")
		}
		raw, problem := calibrationRead(ctx, filepath.Join(dir, name), size)
		if problem != nil && evCode(problem, "") != "CALIBRATION_INPUT_FILE" {
			return nil, problem
		}
		if problem != nil || int64(len(raw)) != size || evidenceSHA(raw) != evAt(v, "sha256") {
			return nil, evIssue("ENGINEERING_COMPARISON_LOCKED_FILE")
		}
		used += size
		files[name] = raw
	}
	members, count := 0, 0
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		members++
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		g.need(members <= 256, "MEMBERS")
		if d.IsDir() {
			g.need(strings.Count(name, "/") < 12, "DEPTH")
		} else {
			g.need(d.Type().IsRegular(), "MEMBER_TYPE")
			g.need(files[name] != nil, "INVENTORY")
			count++
		}
		return g.err
	})
	g.check(err)
	g.need(count == len(files), "INVENTORY")
	return files, g.err
}
func engineeringBind(ctx context.Context, dist string, ref, index evidenceObject, parts []engineeringPart, base evidenceObject, limit int64) error {
	dir, indexPath := asText(ref["planDirectory"]), asText(ref["calibrationIndexFile"])
	raw, err := calibrationRead(ctx, indexPath, min(limit, 8<<20))
	if err != nil {
		return err
	}
	if evidenceSHA(raw) != ref["calibrationIndexSha256"] || !evSame(evDecode(raw), index) {
		return evIssue("ENGINEERING_COMPARISON_INDEX_DIGEST")
	}
	files, err := engineeringSnapshot(ctx, dir, limit)
	if err != nil {
		return err
	}
	if evidenceSHA(files["plan.lock.json"]) != ref["planLockSha256"] {
		return evIssue("ENGINEERING_COMPARISON_PLAN_DIGEST")
	}
	digests := engSelect(ref, "planLockSha256 calibrationIndexSha256")
	base["evidenceDigests"] = digests
	if until, ok := ctx.Deadline(); ok && time.Until(until) <= 100*time.Millisecond {
		return evIssue("ENGINEERING_COMPARISON_DEADLINE")
	}
	checked, err := verifyComparison(ctx, dist, dir)
	if err != nil {
		return err
	}
	verified := evDecode(checked)
	after, err := engineeringSnapshot(ctx, dir, limit)
	if err != nil {
		return err
	}
	for name, data := range files {
		if !bytes.Equal(data, after[name]) {
			return evIssue("ENGINEERING_COMPARISON_INPUT_CHANGED")
		}
	}
	last, err := calibrationRead(ctx, indexPath, int64(len(raw)))
	if err != nil || !bytes.Equal(last, raw) {
		return evIssue("ENGINEERING_COMPARISON_INPUT_CHANGED")
	}
	var targets []evidenceObject
	if json.Unmarshal(files["target-files.json"], &targets) != nil {
		return evIssue("ENGINEERING_COMPARISON_INVALID")
	}
	formal := evidenceObject{"profile": evDecode(files["inputs/profile.source.json"]), "build": evDecode(files["inputs/build.json"]), "settings": evDecode(files["inputs/settings.json"]), "environment": evDecode(files["inputs/environment.json"])}
	frozen := false
	for _, target := range targets {
		name := asText(target["path"])
		if !engineeringTarget.MatchString(name) {
			continue
		}
		data := files[name]
		if target["bytes"] == float64(len(raw)) && target["sha256"] == ref["calibrationIndexSha256"] && bytes.Equal(data, raw) {
			frozen = true
		}
		v := evDecode(data)
		if formal["runtime"] == nil && v["kind"] == "http-comparison-runtime" {
			formal["runtime"] = v
		}
		if formal["sourceSelection"] == nil && engFiles(v, true) != nil {
			formal["sourceSelection"] = v
		}
	}
	if !frozen {
		return evIssue("ENGINEERING_CALIBRATION_INDEX_NOT_FROZEN")
	}
	modes := []string{}
	for _, m := range asObject(evDecode(files["request.json"])["modes"]) {
		modes = append(modes, asText(m))
	}
	slices.Sort(modes)
	formal["modes"] = slices.Compact(modes)
	if err = engineeringCoverage(ctx, base, formal, parts); err != nil {
		return err
	}
	profile := asObject(formal["profile"])
	base["conditions"] = evidenceObject{"modes": formal["modes"], "caseIds": evListField(profile["cases"], "id"), "loads": profile["loads"], "warmupMs": profile["warmupMs"], "durationMs": profile["durationMs"], "runtimeAttachmentPresent": formal["runtime"] != nil, "measurementSourceAttachmentPresent": formal["sourceSelection"] != nil, "declaredObservationTuple": engDeclared(formal)}
	base["verification"] = verified
	digests["planDigest"], digests["contentDigest"] = verified["planDigest"], verified["contentDigest"]
	return nil
}
