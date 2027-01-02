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
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func (g *gateInput) replay() (json.RawMessage, error) {
	before, err := g.freeze()
	if err != nil {
		return nil, err
	}
	p, err := before.readPlan()
	if err != nil {
		return nil, err
	}
	var report json.RawMessage
	switch g.code {
	case "KNOWN":
		report, err = p.knownReport()
	case "HEADROOM":
		report, err = p.headroomReport()
	case "OBSERVER":
		report, err = p.observerReport()
	default:
		return nil, g.failure("WORKER_ARGUMENTS")
	}
	if err != nil {
		return nil, err
	}
	if err = before.recheck(); err != nil {
		return nil, err
	}
	return runtimeWireValue(report), nil
}
func gateWorker(ctx context.Context, dist string, args []string) error {
	if len(args) != 6 {
		return evIssue("GATE_ARGUMENTS")
	}
	p, ok := gateProtocols[args[0]]
	limit, err := strconv.ParseInt(args[3], 10, 64)
	budget, e := strconv.ParseInt(args[5], 10, 64)
	if !ok || err != nil || e != nil || limit < 1<<20 || limit > 8<<30 || budget < 1 || budget > 86400000 || !filepath.IsAbs(args[1]) || !filepath.IsAbs(args[2]) || !evSHA(args[4]) {
		return evIssue("GATE_ARGUMENTS")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(budget)*time.Millisecond)
	defer cancel()
	input, err := p.read(ctx, dist, args[1])
	if err != nil {
		return err
	}
	if evidenceSHA(input.raw) != args[4] {
		return p.failure("INPUT_CHANGED")
	}
	if err = input.destination(args[2]); err != nil {
		return err
	}
	raw, err := input.replay()
	if err != nil {
		return err
	}
	data, err := prettyHTTPDocument(raw)
	if err != nil {
		return err
	}
	if int64(len(data)) > min(16<<20, limit-65536) {
		return p.limitIssue()
	}
	return publishWorkflowBytes(ctx, filepath.Join(input.out, "worker-result.json"), data)
}
func gateWorkerCommand(dist string, args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if len(args) > 0 && args[0] == "current-aa" {
		return currentAAWorker(ctx, dist, args[1:])
	}
	if err := gateWorker(ctx, dist, args); err != nil {
		_ = json.NewEncoder(os.Stderr).Encode(evRecord("code", gateIssue(err)))
		return 6
	}
	return 0
}

func (g *gateInput) supervise(limit int64, until time.Time) (json.RawMessage, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	budget := time.Until(until) - g.reserve
	if budget < time.Millisecond {
		return nil, g.failure("DEADLINE")
	}
	args := []string{"__gate-replay", g.name, g.file, g.out, strconv.FormatInt(limit, 10), evidenceSHA(g.raw), strconv.FormatInt(budget.Milliseconds(), 10)}
	owner := calibrationComponent
	owner.limit = 65536
	_, stderr, status, err := owner.run(g.ctx, exe, args, budget, g.grace)
	if err != nil {
		var f *workflowFault
		if errors.As(err, &f) {
			switch f.Code {
			case "HTTP_CALIBRATION_CANCELLED":
				return nil, g.failure("CANCELLED")
			case "HTTP_CALIBRATION_TIMEOUT":
				return nil, g.failure("DEADLINE")
			case "HTTP_CALIBRATION_OUTPUT":
				return nil, g.failure("WORKER_OUTPUT_LIMIT")
			}
		}
		return nil, g.failure("WORKER_SPAWN")
	}
	if status != 0 {
		if code := evText(evDecode(stderr), "code"); code != "" {
			return nil, evIssue(code)
		}
		return nil, g.failure("WORKER_FAILED")
	}
	wire, err := calibrationRead(g.ctx, filepath.Join(g.out, "worker-result.json"), 16<<20)
	if err != nil {
		return nil, err
	}
	if evText(evDecode(wire), "references.inputSha256") != evidenceSHA(g.raw) {
		return nil, g.failure("INPUT_CHANGED")
	}
	return wire, nil
}
func (g *gateInput) partial(issue string) json.RawMessage {
	status := evRecord("valid issues", false, []string{issue})
	if g.code == "HEADROOM" {
		partial, _ := readGraphState(evRecord("schemaVersion kind status gateId verification", 1, g.kind()+"-partial", "unknown", g.gate, status))
		partial.assign(assessHeadroom(nil, nil))
		partial.set("references", evView(g.raw)["reference"])
		return partial.wire()
	}
	rows := []json.RawMessage{}
	if g.code == "OBSERVER" {
		for _, wire := range observerSchedule() {
			row, _ := readGraphState(wire)
			row.set("valid", false)
			row.set("issues", []string{"OBSERVER_ARM_UNVERIFIED"})
			rows = append(rows, row.wire())
		}
		return evRecord("schemaVersion kind status evidenceVerified scopedCostMeasured scope plannedArms plannedCaseRuns arms issues references inferenceAccepted performanceAccepted", 1, g.kind()+"-partial", "unknown", false, false, observerScope(), 16, 48, rows, []string{issue}, evView(g.raw)["reference"], false, false)
	}
	for _, block := range knownBlocks {
		for _, letter := range []string{"A", "B"} {
			rows = append(rows, evRecord("blockId arm valid issues", block, letter, false, []string{"KNOWN_VERIFICATION_INCOMPLETE"}))
		}
	}
	return evRecord("schemaVersion kind gateId status verification plannedArms plannedPairs arms references performanceAccepted inferenceAccepted", 1, g.kind()+"-partial", g.gate, "unknown", status, 16, 8, rows, evView(g.raw)["reference"], false, false)
}

