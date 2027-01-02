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
	"strings"
	"time"
)

const engineeringIndexFile = "calibration-evidence-index.json"
const engineeringReportKind = "http-engineering-acceptance-report"

func (r *engineeringRequest) implementation(ctx context.Context) ([]presetFile, error) {
	files := []presetFile{}
	for _, name := range strings.Fields("engineering-acceptance.mjs engineering-aa005.mjs engineering-aa-current.mjs engineering-comparison.mjs known-regression-evidence.mjs headroom-evidence.mjs headroom002-contract.mjs observer-cost-evidence.mjs observer003-contract.mjs") {
		path := "components/http/" + name
		data, err := calibrationRead(ctx, filepath.Join(filepath.Dir(r.dist), path), 1<<20)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, lockedFile(path, data))
	}
	// Keep the historical protocol anchors and identify the binary that
	// performed the verification, without changing portable index bytes.
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	hash, n, err := fileDigestContext(ctx, exe)
	if err != nil {
		return nil, err
	}
	name, err := filepath.Rel(filepath.Dir(r.dist), exe)
	if err != nil || !localArtifactPath(name) {
		name = filepath.Base(exe)
	}
	return append(files, presetFile{name, int(n), hash}), nil
}
func (r *engineeringRequest) remaining(ctx context.Context) (int64, error) {
	inv, err := engineeringInventory(ctx, r.out, r.limit, false)
	return r.limit - inv.bytes, err
}
func (r *engineeringRequest) save(ctx context.Context, name string, data []byte) error {
	left, err := r.remaining(ctx)
	if err != nil {
		return err
	}
	if int64(len(data)) > left {
		return evIssue("ENGINEERING_OUTPUT_BYTES")
	}
	return publishWorkflowBytes(ctx, filepath.Join(r.out, name), data)
}
func (r *engineeringRequest) rebuild(id string, row evidenceObject, until time.Time) (engineeringPart, evidenceObject, error) {
	var p engineeringPart
	var cert evidenceObject
	if err := r.ctx.Err(); err != nil {
		return p, nil, err
	}
	child := "rebuild-" + id
	dir := filepath.Join(r.out, child)
	remaining, err := r.remaining(r.ctx)
	if err != nil {
		return p, nil, err
	}
	switch id {
	case "aa005":
		p, cert, err = aa005Check(r.ctx, asText(row["evidenceRoot"]), 2<<30)
	case "repeatabilityAa":
		p, cert, err = currentAA(r.ctx, row, dir, until, remaining-(256<<10))
	default:
		ms, limit := time.Until(until).Milliseconds(), (remaining-(256<<10))/2
		if limit < 1<<20 || ms < 1500 {
			return p, nil, evIssue("ENGINEERING_REBUILD_RESERVE")
		}
		protocol := gateProtocols[engineeringProtocols[id]]
		file := asText(row["inputFile"])
		if _, err = protocol.run(r.ctx, r.dist, file, dir, ms, limit); err != nil {
			return p, nil, err
		}
		result := evidenceRoot{r.ctx, dir}
		report, raw, err := result.document("report.json", 16<<20)
		if err != nil {
			return p, nil, err
		}
		var conditions evidenceObject
		if evAt(report, "verification.valid") == true {
			conditions, err = engineeringConditions(r.ctx, file, id, asObject(report["references"]))
			if err != nil {
				return p, nil, err
			}
		}
		data, err := calibrationRead(r.ctx, file, 1<<20)
		if err != nil {
			return p, nil, err
		}
		if evidenceSHA(data) != row["sha256"] {
			return p, nil, evIssue("ENGINEERING_EVIDENCE_INPUT_CHANGED")
		}
		lock, err := result.bytes("report.lock.json", 1<<20)
		if err != nil {
			return p, nil, err
		}
		p = engineeringReader(id, report, conditions)
		return p, evidenceObject{"id": id, "directory": child, "reportSha256": evidenceSHA(raw), "reportLockSha256": evidenceSHA(lock)}, nil
	}
	if err != nil {
		return p, nil, err
	}
	if p.ID != id || p.Gates["repeatability-aa"] == nil {
		return p, nil, evIssue("ENGINEERING_AA_PROTOCOL")
	}
	return p, evidenceObject{"id": id, "method": p.Method, "empiricalCertification": cert}, nil
}

