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
	"encoding/json"
	"slices"
	"strings"
)

const knownID = "http-known-delay-002"

var knownBlocks = []string{"b01", "b02", "b03", "b04", "b05", "b06", "b07", "b08"}
var knownScripts = map[string]string{"A": "1 + 1", "B": "Thread.sleep(10); 1 + 1"}
var knownImplementation = strings.Fields("workflow.mjs runner.mjs trace-writer.mjs direct-phase-clock.mjs runner-sanity.mjs phase-clock-reference.py clock-correlation.mjs analyzer.mjs common.mjs suite-evidence.mjs probe.mjs")

func (p *gatePlan) knownPolicy() evidenceObject {
	shared := evidenceObject{"build": p.locked["build.json"].SHA256, "environment": p.locked["environment.json"].SHA256, "settings": p.locked["settings.json"].SHA256, "sourceLock": calibrationSourceSelection, "mode": "forward", "driver": p.runtime["driver"]}
	contexts := evidenceObject{}
	for _, block := range knownBlocks {
		contexts[block] = evHash(evidenceObject{"shared": shared, "block": block})
	}
	variant := func(arm string) string { return evHash(evidenceObject{"shared": shared, "gremlin": knownScripts[arm]}) }
	return evidenceObject{
		"schemaVersion": 1, "kind": "paired-analysis-policy", "id": knownID, "algorithm": pairedAlgorithm, "blockIds": knownBlocks,
		"metrics":     []evidenceObject{{"id": "end-to-end-p99", "unit": "ms", "better": "lower", "relativeBudget": 0.05, "absoluteBudget": 5, "minimumObservations": 1000}},
		"familyAlpha": 0.05, "minimumPairs": 8, "bootstrapReplicates": 10000, "minimumTailDraws": 20, "maxWork": 1000000, "maxMilliseconds": 60000,
		"orderSeed": knownID + ":balanced-order-v1", "resampleSeed": knownID + ":resample-v1", "baselineDigest": variant("A"), "candidateDigest": variant("B"), "contexts": contexts}
}

const knownAttachments = "build environment settings source-verification"

func (p *gatePlan) knownProfile(letter, dir string) evidenceObject {
	return evidenceObject{
		"schemaVersion": 1, "kind": "http-benchmark-profile", "name": knownID + "-" + strings.ToLower(letter), "endpoint": "http://127.0.0.1:18080/gremlin", "authorizationEnv": nil, "responseEncoding": "gzip", "serviceChecks": true,
		"target":  evidenceObject{"label": "hugegraph-known-delay-positive-control", "build": gateCommit, "mode": "forward", "environment": "Artificial sleep10 request calibration; custom workload; same candidate and forward mode; not a standard-suite score or forward/embedded comparison.", "evidenceFiles": p.environmentFiles(dir, knownAttachments)},
		"cases":   []evidenceObject{{"id": "arithmetic-control", "body": evidenceObject{"gremlin": knownScripts[letter], "bindings": evidenceObject{}, "language": "gremlin-groovy"}, "expectedStatus": 200, "checks": []evidenceObject{{"pointer": "/status/code", "equals": 200}, {"pointer": "/result/data", "equals": []int{2}}}}},
		"loads":   []evidenceObject{{"id": "open-20", "model": "open", "ratePerSecond": 20, "maxInFlight": 4, "maxStartDelayMs": 1000}},
		"repeats": 1, "warmupMs": 10000, "durationMs": 60000, "requestTimeoutMs": 2000, "drainMs": 2000, "maxRequestsPerPhase": 2000, "maxResponseBytes": 65536, "maxTraceBytes": 134217728,
	}
}

