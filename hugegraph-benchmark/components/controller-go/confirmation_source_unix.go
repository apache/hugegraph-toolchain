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
	"errors"
	"os"
	"path/filepath"
	"time"
)

// A nomination is trusted only after an independent replay against the original
// execution set. The saved report, its lock and its inputs remain pinned while
// the replay runs. Keep raw bytes separately from the normalized projections.
type confirmationSource struct {
	root, input, reportRoot                                     string
	plan, report, reportLock, inputRaw, reference, independence json.RawMessage
	directories                                                 []string
}

func confirmationPhysical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", presetFileError{artifactIO("lstat", abs, err)}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", confirmationFault("INPUT_SYMLINK", evRecord("path", path))
	}
	return filepath.EvalSymlinks(abs)
}

func invalidConfirmation() error {
	return checkpointFault("HTTP_CONFIRMATION_INPUT_INVALID", "Confirmation input does not satisfy its contract", 2)
}
func confirmationEntry(v any) bool {
	row := asObject(v)
	return evOnly(row, "path bytes sha256") && validPairedText(asText(row["path"]), 4096) && evInt(row["bytes"], 0) && evSHA(row["sha256"])
}

func confirmationLock(raw []byte, report bool) (capacityFileLock, error) {
	lock := capacityFileLock{}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	v := evDecode(raw)
	keys, kind := "schemaVersion kind files contentDigest", "http-capacity-confirmation-lock"
	if report {
		keys += " planDigest"
		kind = "http-capacity-report-lock"
		if !evStrings(v, "planDigest") {
			return lock, invalidConfirmation()
		}
	}
	if !evOnly(v, keys) || v["schemaVersion"] != 1.0 || v["kind"] != kind || !evStrings(v, "contentDigest") || json.Unmarshal(raw, &lock) != nil || lock.Files == nil || len(lock.Files) > 20000 {
		return lock, invalidConfirmation()
	}
	for _, item := range asList(v["files"]) {
		if !confirmationEntry(item) {
			return lock, invalidConfirmation()
		}
	}
	return lock, nil
}

func (s *confirmationSource) review(parent context.Context, dist, base string, request json.RawMessage, proof bool) (problem error) {
	spec := evDecode(request)
	review, explore := asObject(spec["sourceReview"]), asObject(spec["exploration"])
	timeout, limit := int64(evNumber(review, "maxMilliseconds")), int64(evNumber(review, "maxBytes"))
	ctx, stop := context.WithTimeout(parent, time.Duration(timeout)*time.Millisecond)
	defer stop()
	defer func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			problem = confirmationFault("SOURCE_DEADLINE", nil)
		} else if ctx.Err() != nil {
			problem = ctx.Err()
		}
	}()
	var err error
	for _, p := range []struct {
		key  string
		dest *string
	}{{"plan", &s.root}, {"executionSet", &s.input}, {"report", &s.reportRoot}} {
		*p.dest, err = confirmationPhysical(resolveStudyFile(base, asText(explore[p.key])))
		if err != nil {
			return err
		}
	}
	s.reportLock, err = confirmationFile(filepath.Join(s.reportRoot, "evidence.lock.json"))
	if err != nil {
		return err
	}
	lock, err := confirmationLock(s.reportLock, true)
	if err != nil {
		return err
	}
	inventory := confirmationReportInventory{Root: s.reportRoot, Files: lock.Files, Lock: lockedFile("evidence.lock.json", s.reportLock), MaxBytes: limit}
	ok, err := inventory.matches(ctx)
	if err != nil {
		return err
	}
	sum, err := capacityInventoryDigest(lock.Files)
	if err != nil {
		return err
	}
	if !ok || sum != lock.ContentDigest {
		return confirmationFault("REPORT_LOCK", nil)
	}
	s.report, err = confirmationFile(filepath.Join(s.reportRoot, "report.json"))
	if err != nil {
		return err
	}
	report := evDecode(s.report)
	budget := asObject(report["reportBudget"])
	if !withinInt(budget["timeoutMs"], 1000, float64(timeout)) || !withinInt(budget["maxBytes"], 1<<20, float64(limit)) {
		return confirmationFault("SOURCE_REVIEW_BUDGET", nil)
	}
	planFile, lockFile := filepath.Join(s.root, "capacity-plan.json"), filepath.Join(s.root, "capacity.lock.json")
	s.plan, err = confirmationFile(planFile)
	if err != nil {
		return err
	}
	original, err := confirmationFile(lockFile)
	if err != nil {
		return err
	}
	s.inputRaw, err = capacityReportRead(ctx, s.input, 1<<20)
	if err != nil {
		return err
	}
	digest := evDecode(s.plan)["planDigest"]
	if !evSHA(digest) || evDecode(s.reportLock)["planDigest"] != digest || report["planDigest"] != digest {
		return confirmationFault("SOURCE_IDENTITY", nil)
	}

	temp, err := os.MkdirTemp("", "hgbench-confirmation-source-")
	if err != nil {
		return err
	}
	defer func() {
		if e := os.RemoveAll(temp); e != nil && problem == nil {
			problem = e
		}
	}()
	root := filepath.Join(temp, "report")
	_, err = runCapacityReport(ctx, dist, s.root, s.input, root, int64(evNumber(budget, "timeoutMs")), int64(evNumber(budget, "maxBytes")), false)
	if err != nil {
		cause := studyFailure(err, "CAPACITY_REPORT_FAILED")
		return checkpointFault(cause.code, cause.message, 3)
	}
	rebuilt, err := confirmationFile(filepath.Join(root, "report.json"))
	if err != nil {
		return err
	}
	if !bytes.Equal(rebuilt, s.report) {
		return confirmationFault("REPORT_REBUILD_MISMATCH", nil)
	}
	ok, err = inventory.matches(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return confirmationFault("SOURCE_CHANGED", nil)
	}
	for _, file := range []struct {
		path string
		raw  []byte
	}{{planFile, s.plan}, {lockFile, original}, {s.input, s.inputRaw}} {
		data, e := confirmationFile(file.path)
		if e != nil {
			return e
		}
		if !bytes.Equal(data, file.raw) {
			return confirmationFault("SOURCE_CHANGED", nil)
		}
	}
	s.directories = []string{}
	for _, item := range asList(evDecode(s.inputRaw)["points"]) {
		dir, err := confirmationCanonical(resolveStudyFile(filepath.Dir(s.input), evText(item, "executionDirectory")))
		if err != nil {
			return err
		}
		s.directories = append(s.directories, dir)
	}
	if proof {
		s.independence, err = s.collectIndependence(ctx, root, limit)
		if err != nil {
			return err
		}
	}
	a, err := confirmationFile(filepath.Join(s.reportRoot, "implementation.json"))
	if err != nil {
		return err
	}
	b, err := confirmationFile(filepath.Join(root, "implementation.json"))
	if err != nil {
		return err
	}
	s.reference = evRecord("planDirectory executionSet reportDirectory planDigest capacityLockSha256 executionSetSha256 reportLockSha256 reportJsonSha256 originalImplementationSha256 reverifiedImplementationSha256", s.root, s.input, s.reportRoot, digest, evidenceSHA(original), evidenceSHA(s.inputRaw), evidenceSHA(s.reportLock), evidenceSHA(s.report), evidenceSHA(a), evidenceSHA(b))
	return nil
}
