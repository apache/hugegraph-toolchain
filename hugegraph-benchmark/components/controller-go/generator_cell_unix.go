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
	"bufio"
	"context"
	"encoding/json"
	"math"
	"path/filepath"
)

type generatorCell struct {
	arm              generatorArm
	item             suiteCase
	encoding, status string
	issues           []string
	p99              float64
	fields           *graphState
}

func generatorWire(ctx context.Context, path, encoding string, variant evidenceObject) (json.RawMessage, error) {
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(cancellableFileReader{ctx, f})
	count := 0
	for scanner.Scan() {
		var sample struct {
			CompleteResponse             bool
			Bytes                        int
			BodySHA256, ResponseEncoding string
		}
		if len(scanner.Bytes()) >= 65536 || json.Unmarshal(scanner.Bytes(), &sample) != nil {
			return nil, generatorFailure("wire trace line bound")
		}
		if !sample.CompleteResponse {
			continue
		}
		if float64(sample.Bytes) != variant["bytes"] || sample.BodySHA256 != variant["sha256"] || sample.ResponseEncoding != encoding {
			return nil, generatorFailure("fixed wire bytes/encoding differ")
		}
		count++
	}
	if err = scanner.Err(); err != nil {
		return nil, err
	}
	return evRecord("completeResponses wireSha256 bytesPerResponse encoding", count, variant["sha256"], variant["bytes"], encoding), nil
}

func generatorTolerance(a, b float64, reference bool) (json.RawMessage, bool) {
	if math.IsNaN(a) || math.IsNaN(b) {
		return evRecord("differenceMs budgetMs passed", nil, nil, nil), false
	}
	limit := math.Min(a, b)
	if reference {
		limit = a
	}
	budget := math.Max(1, 0.1*limit)
	diff := math.Abs(a - b)
	return evRecord("differenceMs budgetMs passed", diff, budget, diff <= budget), diff <= budget
}

func generatorWarmup(run json.RawMessage) ([]json.RawMessage, bool) {
	phases := evDecode(run)["phases"]
	result := []json.RawMessage{}
	ok := true
	for _, q := range []string{"p50", "p95"} {
		enough := true
		values := func(name string) []float64 {
			out := []float64{}
			for _, window := range asList(evFind(phases, "name", name)["windows"]) {
				if evNumber(window, "endMs")-evNumber(window, "startMs") != 10000 {
					continue
				}
				n := evNumber(window, "metrics.correctResponseMs."+q)
				if math.IsNaN(n) {
					enough = false
				}
				out = append(out, n)
			}
			return out
		}
		a, b := values("warmup"), values("measurement")
		before, early, late := math.NaN(), math.NaN(), math.NaN()
		if enough && len(a) >= 2 && len(b) >= 2 {
			before = (a[len(a)-1] + a[len(a)-2]) / 2
			early = (b[0] + b[1]) / 2
			late = (b[len(b)-1] + b[len(b)-2]) / 2
		}
		transition, t := generatorTolerance(before, early, true)
		trend, u := generatorTolerance(early, late, true)
		ok = ok && t && u
		result = append(result, evRecord("quantile transition trend", q, transition, trend))
	}
	return result, ok
}

func (c *generatorCell) validateProfile(plan, profile evidenceObject) error {
	executor := asObject(profile["executor"])
	if !evidenceFields(profile, evidenceObject{"schemaVersion": 2.0, "responseEncoding": c.encoding, "endpoint": "http://127.0.0.1:18080/gremlin", "repeats": 1.0, "maxResponseBytes": 2097152.0, "serviceChecks": true}) || !evidenceFields(executor, evidenceObject{"hostIdentityGate": true, "cpuQuotaCores": float64(c.arm.CPUs), "maxRssBytes": float64(c.arm.Memory), "gomaxprocs": 4.0, "maxPendingBytes": 1048576.0}) || evAt(profile, "target.mode") != generatorKind {
		return generatorFailure("raw workload declaration")
	}
	if !evSame(executor["binary"], evAt(plan, "request.binary")) {
		return generatorFailure("registered binary")
	}
	if !evSame(profile["cases"], []suiteCase{c.item}) {
		return generatorFailure("case request/answer")
	}
	if !evSame(profile["loads"], []evidenceObject{{"id": "open-80", "model": "open", "ratePerSecond": 80, "maxInFlight": 64, "maxStartDelayMs": 1000}}) {
		return generatorFailure("offered load")
	}
	if !evidenceFields(profile, asObject(evAt(plan, "request.timing"))) {
		return generatorFailure("timing")
	}
	return nil
}

