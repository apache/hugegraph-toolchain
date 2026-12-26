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
	"path/filepath"
	"slices"
)

func (p *gatePlan) collector(dir evidenceRoot, expected evidenceObject, roles map[string]evidenceObject, begin, end string) (*resourceReplay, error) {
	folder := dir.child("collector")
	s, entry, err := resourceDocuments(folder)
	if err != nil {
		return nil, err
	}
	s.expected = roles
	boot, source := asText(p.dispatch["hostBootId"]), p.source["components/http/resource-collector.py"]
	if err = s.init(boot, source, expected); err != nil {
		return nil, err
	}
	if err = s.stream(folder, entry); err != nil {
		return nil, err
	}
	_, err = s.controlledStop(dir, evidenceObject{"workflowStartedMonotonicNs": begin, "workflowFinishedMonotonicNs": end}, boot)
	if err != nil {
		return nil, err
	}
	s.clock, err = replayCollectorClock(s.summary, s.summaryWire, boot, source, "", false)
	if err != nil {
		return nil, err
	}
	if s.origin != "linux-procfs" {
		return nil, p.failure("RESOURCE_VERIFICATION")
	}
	for role := range roles {
		for _, field := range []string{"oomKillsWithinObservedIntervals", "pidFailuresWithinObservedIntervals"} {
			if value := asObject(s.observed[role])[field]; value != nil && value != "0" {
				return nil, p.failure("RESOURCE_VERIFICATION")
			}
		}
	}
	return s, nil
}

func (p *gatePlan) jvmReport(dir evidenceRoot, settings evidenceObject, env *environmentStudy) (json.RawMessage, error) {
	process := maps.Clone(asObject(env.ready["java"]))
	parsed := "jvm-original"
	if p.code == "OBSERVER" {
		parsed = "jvm-rebuilt"
		process = maps.Clone(env.pre.identity)
	}
	if process == nil {
		return nil, p.failure("JVM_VERIFICATION")
	}
	process["hostBootId"] = p.dispatch["hostBootId"]
	j := jvmStudy{root: dir.child("environment"), parsed: dir.child(parsed), source: evidenceRoot{p.ctx, filepath.Join(filepath.Dir(p.dist), "components/http")}, expected: evidenceObject{"settings": settings, "hostBootId": p.dispatch["hostBootId"], "environmentPlanSha256": env.planSHA, "processIdentity": process}}
	result, err := j.verify()
	if err != nil {
		return nil, err
	}
	if !evidenceFields(evDecode(result), evidenceObject{"evidenceIntegrity": "passed", "parserRecomputed": true, "captureComplete": true, "rawComplete": true, "observationStatus": "completed"}) {
		return nil, p.failure("JVM_VERIFICATION")
	}
	return result, nil
}

func (g *gateChecks) collectorTask(task, terminal evidenceObject, root string, arm, runtime evidenceObject, collectorSHA, specSHA string) {
	g.task(task, terminal, asText(arm["collectorRequestId"]))
	dir := asText(arm["directory"])
	script := root + "/components/http/resource-collector.py"
	g.same(evAt(task, "plan.command"), []any{runtime["hostPython"], "-B", script, "collect", "--spec", dir + "/collector-spec.json", "--out", dir + "/collector", "--json"}, "COLLECTOR_COMMAND")
	g.need(collectorSHA != "" && evFileSHA(task["files"], script) == collectorSHA, "COLLECTOR_SOURCE")
	g.need(evAt(task, "plan.timeoutMs") == 810000. && evAt(task, "plan.terminateGraceMs") == 5000. && evFileSHA(task["files"], dir+"/collector-spec.json") == specSHA, "COLLECTOR_TASK")
}

