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
	"os"
	"slices"
	"strings"
)

func (p *gatePlan) inspectObserver(g *gateChecks, l *gateLifecycle, role string, arm evidenceObject) evidenceObject {
	cid := l.target
	if role == "driver" {
		cid = l.driver
	}
	for _, cmd := range p.commands.find(p.observerInspect(cid)) {
		if !cmd.ok() || !cmd.between(l.steps["start"].index, l.steps["driverStop"].index) {
			continue
		}
		info := gateItem(cmd.value(), 0)
		if info["Id"] != cid || evAt(info, "State.Running") != true || jsTruthy(evAt(info, "State.OOMKilled")) {
			continue
		}
		if role == "driver" {
			p.driver(g, info, arm, l.target, l.driver)
		}
		return info
	}
	g.need(false, "RUNNING_INSPECT")
	return nil
}
func (p *gatePlan) observerCollector(dir evidenceRoot, arm evidenceObject, l *gateLifecycle) (json.RawMessage, error) {
	g := p.checks()
	if arm["collector"] != true {
		items, err := os.ReadDir(dir.root)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			g.need(!strings.HasPrefix(item.Name(), "collector") || item.Name() == "collector-off.json", "COLLECTOR_OFF_DATA")
		}
		for _, c := range p.commands {
			g.need(!slices.Contains(c.argv, asText(arm["runId"])+"-collector"), "COLLECTOR_OFF_COMMAND")
		}
		return evRecord("enabled verified", false, true), g.err
	}
	spec, data := g.document(dir, "collector-spec.json")
	template := g.read(dir, "collector-binding-template.json")
	anchors, first, saved := g.read(dir, "collector-anchor-before.json"), g.read(dir, "collector-first-sample.json"), g.read(dir, "collector-verified.json")
	task := g.read(dir, "collector-task.json")
	dispatchable := template["dispatchable"]
	delete(template, "dispatchable")
	template["kind"] = "http-resource-collection"
	roles := []evidenceObject{}
	for _, role := range []string{"target", "driver"} {
		roles = append(roles, evidenceObject{"role": role, "hostPid": evAt(anchors, "identities."+role+".pid")})
	}
	template["roles"] = roles
	g.same(spec, template, "COLLECTOR_BINDING")
	g.need(evidenceFields(spec, evidenceObject{"durationMs": 800000., "intervalMs": 1000., "maxSamples": 801., "maxOutputBytes": float64(32 << 20), "filesystemPath": p.spec["planRoot"]}) && dispatchable == false, "COLLECTOR_BUDGET")
	stop := g.read(dir, "collector-stop.json")
	http := l.steps["http"]
	end := g.ns(stop["workflowFinishedMonotonicNs"])
	g.need(end.Cmp(http.end) >= 0 && g.ns(stop["stopRequestedMonotonicNs"]).Cmp(end) >= 0, "COLLECTOR_STOP_WINDOW")
	expected := map[string]evidenceObject{}
	for _, role := range []string{"target", "driver"} {
		id := asObject(evAt(anchors, "identities."+role))
		g.need(id["bootId"] == p.dispatch["hostBootId"], "COLLECTOR_BOOT")
		g.same(evAt(first, "identities."+role), id, "FIRST_IDENTITY")
		g.same(evAt(saved, "anchorAfter.identities."+role), id, "END_IDENTITY")
		info := p.inspectObserver(g, l, role, arm)
		var group string
		for i, snapshot := range []evidenceObject{anchors, first, asObject(saved["anchorAfter"])} {
			record := asObject(evAt(snapshot, "records."+role))
			g.need(evSame(record["hostPid"], evAt(info, "State.Pid")) && record["role"] == role, "ANCHOR_PID")
			member := g.anchor(record, id, "", asText(p.spec["owner"]))
			if i == 0 {
				group = member
			}
		}
		if role == "target" {
			expected[role] = expectedGateRole(id, group, 2, 2<<30, 256)
		} else {
			expected[role] = expectedGateRole(id, group, 1, 805306368, 128)
		}
	}
	request := asText(arm["collectorRequestId"])
	g.task(task, asObject(saved["terminal"]), request)
	g.need(g.ns(evAt(first, "sample.finishedMonotonicNs")).Cmp(http.start) <= 0, "FIRST_SAMPLE_AFTER_HTTP")
	source := g.read(dir, "collector-task.source.json")
	root, script := asText(arm["directory"]), asText(p.spec["sourceRoot"])+"/components/http/resource-collector.py"
	command := []any{p.runtime["hostPython"], "-B", script, "collect", "--spec", root + "/collector-spec.json", "--out", root + "/collector", "--json"}
	wanted := evidenceObject{"schemaVersion": 1, "kind": "component-task", "name": "observer-cost-collector", "command": command, "cwd": root, "trackedFiles": []string{script, root + "/collector-spec.json"}, "effect": "filesystem", "timeoutMs": 810000, "terminateGraceMs": 5000, "maxLogBytes": 1 << 20}
	g.same(source, wanted, "COLLECTOR_TASK_SOURCE_PLAN")
	frozen := asList(evAt(task, "plan.command"))
	if len(frozen) == 0 || !gateAbsolute(frozen[0]) {
		g.need(false, "COLLECTOR_PYTHON")
		return nil, g.err
	}
	command[0] = frozen[0]
	g.same(task["plan"], wanted, "COLLECTOR_FROZEN_TASK")
	once := func(id string) gateCommand { return g.once(p.commands, id, l.ops[id]) }
	planned, submitted := once("collectorPlan"), once("collectorStart")
	reply := g.commandData(submitted)
	g.need(planned.index < submitted.index && submitted.index < http.index && evSame(reply["planDigest"], task["digest"]) && reply["taskId"] == gateTaskID(request) && !jsTruthy(reply["reused"]), "COLLECTOR_SUBMIT")
	g.need(slices.ContainsFunc(p.commands.find(l.ops["collectorStatus"]), func(c gateCommand) bool {
		return c.between(http.index, l.steps["driverStop"].index) && evSame(g.commandData(c), saved["terminal"])
	}), "COLLECTOR_TERMINAL_COMMAND")
	artifact, review := once("collectorArtifacts"), once("collectorVerify")
	g.need(artifact.index > http.index && review.index > artifact.index && review.index < l.steps["driverStop"].index, "COLLECTOR_REVIEW_ORDER")
	g.need(evFileSHA(task["files"], script) == p.source["components/http/resource-collector.py"] && evFileSHA(task["files"], root+"/collector-spec.json") == evidenceSHA(data), "COLLECTOR_TASK_SOURCE")
	if g.err != nil {
		return nil, g.err
	}
	s, err := p.collector(dir, spec, expected, http.startText, end.String())
	if err != nil {
		return nil, err
	}
	g.need(s.coverage == "observed-metrics-present", "COLLECTOR_QUALITY")
	g.same(s.first, first["sample"], "FIRST_SAMPLE_RAW")
	observed := newGraphState()
	s.writeTo(observed)
	return evRecord("enabled verified sampleCount summarySha256 observedResources clockAlignment coverageScope", true, true, s.count, s.summarySHA, observed.get("resourceObserved"), "unverified", "host foreground CLI envelope, not raw phase timestamps"), g.err
}
