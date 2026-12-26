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
	"maps"
	"strings"
)

const observerID = "http-observer-cost-003"

var observerGroups = []string{"J", "C"}
var observerPairs = []string{"p01", "p02", "p03", "p04"}
var observerMetrics = []string{"correctEndToEndMs.p99", "correctResponseMs.p50"}
var observerOther = []string{"structured-one", "rows-0016", "rows-0256", "string-0001k", "string-0016k", "string-0064k", "string-0256k", "string-unicode"}

func observerScope() json.RawMessage {
	return evRecord("schemaVersion kind selectedCaseIds unmeasuredCaseIds unmeasuredStatus physicalArms plannedCaseRuns metricsPerGroup originalScope scopeChange fullElevenCaseObserverGateSatisfied performanceAccepted qualificationAccepted",
		1, observerID+"-scope", representativeCases, observerOther, "unknown", 16, 48, 6, "observer002 full eleven cases", "prospective three representative cases; no inference for other eight", false, false, false)
}

func observerSchedule() []json.RawMessage {
	rows := []json.RawMessage{}
	for _, group := range observerGroups {
		orders := pairedOrders(observerPairs, observerID+":"+group+":order-v1")
		for _, block := range observerPairs {
			for _, arm := range orders[block] {
				rows = append(rows, evRecord("group blockId arm cellId jvmObservation collector", group, block, string(arm), group+"-"+block+"-"+string(arm), group == "C" || arm == 'B', group == "J" || arm == 'B'))
			}
		}
	}
	return rows
}

func observerPolicy(group, build string) evidenceObject {
	shared := evidenceObject{"buildSha256": build, "mode": "forward", "sourceLockSha256": calibrationSourceSelection, "sameTargetAndDriverResources": true, "cases": representativeCases}
	metrics := []evidenceObject{}
	for _, name := range representativeCases {
		for _, field := range observerMetrics {
			metrics = append(metrics, evidenceObject{"id": name + "." + field, "unit": "ms", "better": "lower", "relativeBudget": 0.05, "absoluteBudget": 1, "minimumObservations": 1000})
		}
	}
	contexts := evidenceObject{}
	for _, pair := range observerPairs {
		contexts[pair] = evHash(evidenceObject{"shared": shared, "group": group, "pair": pair})
	}
	variant := func(arm string) string { return evHash(evidenceObject{"shared": shared, "group": group, "arm": arm}) }
	return evidenceObject{"schemaVersion": 1, "kind": "paired-analysis-policy", "id": observerID + "-" + group, "algorithm": pairedAlgorithm, "blockIds": observerPairs, "metrics": metrics, "familyAlpha": 0.025, "minimumPairs": 4, "bootstrapReplicates": 80000, "minimumTailDraws": 20, "maxWork": 1000000000, "maxMilliseconds": 60000,
		"orderSeed": observerID + ":" + group + ":order-v1", "resampleSeed": observerID + ":" + group + ":resample-v1", "baselineDigest": variant("A"), "candidateDigest": variant("B"), "contexts": contexts}
}
func (g *gateChecks) observerProfile(profile evidenceObject) {
	benchmark := asObject(profile["benchmark"])
	g.need(evidenceFields(benchmark, evidenceObject{"suiteId": "hgbench-http-serving-v0.1", "version": "0.1.0-draft.1", "bundleSha256": gateSuiteSHA, "coverage": "subset"}), "PROFILE_BUNDLE")
	g.need(evidenceFields(profile, evidenceObject{"schemaVersion": 1., "kind": "http-benchmark-profile", "serviceChecks": true, "responseEncoding": "gzip", "authorizationEnv": nil, "endpoint": gateEndpoint, "warmupMs": 30000., "durationMs": 120000., "requestTimeoutMs": 5000., "drainMs": 5000., "repeats": 1., "maxTraceBytes": 268435456., "maxRequestsPerPhase": 2000., "maxResponseBytes": 2097152.}) && evAt(profile, "target.build") == gateCommit && evAt(profile, "target.mode") == "forward" && benchmark["purpose"] == "calibration" && !jsTruthy(profile["clockReference"]), "PROFILE")
	g.same(benchmark["caseIds"], representativeCases, "PROFILE_CASES")
	g.same(evListField(profile["cases"], "id"), representativeCases, "PROFILE_CASES")
	g.same(profile["loads"], []evidenceObject{{"id": "open-10", "model": "open", "ratePerSecond": 10, "maxInFlight": 4, "maxStartDelayMs": 1000}}, "PROFILE_LOAD")
}