func (c *generatorCell) verify(r *generatorReview, unit evidenceRoot, proof evidenceObject, arm *generatorArmEvidence) error {
	raw := unit.child("attempt/output")
	windows := archiveWindows{mode: "phase-windows", policy: arrivalPolicy{10000, 50, 1000}, runs: []json.RawMessage{}}
	stage, err := readNativeRawStage(r.ctx, raw.root, &windows)
	if err != nil {
		return err
	}
	analysis := evDecode(stage.Analysis)
	profile := asObject(analysis["profile"])
	if err = c.validateProfile(r.plan, profile); err != nil {
		return err
	}
	manifest, err := raw.object("raw.lock.json")
	if err != nil {
		return err
	}
	variant := asObject(evAt(r.assets.entries[c.item.ID], "variants."+c.encoding))
	fixed := []json.RawMessage{}
	for _, path := range []string{"preflight/p0001", "runs/r0001", "postcheck/p0001"} {
		run, err := raw.object(path + ".json")
		if err != nil {
			return err
		}
		reqFile, trace := path+".request.json", path+".ndjson"
		if path == "runs/r0001" {
			reqFile, trace = "requests/r0001.json", "traces/r0001.ndjson"
		}
		req, err := raw.object(reqFile)
		if err != nil {
			return err
		}
		if req["schemaVersion"] != 2.0 || !nonemptyString(req["id"]) || req["id"] != run["id"] {
			return clockFault("measurement request differs")
		}
		if proof == nil {
			return generatorFailure("clock proof image/boot")
		}
		_, err = associateMeasurement(r.ctx, r.dist, filepath.Join(unit.root, "host-processes", path+".json.identity"), filepath.Join(raw.root, path+".json.identity"), run, asObject(req["profile"]), proof)
		if err != nil {
			return err
		}
		if r.legacyDevelopment() {
			continue
		}
		wire, err := generatorWire(r.ctx, filepath.Join(raw.root, trace), c.encoding, variant)
		if err != nil {
			return err
		}
		fixed = append(fixed, wire)
	}
	if !r.legacyDevelopment() {
		c.fields.set("fixedWire", fixed)
		impl, err := raw.object("implementation.json")
		if err != nil {
			return err
		}
		if evHas(impl, "controller") {
			if err = measurementController(impl, true, r.controllers); err != nil {
				return err
			}
			if len(asList(impl["files"])) != 1 {
				return evIssue("HTTP_IMPLEMENTATION_INVENTORY")
			}
		} else if impl["nodeExecutableSha256"] != r.runtimeSHA("node") {
			return generatorFailure("actual driver Node executable")
		}
	}
	run, data, err := raw.document("runs/r0001.json", 8<<20)
	if err != nil {
		return err
	}
	rows := asList(analysis["runs"])
	if len(rows) != 1 || len(asList(manifest["runs"])) != 1 || len(windows.runs) != 1 {
		return generatorFailure("single cell raw denominator")
	}
	if windows.problem != nil {
		return windows.problem
	}
	row := asObject(rows[0])
	c.p99 = evNumber(row, "correctResponseMs.p99")
	c.fields.set("quality", evRecord("scheduled correct failed dropped late responseP99Ms completedInWindowRps", row["scheduled"], row["correct"], row["failed"], row["dropped"], row["late"], evAt(row, "correctResponseMs.p99"), row["correctCompletedInWindowPerSecond"]))
	phases, err := evView(data).list("phases")
	if err != nil {
		return err
	}
	resources := []json.RawMessage{}
	for _, phase := range phases {
		fields := evView(phase)
		resources = append(resources, evRecord("phase resources", fields["name"], fields["resources"]))
	}
	c.fields.set("resources", resources)
	c.issues = appendIssues(c.issues, row["issues"])
	failed := false
	sent := 2.
	for _, p := range asList(run["phases"]) {
		sent += evNumber(p, "sent")
		for _, key := range []string{"failed", "dropped", "late", "cancelled", "budgetExhausted"} {
			failed = failed || jsTruthy(evAt(p, key))
		}
	}
	if failed {
		c.issues = append(c.issues, "phase-quality-failed")
	}
	warm, ok := generatorWarmup(windows.runs[0])
	c.fields.set("warmup", warm)
	if !ok {
		c.issues = append(c.issues, "warmup-or-trend-unqualified")
	}
	if evNumber(row, "correct") < 1000 {
		c.issues = append(c.issues, "p99-insufficient-samples")
	}
	if arm == nil {
		c.issues = append(c.issues, "arm-environment-unverified")
	} else {
		window, err := unit.object("workflow.json")
		if err != nil {
			return err
		}
		pressure, issues, err := arm.pressure(window)
		if err != nil {
			return err
		}
		c.fields.set("provider", pressure)
		c.issues = append(c.issues, issues...)
		c.issues = append(c.issues, arm.quality...)
		count := asObject(asObject(arm.provider["counts"])[c.item.ID+"/"+c.encoding])
		if !evidenceFields(count, evidenceObject{"accepted": sent, "finished": sent, "aborted": 0., "bytes": sent * evNumber(variant, "bytes")}) {
			return generatorFailure("provider complete send accounting")
		}
	}
	c.status = "eligible"
	if len(c.issues) != 0 {
		c.status = "not-qualified"
	}
	return nil
}