func engineeringFailure(err error, fallback string) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "ENGINEERING_DEADLINE"
	}
	if errors.Is(err, context.Canceled) {
		return "ENGINEERING_CANCELLED"
	}
	return studyFailure(err, fallback).code
}
func (r *engineeringRequest) run(parent context.Context) (reply json.RawMessage, problem error) {
	start := time.Now()
	deadline := start.Add(time.Duration(r.timeout) * time.Millisecond)
	until := deadline.Add(-min(5*time.Second, time.Duration(r.timeout)*time.Millisecond/3))
	// Reserve a bounded finish window even if the last child is cancelled.
	work, cancel := context.WithDeadline(parent, until)
	defer cancel()
	finish, stop := context.WithDeadline(context.WithoutCancel(parent), deadline)
	defer stop()
	r.ctx = work
	if err := r.prepare(); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(r.out, "report.lock.json")
	defer func() {
		if problem == nil {
			return
		}
		_ = os.Remove(lockPath)
		body, _ := engineeringEncode(evidenceObject{"schemaVersion": 1, "kind": "http-engineering-acceptance-partial", "status": "unknown", "error": engineeringFailure(problem, "ENGINEERING_ERROR"), "engineeringAccepted": false, "qualificationAccepted": false, "performanceAccepted": false})
		_ = r.save(finish, "partial.json", body)
	}()
	snapshot, err := engineeringEncode(r.snapshot)
	if err != nil {
		return nil, err
	}
	if err = r.save(work, "input.json", snapshot); err != nil {
		return nil, err
	}
	parts := []engineeringPart{}
	issues, rebuilds := []evidenceObject{}, []evidenceObject{}
	empirical := evidenceObject{"status": "unknown", "accepted": false}
	for _, id := range engineeringIDs {
		row := asObject(r.evidence[id])
		if row == nil {
			parts = append(parts, missingEngineeringPart(id, "evidence-not-provided"))
			continue
		}
		p, rebuild, err := r.rebuild(id, row, until)
		if err == nil {
			_, err = r.remaining(work)
		}
		if err != nil {
			code := engineeringFailure(err, "ENGINEERING_REBUILD_FAILED")
			issues = append(issues, evidenceObject{"id": id, "code": code})
			p = missingEngineeringPart(id, code)
		} else {
			rebuilds = append(rebuilds, rebuild)
			if cert := asObject(rebuild["empiricalCertification"]); cert != nil {
				empirical = cert
			}
		}
		parts = append(parts, p)
	}
	indexRaw, err := engineeringEncode(engineeringIndex(parts))
	if err != nil {
		return nil, err
	}
	if err = r.save(finish, engineeringIndexFile, indexRaw); err != nil {
		return nil, err
	}
	var comparison evidenceObject
	if ref := asObject(r.snapshot["comparison"]); ref != nil {
		left, err := r.remaining(finish)
		if err != nil {
			return nil, err
		}
		comparison, err = engineeringComparison(work, r.dist, ref, evDecode(indexRaw), parts, left)
		if err != nil {
			code := engineeringFailure(err, "ENGINEERING_COMPARISON_FAILED")
			issues = append(issues, evidenceObject{"id": "comparison", "code": code})
			comparison = evidenceObject{"status": "unknown", "mismatches": []any{}, "unknownConditions": []any{code}, "limits": []any{}}
		}
	}
	if err = r.unchanged(finish); err != nil {
		return nil, err
	}
	decision, coverage := engineeringProjection(parts, comparison)
	implementation, err := r.implementation(finish)
	if err != nil {
		return nil, err
	}
	partial := len(issues) > 0 || work.Err() != nil
	if partial {
		decision["accepted"] = false
		if decision["status"] == "passed" {
			decision["status"] = "unknown"
		}
	}
	indexSHA := evidenceSHA(indexRaw)
	budgets := evidenceObject{"timeoutMs": r.timeout, "maxBytes": r.limit, "elapsedMs": float64(time.Since(start)) / float64(time.Millisecond), "inputCaps": "AA2GiB; independent readers retain their existing input caps; maxBytes covers new output and temporary files only"}
	report := evidenceObject{"schemaVersion": 1, "kind": engineeringReportKind, "engineering": decision, "coverage": coverage,
		"contributions": parts, "comparison": comparison, "rebuilds": rebuilds, "implementation": implementation, "sourceInputSha256": evidenceSHA(r.source), "calibrationIndexSha256": indexSHA,
		"issues": issues, "partial": partial, "cancelled": parent.Err() != nil, "empiricalCertification": empirical, "limits": engineeringLimits, "budgets": budgets, "qualificationAccepted": false, "performanceAccepted": false}
	body, err := engineeringEncode(report)
	if err != nil {
		return nil, err
	}
	if err = r.save(finish, "report.json", body); err != nil {
		return nil, err
	}
	if err = r.save(finish, "report.html", engineeringHTML(evDecode(body))); err != nil {
		return nil, err
	}
	if work.Err() != nil {
		return nil, evIssue(engineeringFailure(work.Err(), "ENGINEERING_DEADLINE"))
	}
	inv, err := engineeringInventory(finish, r.out, r.limit, false)
	if err != nil {
		return nil, err
	}
	lock, err := engineeringEncode(evidenceObject{"schemaVersion": 1, "kind": engineeringReportKind + "-lock", "files": inv.files, "contentDigest": evHash(inv.files), "calibrationIndexSha256": indexSHA, "qualificationAccepted": false, "performanceAccepted": false})
	if err != nil {
		return nil, err
	}
	if inv.bytes+int64(len(lock)) > r.limit {
		return nil, evIssue("ENGINEERING_OUTPUT_BYTES")
	}
	if err = publishWorkflowBytes(finish, lockPath, lock); err != nil {
		return nil, err
	}
	if work.Err() != nil {
		return nil, evIssue(engineeringFailure(work.Err(), "ENGINEERING_DEADLINE"))
	}
	return evRecord("kind directory reportJson reportHtml reportLock calibrationIndex engineeringAccepted performanceAccepted qualificationAccepted", engineeringReportKind, r.out, filepath.Join(r.out, "report.json"), filepath.Join(r.out, "report.html"), lockPath, filepath.Join(r.out, engineeringIndexFile), decision["accepted"], false, false), nil
}
