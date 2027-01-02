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
	"path/filepath"
	"unicode/utf16"
)

// Reuse is checked against all submitted exploration executions, including
// failed ones. A missing proof leaves independence unknown for every candidate.
type confirmationProofReader struct {
	ctx         context.Context
	root        string
	files       map[string]presetFile
	used, limit int64
	guards      []presetFile
}

func (r *confirmationProofReader) point(doc evidenceObject, dir string) (json.RawMessage, error) {
	id := asText(doc["id"])
	name := "points/" + id + ".json"
	locked, ok := r.files[name]
	unavailable := evIssue("CONFIRMATION_SOURCE_POINT_PROOF_UNAVAILABLE")
	if !ok || locked.Bytes > 32<<20 {
		return nil, unavailable
	}
	data, err := capacityReportRead(r.ctx, filepath.Join(r.root, name), min(32<<20, r.limit))
	if err != nil {
		return nil, err
	}
	r.used += int64(len(data))
	if locked != lockedFile(name, data) {
		return nil, evIssue("CONFIRMATION_SOURCE_REPLAY_CHANGED")
	}
	proof := asObject(evDecode(data)["verification"])
	rows := asList(proof["rows"])
	if proof["planDigest"] != doc["comparisonPlanDigest"] || !evSHA(proof["executionLockSha256"]) || rows == nil || float64(len(rows)) != evNumber(doc, "expectedArms") {
		return nil, unavailable
	}
	for _, v := range rows {
		row := asObject(v)
		if !evidenceFields(row, evidenceObject{"rawVerified": true, "driverVerified": true, "resourcesVerified": true, "runtimeArtifactsConsistent": true}) || !evSHA(row["rawEvidenceSha256"]) {
			return nil, unavailable
		}
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	bound := evIssue("CONFIRMATION_SOURCE_EXECUTION_CHANGED")
	files := []presetFile{}
	var lock, execution, terminal evidenceObject
	for _, f := range []struct {
		name string
		out  *evidenceObject
	}{{"execution.lock.json", &lock}, {"execution.json", &execution}, {"terminal.json", &terminal}} {
		path := filepath.Join(actual, f.name)
		data, err := capacityReportRead(r.ctx, path, 8<<20)
		if err != nil {
			return nil, err
		}
		r.used += int64(len(data))
		*f.out = evDecode(data)
		if f.out == &lock {
			if evidenceSHA(data) != proof["executionLockSha256"] || asList(lock["files"]) == nil {
				return nil, bound
			}
		} else if !evFileMatches(evFind(lock["files"], "path", f.name), data) {
			return nil, bound
		}
		files = append(files, lockedFile(path, data))
	}
	begin, e1 := calibrationTime(execution["registeredMonotonicNs"])
	end, e2 := calibrationTime(terminal["finishedMonotonicNs"])
	incomplete := evIssue("CONFIRMATION_SOURCE_TERMINAL_UNPROVEN")
	receipts := asList(execution["receipts"])
	if execution["planDigest"] != doc["comparisonPlanDigest"] || !matchesString(studyID, execution["executionId"]) || terminal["executionId"] != execution["executionId"] || terminal["planDigest"] != doc["comparisonPlanDigest"] || asText(execution["hostBootId"]) == "" || e1 != nil || e2 != nil || end < begin || receipts == nil || len(receipts) > 4 {
		return nil, incomplete
	}
	for _, item := range receipts {
		run, ok := evAt(item, "runId").(string)
		if !ok || len(utf16.Encode([]rune(run))) > 128 {
			return nil, incomplete
		}
	}
	r.guards = append(r.guards, files...)
	window := evRecord("boot start end", execution["hostBootId"], execution["registeredMonotonicNs"], terminal["finishedMonotonicNs"])
	return evRecord("pointId actualDirectory executionId executionLockSha256 runIds rawManifestSha256s window", id, actual, execution["executionId"], proof["executionLockSha256"], evListField(receipts, "runId"), evListField(rows, "rawEvidenceSha256"), window), nil
}

func (s *confirmationSource) collectIndependence(ctx context.Context, root string, limit int64) (json.RawMessage, error) {
	input, err := capacityReportRead(ctx, s.input, 1<<20)
	if err != nil {
		return nil, err
	}
	if _, err = readCapacityRecords(evView(s.plan), input, false); err != nil {
		return nil, err
	}
	lockRaw, err := capacityReportRead(ctx, filepath.Join(root, "evidence.lock.json"), 8<<20)
	if err != nil {
		return nil, err
	}
	summary, err := capacityReportRead(ctx, filepath.Join(root, "report.json"), 8<<20)
	if err != nil {
		return nil, err
	}
	lock, err := confirmationLock(lockRaw, true)
	if err != nil {
		return nil, err
	}
	digest, err := capacityInventoryDigest(lock.Files)
	if err != nil {
		return nil, err
	}
	plan, report := evDecode(s.plan), evDecode(summary)
	if digest != lock.ContentDigest || evDecode(lockRaw)["planDigest"] != plan["planDigest"] || report["planDigest"] != plan["planDigest"] || report["executionSetSha256"] != evidenceSHA(input) || evidenceSHA(s.inputRaw) != evidenceSHA(input) {
		return nil, evIssue("CONFIRMATION_SOURCE_REPLAY_IDENTITY")
	}
	reader := confirmationProofReader{ctx: ctx, root: root, files: map[string]presetFile{}, used: int64(len(lockRaw) + len(summary) + len(input)), limit: limit, guards: []presetFile{}}
	for _, f := range lock.Files {
		reader.files[f.Path] = f
	}
	executions, unavailable := []json.RawMessage{}, []json.RawMessage{}
	over := evIssue("CONFIRMATION_SOURCE_RECEIPT_BUDGET")
	for _, item := range asList(evDecode(input)["points"]) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := evAt(item, "id")
		proof, err := reader.point(evFind(plan["points"], "id", id), resolveStudyFile(filepath.Dir(s.input), evText(item, "executionDirectory")))
		if err != nil {
			unavailable = append(unavailable, evRecord("pointId reason", id, studyFailure(err, "CONFIRMATION_SOURCE_PROOF_UNAVAILABLE").code))
		} else {
			executions = append(executions, proof)
		}
		if reader.used > limit+(8<<20) {
			return nil, over
		}
	}
	result := evRecord("schemaVersion kind planDigest executionSetSha256 executions unavailable guards inputDirectories scope", 1, "http-capacity-source-independence", plan["planDigest"], evidenceSHA(input), executions, unavailable, reader.guards, s.directories, "fresh-independent-exploration-replay-and-locked-controller-headers; no-cryptographic-attestation")
	raw, err := prettyHTTPDocument(result)
	if err != nil {
		return nil, err
	}
	if len(raw) > 1<<20 {
		return nil, over
	}
	return result, ctx.Err()
}
