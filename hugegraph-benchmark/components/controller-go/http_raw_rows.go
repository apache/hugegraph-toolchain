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
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
)

type rawAnalysisRows struct {
	Rows []json.RawMessage `json:"rows"`
	Used int64             `json:"usedTraceBytes"`
}
type rawRunKey struct {
	question, load string
	repeat         int
}

func caseCheckDigests(c map[string]any) ([]string, error) {
	sums := []string{}
	if jsTruthy(c["requestPool"]) {
		return sums, nil
	}
	checks, ok := c["checks"].([]any)
	if !ok {
		return nil, errProtocolCompatibility
	}
	for _, v := range checks {
		rule, ok := v.(map[string]any)
		if !ok {
			return nil, errProtocolCompatibility
		}
		value, equals := rule["equals"]
		if raw, present := rule["canonicalSha256"]; present {
			sum, ok := raw.(string)
			if equals || !ok || !digestPattern.MatchString(sum) {
				return nil, errProtocolCompatibility
			}
			sums = append(sums, sum)
		} else {
			if !equals {
				return nil, errProtocolCompatibility
			}
			raw, err := jsJSON(value)
			if err != nil {
				return nil, err
			}
			sum, err := comparisonDigest(raw)
			if err != nil {
				return nil, err
			}
			sums = append(sums, sum)
		}
	}
	return sums, nil
}

func (r *runEvidenceReader) replayRows(ctx context.Context, used int64, runner rawRunner) (rawAnalysisRows, error) {
	result := rawAnalysisRows{Rows: []json.RawMessage{}, Used: used}
	if err := r.loadProfile(ctx); err != nil {
		return result, err
	}
	p := r.profile
	if runner.goHTTP && (p["schemaVersion"] != 2.0 || evidenceChild(p, "executor")["engine"] != "go-http-v1") {
		return result, errProtocolCompatibility
	}
	if !withinInt(p["maxTraceBytes"], 4096, 1<<30) || !withinInt(p["durationMs"], 1, maxJSSafeInteger) {
		return result, errProtocolCompatibility
	}
	var m struct{ Runs []string }
	if decodeReportFields(r.inventory.Manifest, "runs", &m) != nil || m.Runs == nil {
		return result, errProtocolCompatibility
	}
	if r.windows != nil {
		r.windows.budget(p, len(m.Runs))
	}
	seen := map[rawRunKey]bool{}
	for index, id := range m.Runs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if id != fmt.Sprintf("r%04d", index+1) {
			return result, errors.New("Invalid run order or identity")
		}
		row, bytes, err := r.replayRow(ctx, id, result.Used, seen, runner)
		if err != nil {
			return result, err
		}
		result.Rows = append(result.Rows, row)
		result.Used += bytes
	}
	return result, nil
}

func frozenItem(p map[string]any, list, id string) map[string]any {
	values, _ := p[list].([]any)
	for _, v := range values {
		item, _ := v.(map[string]any)
		if item["id"] == id {
			return item
		}
	}
	return nil
}

