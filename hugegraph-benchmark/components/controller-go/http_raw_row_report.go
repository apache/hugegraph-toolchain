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

import "encoding/json"

func rawAnalysisRow(p map[string]any, runRaw, requestRaw json.RawMessage, names []string, phases map[string]*tracePhase, issues []string, runner rawRunner, clock json.RawMessage) (json.RawMessage, error) {
	var run, request viewObject
	if err := json.Unmarshal(runRaw, &run); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(requestRaw, &request); err != nil {
		return nil, err
	}
	var saved []viewObject
	if err := json.Unmarshal(run["phases"], &saved); err != nil {
		return nil, err
	}
	clocks := make([]json.RawMessage, 0, len(names))
	diagnostics := make([]json.RawMessage, 0, len(names))
	for i, name := range names {
		phase := saved[i]
		if runner.goHTTP {
			c, err := readGraphState(phase["clock"])
			if err != nil {
				return nil, errProtocolCompatibility
			}
			clock := newGraphState()
			clock.set("name", name)
			clock.assign(c)
			clocks = append(clocks, clock.wire())
		}
		m := phases[name]
		resources := phase.child("resources")
		signals := orderedObjectJSON(map[string]any{
			"averageCpuCores": phase["averageCpuCores"], "cpuFractionOfDeclaredQuota": resources["cpuFractionOfDeclaredQuota"], "throttledUsec": resources["throttledUsec"], "maxRssKiB": phase["maxRssKiB"], "declaredMaxRssBytes": evidenceChild(p, "executor")["maxRssBytes"],
		}, "averageCpuCores cpuFractionOfDeclaredQuota throttledUsec maxRssKiB declaredMaxRssBytes")
		diagnostics = append(diagnostics, orderedObjectJSON(map[string]any{
			"name": name, "statusCounts": m.StatusCounts, "scheduled": m.Scheduled, "sent": m.Sent, "correct": m.Correct, "failed": m.Failed, "dropped": m.Dropped, "late": m.Late, "outcomes": m.Counts, "scheduling": m.Scheduling, "examples": m.Examples, "resourceSignals": signals,
		}, "name statusCounts scheduled sent correct failed dropped late outcomes scheduling examples resourceSignals"))
	}
	client := run.child("client")
	ident := orderedObjectJSON(map[string]any{"engine": viewDefault(run["engine"], json.RawMessage(`"node-http"`)), "node": client["node"], "nodeRunnerSourceSha256": runner.nodeSource, "goVersion": client["goVersion"], "binarySha256": client["binarySha256"], "http": client["http"]}, "engine node nodeRunnerSourceSha256 goVersion binarySha256 http")
	diag := orderedObjectJSON(map[string]any{"runnerIdentity": ident, "startedAt": run["startedAt"], "finishedAt": run["finishedAt"], "phases": diagnostics}, "runnerIdentity startedAt finishedAt phases")
	if runner.goHTTP {
		clock = orderedObjectJSON(map[string]any{"contract": run.child("phaseClock")["contract"], "engine": "go-http-v1", "externalCorrelationAccepted": false, "processClockVerified": reportInputString(client["goos"]) == "linux" && run.child("phaseClock").child("process")["timeNamespace"] != nil, "phases": clocks}, "contract engine externalCorrelationAccepted processClockVerified phases")
	}
	phase, m := saved[len(saved)-1], phases["measurement"]
	driver := newGraphState()
	if runner.goHTTP {
		driver.set("engine", "go-http-v1")
		phase.copyTo(driver, "resources")
	}
	phase.copyTo(driver, "averageCpuCores eventLoopUtilization eventLoopDelayMs maxRssKiB")
	run.copyTo(driver, "evidenceWriteMs traceWriter")
	load := request.child("load")
	row := newGraphState()
	run.copyTo(row, "id caseId loadId repeat")
	load.copyTo(row, "model")
	row.set("ratePerSecond", load["ratePerSecond"])
	if v := viewDefault(load["concurrency"], load["maxInFlight"]); v != nil {
		row.set("concurrency", v)
	}
	row.set("scheduled", m.Scheduled)
	row.set("sent", m.Sent)
	row.set("completed", m.Completed)
	row.set("dropped", m.Dropped)
	row.set("failed", m.Failed)
	row.set("counts", m.Counts)
	if pool := request.child("case")["requestPool"]; viewTruthy(pool) {
		var items []json.RawMessage
		if json.Unmarshal(pool, &items) != nil || len(items) == 0 {
			return nil, errProtocolCompatibility
		}
		sha, err := comparisonDigest(pool)
		if err != nil {
			return nil, err
		}
		row.set("parameters", orderedObjectJSON(map[string]any{"selection": "sequence-modulo-pool-v1", "poolSize": len(items), "poolSha256": sha, "uniqueSent": m.UniqueSent, "sentCoverage": float64(m.UniqueSent) / float64(len(items)), "visitsMin": m.VisitsMin, "visitsMax": m.VisitsMax, "strata": m.Strata}, "selection poolSize poolSha256 uniqueSent sentCoverage visitsMin visitsMax strata"))
	}
	duration := evidenceNumber(p, "durationMs")
	seconds := duration / 1000
	metrics := orderedObjectJSON(map[string]any{
		"correct": m.Correct, "late": m.Late, "bytes": m.Bytes, "decodedCorrectBytes": m.DecodedBytes, "responseEncodings": m.Encodings, "wireBodyBytes": m.WireSizes, "decodedBodyBytes": m.DecodedSizes,
		"durationMs": duration, "elapsedWithDrainMs": phase["elapsedMs"], "phaseClock": clock,
		"offeredPerSecond": float64(m.Scheduled) / seconds, "admittedPerSecond": float64(m.Sent) / seconds, "correctCompletedInWindowPerSecond": float64(m.SuccessInWindow) / seconds, "correctCohortPerSecond": float64(m.Correct) / seconds,
		"correctEndToEndMs": m.CorrectEndToEnd, "correctResponseMs": m.CorrectResponse, "allCompleteResponseMs": m.CompleteResponse, "failedDurationMs": m.FailureDuration, "schedulerDelayMs": m.SchedulerDelay, "validationMs": m.Validation, "decodeMs": m.Decode,
		"driver": driver.wire(), "issues": issues, "diagnostics": diag,
	}, "correct late bytes decodedCorrectBytes responseEncodings wireBodyBytes decodedBodyBytes durationMs elapsedWithDrainMs phaseClock offeredPerSecond admittedPerSecond correctCompletedInWindowPerSecond correctCohortPerSecond correctEndToEndMs correctResponseMs allCompleteResponseMs failedDurationMs schedulerDelayMs validationMs decodeMs driver issues diagnostics")
	fields, err := readGraphState(metrics)
	if err != nil {
		return nil, err
	}
	row.assign(fields)
	return row.wire(), nil
}
