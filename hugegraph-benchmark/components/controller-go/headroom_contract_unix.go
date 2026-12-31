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
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

var representativeCases = []string{"scalar-add", "rows-4096", "string-1024k"}
var headroomRates = []int{10, 20, 40}
var headroomBlocks = []string{"b01", "b02"}
var headroomUnitRegex = regexp.MustCompile(`^[a-zA-Z0-9_.@-]{1,240}\.service$`)

const gateSuiteSHA = "23ccedd3cec1ae3c58a0a847019255a213ff70e6f7aa6c116217e97ccf492c23"
const gateEndpoint = "http://127.0.0.1:18080/gremlin"

type headroomPoint struct {
	Block string `json:"blockId"`
	Rate  int    `json:"ratePerSecond"`
	CPUs  int    `json:"driverCpus"`
	ID    string `json:"cellId"`
}

func headroomGrid() []headroomPoint {
	points := []headroomPoint{}
	for i, block := range headroomBlocks {
		for _, rate := range headroomRates {
			for _, cpu := range []int{1 + i, 2 - i} {
				points = append(points, headroomPoint{block, rate, cpu, fmt.Sprintf("%s-r%d-cpu%d", block, rate, cpu)})
			}
		}
	}
	return points
}
func headroomUnits(g *gateChecks, seq evidenceObject) []string {
	rows := asList(seq["declaredInactiveUnits"])
	g.need(rows != nil && len(rows) <= 32, "JOB_DECLARATIONS")
	names := []string{}
	for _, v := range rows {
		g.need(matchesString(headroomUnitRegex, v) && v != gateProtectedUnit, "JOB_DECLARATIONS")
		if !slices.Contains(names, asText(v)) {
			names = append(names, asText(v))
		}
	}
	g.need(len(names) >= 3 && slices.Equal(names[:3], gateHeavyUnits) && seq["protectedObservedUnit"] == gateProtectedUnit, "JOB_DECLARATIONS")
	if seq["mode"] == "prepare" {
		g.need(slices.Contains(names, "hgbench-http-aa-cohort-005.service") && slices.Contains(names, "hgbench-http-known-delay-002.service"), "PREDECESSOR_UNITS")
	}
	return append(names, gateProtectedUnit)
}

func gateCases(dist string) ([]suiteCase, error) {
	suite, err := configSuiteFor(dist, gateSuiteSHA)
	if err != nil {
		return nil, err
	}
	if suite.SHA != gateSuiteSHA {
		return nil, evIssue("CALIBRATION_SUITE_CHANGED")
	}
	rows := []suiteCase{}
	for _, id := range representativeCases {
		for _, item := range suite.Cases {
			if item.ID == id {
				rows = append(rows, item)
			}
		}
	}
	if len(rows) != len(representativeCases) {
		return nil, evIssue("CALIBRATION_SUITE_CHANGED")
	}
	return rows, nil
}