func (p *gatePlan) knownContract() (json.RawMessage, error) {
	g := p.checks()
	seq, spec, settings, runtime := p.seq, p.spec, p.settings, p.runtime
	g.need(spec["schemaVersion"] == 1. && spec["sourceLockSha256"] == calibrationSourceSelection && spec["operationVersion"] == p.operation, "EXECUTION_SPEC")
	g.need(evidenceFields(seq, evidenceObject{"schemaVersion": 1., "kind": "http-known-delay-public-operation-sequence", "operationVersion": p.operation, "id": knownID}) && gateAbsolute(spec["planRoot"]) && gateAbsolute(spec["node"]) && gateAbsolute(seq["node"]) && gateAbsolute(spec["sourceRoot"]), "SEQUENCE")
	g.same(seq["declaredHeavyUnits"], gateHeavyUnits, "JOB_DECLARATIONS")
	extra := asList(seq["additionalInactiveUnits"])
	g.need(seq["protectedObservedUnit"] == gateProtectedUnit && extra != nil && (seq["mode"] != "prepare" || slices.Contains(extra, any("hgbench-http-aa-cohort-005.service"))), "JOB_DECLARATIONS")
	for _, unit := range extra {
		g.need(matchesString(gateUnit, unit) && unit != gateProtectedUnit, "JOB_DECLARATIONS")
	}
	g.need(spec["runnable"] == (seq["mode"] == "prepare") && spec["planRoot"] != spec["sourceRoot"] && p.build["sourceCommit"] == gateCommit && settings["purpose"] == "calibration" && settings["mode"] == "forward" && !jsTruthy(settings["jvmObservation"]) &&
		evidenceFields(asObject(settings["budget"]), evidenceObject{"cpus": 2., "memoryBytes": float64(2 << 30), "wallSeconds": 600., "startupSeconds": 150., "shutdownSeconds": 20.}) &&
		evidenceFields(asObject(spec["driver"]), evidenceObject{"cpus": 1., "memoryBytes": 805306368., "pids": 128., "python": "/usr/local/bin/python3", "tmpfsBytes": 67108864.}) && matchesString(studyImage, settings["image"]) && evAt(spec, "driver.image") == settings["image"] && evAt(runtime, "driver.image") == settings["image"] && evSame(runtime["dockerExecutable"], spec["dockerExecutable"]) && evSHA(evAt(spec, "nodeExecutable.sha256")), "RESOURCE_SCOPE")
	policy, wire := p.member(g, "policy.json")
	g.same(policy, p.knownPolicy(), "POLICY")
	orders := pairedOrders(knownBlocks, knownID+":balanced-order-v1")
	g.same(seq["blockOrder"], orders, "ORDER")
	if g.err != nil {
		return nil, g.err
	}
	profiles := map[string]evidenceObject{}
	for _, letter := range []string{"A", "B"} {
		profiles[letter] = p.knownProfile(letter, asText(spec["planRoot"]))
		g.same(p.load(g, "profiles/"+letter+".json"), profiles[letter], "FIXED_PROFILE")
	}
	seq["runtimeNode"] = asText(runtime["nodeHome"]) + "/bin/node"
	seq["nodeHome"] = runtime["nodeHome"]
	expected := []evidenceObject{}
	for _, block := range knownBlocks {
		for _, b := range orders[block] {
			letter := string(b)
			arm := gateItem(p.arms, len(expected))
			run := "hkd-" + asText(seq["attemptToken"]) + "-" + block + "-" + strings.ToLower(letter)
			sub := "arms/" + block + "-" + letter
			g.need(evidenceFields(arm, evidenceObject{"blockId": block, "arm": letter, "runId": run, "requestId": run + "-http", "directory": asText(spec["planRoot"]) + "/" + sub, "preparedTargetTask": seq["mode"] == "prepare"}), "ARM_IDENTITY")
			g.same(p.load(g, sub+"/profile.json"), profiles[letter], "ARM_PROFILE")
			g.same(p.load(g, sub+"/driver-evidence/profile.json"), p.knownProfile(letter, "/evidence"), "FIXED_PROFILE")
			p.checkSequenceCommands(g, arm)
			expected = append(expected, evidenceObject{"runId": run, "httpTaskId": gateTaskID(run + "-http"), "targetTaskId": gateTaskID(run + "-target")})
		}
	}
	g.same(spec["expectedTasks"], expected, "TASK_IDENTITIES")
	g.need(evidenceFields(p.budgets, evidenceObject{"physicalArms": 16., "pairs": 8., "minimumObservationsPerArm": 1000., "httpTaskTimeoutMs": 145000., "httpDeadlineMs": 85000., "plannedMeasurementRequests": 1200.}) && evidenceFields(asObject(spec["budgets"]), evidenceObject{"maxWorkBytes": float64(8 << 30), "operationMs": 9000000., "maxCommandBytes": float64(2 << 20), "maxCommands": 8192.}), "BUDGET_CONTRACT")
	return wire, g.err
}