func (r *runEvidenceReader) replayRow(ctx context.Context, id string, used int64, seen map[rawRunKey]bool, runner rawRunner) (json.RawMessage, int64, error) {
	requestPath, runPath, tracePath := "requests/"+id+".json", "runs/"+id+".json", "traces/"+id+".ndjson"
	for _, name := range []string{requestPath, runPath, tracePath} {
		if _, ok := r.inventory.members[name]; !ok {
			return nil, 0, errors.New("Missing locked run evidence: " + name)
		}
	}
	requestBytes, request, err := r.object(ctx, requestPath, 8<<20)
	if err != nil {
		return nil, 0, err
	}
	var metadata runEvidenceReply
	var raw, clock json.RawMessage
	var run map[string]any
	if runner.goHTTP {
		metadata, err = r.measuredGoEvidence(ctx, runPath)
		raw, run = metadata.Run, metadata.value
	} else {
		raw, run, clock, err = r.readNodeClock(ctx, runPath, 8<<20)
	}
	if err != nil {
		return nil, 0, err
	}
	p := r.profile
	if runner.goHTTP && request["schemaVersion"] != 2.0 {
		return nil, 0, errors.New("Go request protocol differs")
	}
	if !reflect.DeepEqual(request["profile"], p) {
		return nil, 0, errors.New("Run profile differs from locked profile")
	}
	budget := int64(evidenceNumber(p, "maxTraceBytes"))
	if request["remainingTraceBytes"] != float64(budget-used) {
		return nil, 0, errors.New("Run remaining trace budget differs")
	}
	fact := r.inventory.members[tracePath]
	if used+fact.Bytes > budget {
		return nil, 0, errors.New("Workflow trace budget exceeded")
	}
	caseID, caseOK := run["caseId"].(string)
	loadID, loadOK := run["loadId"].(string)
	if !caseOK || !loadOK {
		return nil, 0, errProtocolCompatibility
	}
	question, load := frozenItem(p, "cases", caseID), frozenItem(p, "loads", loadID)
	if question == nil || !reflect.DeepEqual(question, request["case"]) {
		if _, has := request["case"]; question == nil && !has {
			return nil, 0, errProtocolCompatibility
		}
		return nil, 0, errors.New("Case identity differs")
	}
	if load == nil || !reflect.DeepEqual(load, request["load"]) {
		if _, has := request["load"]; load == nil && !has {
			return nil, 0, errProtocolCompatibility
		}
		return nil, 0, errors.New("Load identity differs")
	}
	if request["id"] != id || run["id"] != id || !withinInt(run["repeat"], 0, evidenceNumber(p, "repeats")-1) || !reflect.DeepEqual(request["repeat"], run["repeat"]) {
		return nil, 0, errors.New("Run identity differs")
	}
	key := rawRunKey{caseID, loadID, int(evidenceNumber(run, "repeat"))}
	if seen[key] {
		return nil, 0, errors.New("Duplicate case/load/repeat")
	}
	seen[key] = true
	names := []string{"measurement"}
	if jsTruthy(p["warmupMs"]) {
		names = []string{"warmup", "measurement"}
	}
	phases, ok := run["phases"].([]any)
	if !ok || len(phases) != len(names) {
		return nil, 0, errors.New("Missing phase or cancelled run")
	}
	clocks := make([]map[string]any, 0, len(phases))
	for i, v := range phases {
		saved, _ := v.(map[string]any)
		if saved["name"] != names[i] {
			return nil, 0, errors.New("Missing phase or cancelled run")
		}
		clocks = append(clocks, map[string]any{"name": names[i], "elapsedMs": saved["elapsedMs"]})
	}
	sums, err := caseCheckDigests(question)
	if err != nil {
		return nil, 0, err
	}
	settings := map[string]any{"go": runner.goHTTP, "load": load, "phases": clocks, "checks": sums, "expectedStatus": question["expectedStatus"], "encoding": p["responseEncoding"]}
	for _, k := range []string{"warmupMs", "durationMs", "maxRequestsPerPhase", "maxResponseBytes"} {
		settings[k] = p[k]
	}
	if pool, ok := question["requestPool"].([]any); ok {
		items := make([]map[string]any, 0, len(pool))
		for _, v := range pool {
			item, ok := v.(map[string]any)
			if !ok {
				return nil, 0, errProtocolCompatibility
			}
			items = append(items, map[string]any{"stratum": item["stratum"], "expectedStatus": item["expectedStatus"], "rule": item["rule"]})
		}
		settings["pool"] = items
	}
	wire, err := jsJSON(settings)
	if err != nil {
		return nil, 0, err
	}
	proof := reduceHTTPTrace(ctx, r.root, id, fact, wire, r.windows)
	if proof.Problem != "" {
		return nil, 0, errors.New(proof.Problem)
	}
	if !proof.Handled {
		return nil, 0, errProtocolCompatibility
	}
	issues := []string{}
	for i, name := range names {
		saved := phases[i].(map[string]any)
		reasons, err := checkReducedPhase(name, saved, proof.Phases[name], p, load)
		if err != nil {
			return nil, 0, err
		}
		issues = append(issues, reasons...)
		if runner.goHTTP {
			issues = append(issues, metadata.ResourceIssues[i]...)
		} else {
			for _, k := range []string{"eventLoopUtilization", "averageCpuCores"} {
				if v := saved[k]; v != nil {
					if _, ok := v.(float64); !ok {
						return nil, 0, errProtocolCompatibility
					}
				}
			}
			if evidenceNumber(saved, "eventLoopUtilization") > 0.8 || evidenceNumber(saved, "averageCpuCores") > 0.8 {
				issues = append(issues, name+":driver-pressure-observed")
			}
		}
	}
	if run["traceBytes"] != float64(fact.Bytes) {
		return nil, 0, errors.New("Run trace byte accounting differs")
	}
	if metadata.WriterProblem != "" {
		return nil, 0, errors.New("HTTP_GO: " + metadata.WriterProblem)
	}
	if runner.goHTTP && !metadata.GoWriter {
		return nil, 0, errProtocolCompatibility
	}
	if !runner.goHTTP {
		if err := verifyNodeWriter(run, fact.Bytes); err != nil {
			return nil, 0, err
		}
	}
	if proof.Phases["measurement"].Correct == 0 {
		issues = append(issues, "measurement:no-correct-results")
	}
	row, err := rawAnalysisRow(p, raw, requestBytes, names, proof.Phases, issues, runner, clock)
	if err == nil && r.observations != nil {
		counts := runAccounting{successes: proof.Phases["measurement"].SuccessInWindow}
		for _, phase := range phases {
			counts.elapsedMs += evidenceNumber(asObject(phase), "elapsedMs")
		}
		r.observations[id] = counts
	}
	if err == nil && r.windows != nil && r.windows.problem == nil {
		if r.windows.mode == "" {
			r.windows.record(id, names, proof.Phases)
		} else {
			r.windows.problem = r.windows.diagnosticRow(names, proof.Phases, raw, row)
		}
	}
	return row, fact.Bytes, err
}