func (g *gateInput) publish(limit int64, until time.Time) (receipt json.RawMessage, problem error) {
	if g.code == "HEADROOM" && time.Until(until) <= g.reserve {
		return nil, g.failure("DEADLINE")
	}
	if err := os.Mkdir(g.out, 0700); err != nil {
		return nil, err
	}
	work, lock := filepath.Join(g.out, "worker-result.json"), filepath.Join(g.out, "report.lock.json")
	defer func() {
		if problem == nil {
			return
		}
		_ = os.Remove(work)
		_ = os.Remove(lock)
		if errors.Is(g.ctx.Err(), context.Canceled) {
			problem = g.failure("CANCELLED")
		} else if g.ctx.Err() != nil || time.Until(until) <= 0 {
			problem = g.failure("DEADLINE")
		}
		partial, err := prettyHTTPDocument(g.partial(gateIssue(problem)))
		if err == nil && int64(len(partial)) <= limit {
			_ = writePresetBytes(filepath.Join(g.out, "partial.json"), partial)
		}
	}()
	report, err := g.supervise(limit, until)
	if err != nil {
		return nil, err
	}
	raw, err := calibrationRead(g.ctx, g.file, 1<<20)
	if err != nil || evidenceSHA(raw) != evidenceSHA(g.raw) {
		return nil, g.failure("INPUT_CHANGED")
	}
	snapshot, err := prettyHTTPDocument(g.snapshot)
	if err != nil {
		return nil, err
	}
	if int64(len(report)+len(snapshot))+65536 > limit {
		return nil, g.limitIssue()
	}
	if err = os.Remove(work); err != nil {
		return nil, err
	}
	files := []presetFile{lockedFile("input.json", snapshot), lockedFile("report.json", report)}
	keys := "schemaVersion kind contentDigest files"
	inventory := evRecord(keys, 1, g.kind()+"-lock", evHash(files), files)
	if g.code == "OBSERVER" {
		inventory = evRecord("schemaVersion kind files contentDigest", 1, g.kind()+"-lock", files, evHash(files))
	}
	body, err := prettyHTTPDocument(inventory)
	if err != nil || len(body) > 65536 {
		return nil, g.limitIssue()
	}
	for _, row := range []struct {
		name string
		data []byte
	}{{files[0].Path, snapshot}, {files[1].Path, report}, {"report.lock.json", body}} {
		if err = publishWorkflowBytes(g.ctx, filepath.Join(g.out, row.name), row.data); err != nil {
			return nil, err
		}
	}
	if time.Until(until) <= 0 || g.ctx.Err() != nil {
		return nil, g.failure("DEADLINE")
	}
	summary := newGraphState()
	summary.set("kind", g.kind())
	summary.set("directory", g.out)
	summary.set("reportJson", filepath.Join(g.out, "report.json"))
	summary.set("reportLock", lock)
	if g.code != "OBSERVER" {
		summary.set("gateId", g.gate)
	}
	evView(report).copyTo(summary, "status limitedScopeEngineeringAccepted evidenceVerified scopedCostMeasured")
	summary.set("inferenceAccepted", false)
	summary.set("performanceAccepted", false)
	return summary.wire(), nil
}

func (p gateProtocol) run(parent context.Context, dist, file, out string, timeout, cap int64) (json.RawMessage, error) {
	if timeout < 1000 || timeout > 86400000 {
		return nil, p.failure("TIME_LIMIT")
	}
	if cap < 1<<20 || cap > 8<<30 {
		return nil, p.failure("BYTE_LIMIT")
	}
	until := time.Now().Add(time.Duration(timeout) * time.Millisecond)
	ctx, cancel := context.WithDeadline(parent, until)
	defer cancel()
	input, err := p.read(ctx, dist, file)
	if err != nil {
		return nil, err
	}
	if err = input.destination(out); err != nil {
		return nil, err
	}
	return input.publish(cap, until)
}

func (r httpComponentRequest) nativeGate(parent context.Context, dist string, p gateProtocol) (json.RawMessage, error) {
	ctx, cancel := calibrationComponent.signalContext(parent)
	defer cancel()
	args := r.Args
	timeout, _ := strconv.ParseInt(args[len(args)-3], 10, 64)
	limit, _ := strconv.ParseInt(args[len(args)-1], 10, 64)
	file, err := configAbs(r.Diagnostic.Input)
	if err != nil {
		return nil, err
	}
	var data json.RawMessage
	if httpDiagnostics[r.Diagnostic.Route].schema == "acceptance" {
		req := engineeringRequest{dist: dist, input: file, out: r.Diagnostic.Out, timeout: timeout, limit: limit}
		p.code = "ENGINEERING"
		data, err = req.run(ctx)
	} else {
		data, err = p.run(ctx, dist, file, r.Diagnostic.Out, timeout, limit)
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	if err != nil {
		cause := studyFailure(err, p.code+"_EVIDENCE_ERROR")
		issue := evRecord("code message", cause.code, cause.message)
		return calibrationExecutionReply(nil, evRecord("ok error", false, issue), 6)
	}
	r.Diagnostic.Out = evText(evDecode(data), "directory")
	return r.Diagnostic.receipt(dist, evRecord("ok data", true, data))
}