func gateThreeProfile(cases []suiteCase, target evidenceObject, name string, rate int) evidenceObject {
	return evidenceObject{
		"schemaVersion": 1, "kind": "http-benchmark-profile", "name": name, "benchmark": evidenceObject{"suiteId": "hgbench-http-serving-v0.1", "version": "0.1.0-draft.1", "bundleSha256": gateSuiteSHA, "caseIds": representativeCases, "coverage": "subset", "purpose": "calibration"}, "serviceChecks": true, "endpoint": gateEndpoint, "responseEncoding": "gzip", "authorizationEnv": nil,
		"target": target, "cases": cases, "loads": []evidenceObject{{"id": "open-" + strconv.Itoa(rate), "model": "open", "ratePerSecond": rate, "maxInFlight": 4, "maxStartDelayMs": 1000}},
		"repeats": 1, "warmupMs": 30000, "durationMs": 120000, "requestTimeoutMs": 5000, "drainMs": 5000, "maxRequestsPerPhase": 6000, "maxResponseBytes": 2097152, "maxTraceBytes": 134217728,
	}
}
func (p *gatePlan) headroomContract() error {
	g := p.checks()
	for name, hash := range map[string]string{"settings.json": "7e9740caa602089cb0333333691da3b8ef446f7f11831727cbc105c84e7aa2be", "budgets.json": "b5c327f994fbedcb5236ba101e0b14f77ff3e732c7c2b5996824b9176c2301a2", "assessment-contract.json": "31e23454fb84fbd513d27cd4f097f240883a87f630e93702b26065b9853e5031"} {
		g.need(p.locked[name].SHA256 == hash, "FIXED_CONTRACT")
	}
	seq, spec := p.seq, p.spec
	g.need(evidenceFields(spec, evidenceObject{"schemaVersion": 1., "fixedLifecycleSha256": gateLifecycleHelper, "fixedPlanningHelperSha256": gatePlanningHelper, "runnable": seq["mode"] == "prepare"}), "EXECUTION_SPEC")
	g.need(seq["kind"] == "http-driver-headroom-operation" && seq["generatorVersion"] == 3. && evSame(seq["owner"], spec["owner"]) && evNumber(spec, "budgets.maxWorkBytes") == float64(p.inputLimit) && evNumber(spec, "budgets.operationMs") == 26000000 && p.build["sourceCommit"] == gateCommit, "SEQUENCE")
	g.same(spec["windowPolicy"], arrivalPolicy{10000, 50, 1000}, "WINDOW_POLICY")
	g.same(spec["observationStratum"], evidenceObject{"collector": true, "jvmObservation": true, "maxInFlight": 4}, "OBSERVERS")
	g.need(evSame(p.settings["image"], evAt(p.runtime, "driver.image")) && evSame(p.settings["image"], evAt(spec, "driver.image")) && evSame(p.runtime["dockerExecutable"], spec["dockerExecutable"]) && (seq["mode"] == "draft" || evSame(p.runtime["sourceRoot"], spec["sourceRoot"])) && evSHA(evAt(spec, "nodeExecutable.sha256")), "RUNTIME")
	headroomUnits(g, seq)
	if g.err != nil {
		return g.err
	}
	seq["nodeHome"], seq["runtimeNode"], seq["hostPython"] = p.runtime["nodeHome"], asText(p.runtime["nodeHome"])+"/bin/node", p.runtime["hostPython"]
	cases, err := gateCases(p.dist)
	if err != nil {
		return err
	}
	expected := []evidenceObject{}
	for i, point := range headroomGrid() {
		arm := gateItem(p.arms, i)
		g.need(evidenceFields(arm, evidenceObject{"blockId": point.Block, "ratePerSecond": float64(point.Rate), "driverCpus": float64(point.CPUs), "cellId": point.ID}), "ARM_GRID")
		run := "hhr-" + asText(seq["attemptToken"]) + "-" + point.ID
		g.need(evidenceFields(arm, evidenceObject{"runId": run, "requestId": run + "-http", "targetTaskRequestId": run + "-target", "collectorRequestId": run + "-collector", "directory": asText(spec["planRoot"]) + "/arms/" + point.ID, "collector": true, "jvmObservation": true, "preparedTargetTask": seq["mode"] == "prepare"}), "ARM_IDENTITY")
		target := evidenceObject{"label": "hugegraph-driver-headroom", "build": gateCommit, "mode": "forward", "environment": "Finite driver-CPU/warmup diagnostic; fixed target; shared host disclosed; maxInFlight=4 and complete observer stack match AA005; limited 3-case/rate stratum only", "evidenceFiles": p.environmentFiles("/evidence", knownAttachments+" arm-context")}
		g.same(p.load(g, "arms/"+point.ID+"/driver-evidence/profile.json"), gateThreeProfile(cases, target, p.operation+"-"+point.ID, point.Rate), "PROFILE")
		templates := gateOperations(seq, spec, arm, true)
		mapping := map[string]string{"start-fresh-target": "submitTarget", "ready": "ready", "mode-pre": "modePre", "create-driver": "createDriver", "start-driver": "startDriver", "plan-http-inside-driver": "prepareDriver", "run-http": "waitHttp", "http-artifacts": "httpArtifacts", "mode-post": "modePost", "stop-target": "stopTarget", "target-terminal": "targetTerminal", "remove-owned-target": "removeTarget", "independent-http-rebuild": "rebuildHttp", "jvm-original": "parseJvmOriginal", "phase-windows": "phaseWindows"}
		for id, key := range mapping {
			g.same(evFind(arm["operations"], "budgetKey", key)["argvTemplate"], templates[id], "OPERATION_TEMPLATE")
		}
		g.same(evFind(arm["operations"], "budgetKey", "cleanupDriver")["argvTemplates"], [][]string{templates["stop-driver"], templates["remove-owned-driver"]}, "DRIVER_CLEANUP_TEMPLATE")
		expected = append(expected, evidenceObject{"runId": run, "httpTaskId": gateTaskID(run + "-http"), "targetTaskId": gateTaskID(run + "-target"), "collectorTaskId": gateTaskID(run + "-collector")})
	}
	g.same(spec["expectedTasks"], expected, "TASK_IDENTITIES")
	return g.err
}
func (p *gatePlan) armWires() ([]json.RawMessage, error) {
	raw, err := p.plan.bytes("sequence.json", 16<<20)
	if err != nil {
		return nil, err
	}
	if evidenceSHA(raw) != p.locked["sequence.json"].SHA256 {
		return nil, p.failure("PLAN_CHANGED")
	}
	return evView(raw).list("physicalArms")
}