func (r *runEvidenceReader) measuredGoEvidence(ctx context.Context, runPath string) (runEvidenceReply, error) {
	metadata := r.run(ctx, runPath)
	if metadata.Problem != "" {
		return metadata, errors.New(metadata.Problem)
	}
	if !metadata.Handled {
		return metadata, errProtocolCompatibility
	}
	p := r.profile
	if jsTruthy(evidenceChild(p, "executor")["hostIdentityGate"]) {
		for _, name := range []string{"ready", "ready-release", "finished", "finished-release"} {
			if _, ok := r.inventory.members[runPath+".identity/"+name+".json"]; !ok {
				return metadata, errors.New("Missing locked identity gate evidence")
			}
		}
		if metadata.GateProblem != "" {
			return metadata, errors.New("HTTP_GO: " + metadata.GateProblem)
		}
		if !metadata.HostGate {
			return metadata, errProtocolCompatibility
		}
	}
	if metadata.ClockProblem != "" {
		return metadata, errors.New("HTTP_GO: " + metadata.ClockProblem)
	}
	if !metadata.GoClock {
		return metadata, errProtocolCompatibility
	}
	return metadata, nil
}

func checkReducedPhase(name string, saved map[string]any, m *tracePhase, p, load map[string]any) ([]string, error) {
	duration := evidenceNumber(p, "durationMs")
	if name == "warmup" {
		duration = evidenceNumber(p, "warmupMs")
	}
	if saved["durationMs"] != duration {
		return nil, errors.New("Phase duration differs from profile")
	}
	elapsed := evidenceNumber(saved, "elapsedMs")
	if math.IsNaN(elapsed) || elapsed < duration && !jsTruthy(saved["budgetExhausted"]) && !jsTruthy(saved["cancelled"]) {
		return nil, errors.New("Phase stopped before its measurement window ended")
	}
	counts, ok := saved["counts"].(map[string]any)
	conserved := ok && len(counts) == len(m.Counts.values) && saved["scheduled"] == float64(m.Scheduled) && m.Scheduled == m.Sent+m.Dropped && m.Completed == m.Sent
	for k, n := range m.Counts.values {
		if counts[k] != float64(n) {
			conserved = false
			break
		}
	}
	if !conserved {
		return nil, errors.New("Sample count conservation failed")
	}
	for _, field := range []struct {
		k string
		n int
	}{{"sent", m.Sent}, {"completed", m.Completed}, {"failed", m.Failed}, {"dropped", m.Dropped}, {"late", m.Late}} {
		if saved[field.k] != float64(field.n) {
			return nil, errors.New("Run/sample " + field.k + " mismatch")
		}
	}
	if !m.Contiguous {
		return nil, errors.New("Missing sample sequence")
	}
	if load["model"] == "open" && float64(m.Scheduled) != math.Ceil(duration*evidenceNumber(load, "ratePerSecond")/1000) {
		return nil, errors.New("Missing planned arrivals")
	}
	var issues []string
	for _, flag := range []struct{ key, issue string }{{"failed", "request-errors-or-wrong-answers"}, {"dropped", "dropped-arrivals"}, {"budgetExhausted", "request-budget-exhausted"}, {"cancelled", "cancelled"}} {
		if jsTruthy(saved[flag.key]) {
			issues = append(issues, name+":"+flag.issue)
		}
	}
	if len(m.Encodings.values) > 1 {
		issues = append(issues, name+":response-encoding-varies")
	}
	return issues, nil
}