func (p *gatePlan) observerContract() (map[string]json.RawMessage, error) {
	g := p.checks()
	spec, seq := p.spec, p.seq
	g.need(gateAbsolute(spec["planRoot"]) && gateAbsolute(spec["node"]) && evSHA(evAt(spec, "nodeExecutable.sha256")), "EXECUTION_SPEC")
	g.need(p.source["benchmarks/http-serving-v0.1/bundle.lock.json"] == gateSuiteSHA, "SOURCE_BUNDLE")
	g.same(p.load(g, "scope.json"), observerScope(), "SCOPE")
	g.need(seq["kind"] == observerID+"-operation-recipe" && seq["id"] == observerID && spec["runnable"] == (seq["mode"] == "prepare"), "SEQUENCE")
	g.same(seq["groupOrder"], observerGroups, "GROUP_ORDER")
	g.same(p.runtime, spec["runtime"], "RUNTIME")
	g.same(p.budgets, spec["budgets"], "BUDGET_SPEC")
	g.need(evidenceFields(p.budgets, evidenceObject{"httpTaskTimeoutMs": 609000., "workflowDeadlineMs": 549000., "operationMaximumMs": 30000000., "operationCleanupMs": 90000., "maxWorkBytes": float64(p.inputLimit)}), "FIXED_BUDGET")
	g.need(evidenceFields(asObject(p.runtime["driver"]), evidenceObject{"cpus": 1., "memoryBytes": 805306368., "wallSeconds": 960.}) && evidenceFields(asObject(p.runtime["collector"]), evidenceObject{"durationMs": 800000., "maxSamples": 801., "maxOutputBytes": float64(32 << 20)}), "RUNTIME_BUDGET")
	on, off := p.load(g, "settings-jvm-on.json"), p.load(g, "settings-jvm-off.json")
	expected := maps.Clone(on)
	delete(expected, "jvmObservation")
	g.same(expected, off, "SINGLE_VARIABLE")
	g.need(on["mode"] == "forward" && on["purpose"] == "calibration" && evidenceFields(asObject(on["budget"]), evidenceObject{"cpus": 2., "memoryBytes": float64(2 << 30), "wallSeconds": 1500.}) && evSame(on["image"], evAt(p.runtime, "driver.image")) && evAt(on, "jvmObservation.parser.timeoutMs") == 10000., "SETTINGS")
	g.need(p.build["sourceCommit"] == gateCommit, "BUILD")
	policies := map[string]json.RawMessage{}
	for _, group := range observerGroups {
		policy, raw := p.member(g, "groups/"+group+"/policy.json")
		g.same(policy, observerPolicy(group, p.locked["build.json"].SHA256), "POLICY")
		g.same(evAt(seq, "blockOrders."+group), pairedOrders(observerPairs, observerID+":"+group+":order-v1"), "BALANCED_ORDER")
		policies[group] = raw
	}
	tasks := []evidenceObject{}
	for i, wire := range observerSchedule() {
		arm := gateItem(p.arms, i)
		g.need(evidenceFields(arm, evDecode(wire)), "ARM_SCHEDULE")
		id := asText(arm["cellId"])
		run := "hoc3-" + asText(seq["attemptToken"]) + "-" + strings.ToLower(id)
		var collector, collectorTask any
		if arm["collector"] == true {
			collector = run + "-collector"
			collectorTask = gateTaskID(run + "-collector")
		}
		g.need(evidenceFields(arm, evidenceObject{"runId": run, "directory": asText(spec["planRoot"]) + "/arms/" + id, "httpRequestId": run + "-http", "targetRequestId": run + "-target", "collectorRequestId": collector}), "ARM_IDENTITY")
		settings := off
		if arm["jvmObservation"] == true {
			settings = on
		}
		g.same(p.load(g, "arms/"+id+"/settings.json"), settings, "ARM_SETTINGS")
		g.observerProfile(p.load(g, "arms/"+id+"/profile.json"))
		tasks = append(tasks, evidenceObject{"runId": run, "http": gateTaskID(run + "-http"), "target": gateTaskID(run + "-target"), "collector": collectorTask})
	}
	g.same(spec["expectedTasks"], tasks, "TASK_IDS")
	return policies, g.err
}