func expectedGateRole(identity evidenceObject, member string, cpu, memory, pids float64) evidenceObject {
	return evidenceObject{"hostPid": identity["pid"], "startTimeTicks": identity["startTimeTicks"], "cgroupMember": member, "limits": evidenceObject{"cpus": cpu, "memoryBytes": memory, "pids": pids}}
}
func (p *gatePlan) headroomObservers(dir evidenceRoot, arm evidenceObject, env *environmentStudy, l *gateLifecycle) (json.RawMessage, error) {
	g := p.checks()
	once := func(id string) gateCommand {
		rows := p.commands.find(l.ops[id])
		if len(rows) != 1 || !rows[0].ok() {
			g.need(false, "OBSERVER_COMMAND:"+id)
			return gateCommand{index: -1}
		}
		return rows[0]
	}
	plan, start, artifact, verify := once("collector-plan"), once("collector-start"), once("collector-artifacts"), once("resource-verify")
	original, independent, windows := once("jvm-original"), once("jvm-verify"), once("phase-windows")
	run, artifacts := l.steps["run-http"], l.steps["http-artifacts"]
	g.need(plan.index < start.index && start.index < run.index && artifacts.index < artifact.index && artifact.index < verify.index && verify.index < l.steps["stop-driver"].index && l.steps["remove-owned-target"].index < original.index && original.index < independent.index && independent.index < windows.index, "OBSERVER_ORDER")
	l.steps["phase-windows"] = windows
	spec, data := g.document(dir, "collector-spec.json")
	g.same(spec, g.read(dir, "collector/spec.json"), "COLLECTOR_SPEC")
	bound := g.read(dir, "collector-binding-template.json")
	delete(bound, "dispatchable")
	bound["kind"], bound["roles"] = "http-resource-collection", spec["roles"]
	g.same(spec, bound, "COLLECTOR_LATE_BINDING")
	g.need(evidenceFields(spec, evidenceObject{"kind": "http-resource-collection", "intervalMs": 1000., "durationMs": 800000., "maxSamples": 801., "maxOutputBytes": float64(32 << 20)}) && len(asList(spec["roles"])) == 2, "COLLECTOR_LIMITS")
	anchors, first := g.read(dir, "collector-anchor-before.json"), g.read(dir, "collector-first-sample.json")
	g.same(first["identities"], anchors["identities"], "FIRST_ANCHORS")
	if g.err != nil {
		return nil, g.err
	}
	roles := map[string]evidenceObject{}
	for _, role := range []string{"target", "driver"} {
		cid, cpu, memory, pids := l.target, 2., float64(2<<30), 256.
		if role == "driver" {
			cid, cpu, memory, pids = l.driver, evNumber(arm, "driverCpus"), 805306368., 128.
		}
		identity := asObject(evAt(anchors, "identities."+role))
		record := asObject(evAt(anchors, "records."+role))
		g.need(identity["bootId"] == p.dispatch["hostBootId"] && evSame(evFind(spec["roles"], "role", role)["hostPid"], identity["pid"]), "COLLECTOR_ANCHOR")
		member := g.anchor(record, identity, cid, asText(p.spec["owner"]))
		found := slices.ContainsFunc(p.commands, func(c gateCommand) bool {
			if !c.ok() || c.word(0) != asText(p.spec["dockerExecutable"]) || c.word(1) != "inspect" {
				return false
			}
			for _, info := range asList(c.value()) {
				if evAt(info, "Id") == cid && evAt(info, "State.Running") == true && evSame(evAt(info, "State.Pid"), identity["pid"]) {
					return true
				}
			}
			return false
		})
		g.need(found, "COLLECTOR_DOCKER_PID")
		roles[role] = expectedGateRole(identity, member, cpu, memory, pids)
	}
	marker := g.read(dir, "collector-stop.json")
	end := g.ns(marker["workflowFinishedMonotonicNs"])
	g.need(run.end.Cmp(end) <= 0 && end.Cmp(artifacts.start) <= 0, "HTTP_HOST_ENVELOPE")
	after := asObject(g.read(dir, "collector-verified.json")["anchorAfter"])
	g.same(after["identities"], anchors["identities"], "COLLECTOR_FINAL_ANCHORS")
	for role, cid := range map[string]string{"target": l.target, "driver": l.driver} {
		g.anchor(asObject(evAt(after, "records."+role)), asObject(evAt(anchors, "identities."+role)), cid, asText(p.spec["owner"]))
	}
	if g.err != nil {
		return nil, g.err
	}
	s, err := p.collector(dir, spec, roles, run.startText, end.String())
	if err != nil {
		return nil, err
	}
	g.need(evAt(first, "sample.index") == 0. && evSame(evAt(first, "sample.finishedMonotonicNs"), s.first["finishedMonotonicNs"]), "FIRST_SAMPLE")
	task := g.read(dir, "collector-task.json")
	submission := g.commandData(start)
	g.need(submission["taskId"] == gateTaskID(asText(arm["collectorRequestId"])) && evSame(submission["planDigest"], task["digest"]) && submission["reused"] != true, "COLLECTOR_SUBMISSION")
	var terminal evidenceObject
	for _, c := range p.commands.find(l.ops["collector-status"]) {
		if !c.between(run.index, artifact.index) {
			continue
		}
		check := p.checks()
		data := check.commandData(c)
		if check.err == nil && data["state"] == "completed" {
			terminal = data
			break
		}
	}
	g.collectorTask(task, terminal, asText(p.spec["sourceRoot"]), arm, p.runtime, p.source["components/http/resource-collector.py"], evidenceSHA(data))
	if g.err != nil {
		return nil, g.err
	}
	if _, err = p.jvmReport(dir, p.settings, env); err != nil {
		return nil, err
	}
	return s.verifiedSummary([]string{}), nil
}
