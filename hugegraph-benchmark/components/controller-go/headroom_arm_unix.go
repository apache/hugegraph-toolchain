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
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

func (p *gatePlan) headroomArm(arm evidenceObject, wire json.RawMessage) (json.RawMessage, *gateLifecycle, error) {
	cellID, runID := asText(arm["cellId"]), asText(arm["runId"])
	dir := p.plan.child("arms/" + cellID)
	folder := dir.child("driver-evidence/http-plan")
	raw := folder.child("output")
	if _, err := os.Lstat(filepath.Join(raw.root, "raw.lock.json")); err != nil {
		return nil, nil, err
	}
	// Both window reports consume the exact same verified trace. The windows
	// form two different partitions and must never be added together.
	policy := arrivalPolicy{10000, 50, 1000}
	completions := archiveWindows{mode: "completion-windows", policy: policy}
	arrivals := archiveWindows{mode: "phase-windows", policy: policy, completion: &completions}
	digest, err := completionInput(p.ctx, raw.root)
	if err != nil {
		return nil, nil, err
	}
	stage, err := readNativeRawStage(p.ctx, raw.root, &arrivals)
	if err != nil {
		return nil, nil, err
	}
	report := evDecode(stage.Analysis)
	g := p.checks()
	profile := p.load(g, "arms/"+cellID+"/driver-evidence/profile.json")
	g.same(report["profile"], profile, "RAW_PROFILE")
	runs := asList(report["runs"])
	seen := map[string]bool{}
	for _, row := range runs {
		seen[evText(row, "caseId")] = true
	}
	g.need(len(runs) == 3 && len(seen) == 3 && evAt(report, "gates.sampleAccounting") == "passed" && evAt(report, "gates.evidenceIntegrity") == "passed", "RAW_RUNS")
	task := g.read(folder, "task.json")
	p.checkBindings(g, raw, task, knownImplementation)
	p.checkInputs(g, folder, task, []string{"build.json", "environment.json", "settings.json", "source-verification.json", "arms/" + cellID + "/arm-context.json"})
	if g.err != nil {
		return nil, nil, g.err
	}
	env, err := p.controlled(dir.child("environment"), p.settings, asText(profile["endpoint"]))
	if err != nil {
		return nil, nil, err
	}
	l := p.lifecycle(g, arm, dir, env, task)
	if g.err != nil {
		return nil, nil, g.err
	}
	summary, err := p.headroomObservers(dir, arm, env, l)
	if err != nil {
		return nil, nil, err
	}
	g.need(report["rawManifestSha256"] == digest && len(arrivals.runs) == len(runs) && len(completions.runs) == len(runs), "WINDOW_SOURCE")
	cpu := p.headroomCPU(g, runID, int(evNumber(arm, "driverCpus")), l)
	if g.err != nil {
		return nil, nil, g.err
	}
	cells, completed := []json.RawMessage{}, []json.RawMessage{}
	for i, v := range runs {
		row := asObject(v)
		g.need(slices.Contains(representativeCases, asText(row["caseId"])) && row["loadId"] == "open-"+strconv.Itoa(int(evNumber(arm, "ratePerSecond"))) && row["repeat"] == 0. && evNumber(row, "scheduled") == evNumber(arm, "ratePerSecond")*120, "RUN_SCOPE")
		original := g.read(raw, "runs/"+asText(row["id"])+".json")
		g.phaseCPU(asList(original["phases"]))
		if g.err != nil {
			return nil, nil, g.err
		}
		cells = append(cells, headroomCell(row, runID, arrivals.runs[i]))
		fields := evView(completions.runs[i])
		completed = append(completed, evRecord("caseId windows drain definitions", fields["caseId"], fields["windows"], fields["drain"], json.RawMessage(completionDefinitions)))
	}
	out, err := readGraphState(wire)
	if err != nil {
		return nil, nil, err
	}
	out.remove("operations")
	out.set("workflowDriverCpu", cpu)
	out.set("finalCommandFinishedMonotonicNs", l.steps["phase-windows"].endText)
	out.set("valid", true)
	out.set("issues", []string{})
	l.appendTo(out)
	out.set("rawManifestSha256", digest)
	out.set("cells", cells)
	out.set("completionWindows", completed)
	out.set("resourceSummary", summary)
	out.set("jvmSummary", evRecord("evidenceIntegrity parserRecomputed", "passed", true))
	id := env.pre.identity
	out.set("javaIdentity", evRecord("bootId pid startTimeTicks", id["bootId"], id["pid"], evString(id["startTimeTicks"])))
	return out.wire(), l, nil
}

func (g *gateChecks) headroomIdentities(arms []json.RawMessage) {
	seen := map[string]bool{}
	end := new(big.Int)
	for _, wire := range arms {
		row := evDecode(wire)
		if row["valid"] != true {
			continue
		}
		run := asText(row["runId"])
		keys := []string{"arm:" + run, "raw:" + asText(row["rawManifestSha256"]), "driver:" + asText(row["driverCid"]), "target:" + asText(row["targetCid"]), "java:" + evText(row, "javaIdentity.bootId") + ":" + evString(evAt(row, "javaIdentity.pid")) + ":" + evText(row, "javaIdentity.startTimeTicks")}
		for _, cell := range asList(row["cells"]) {
			keys = append(keys, "run:"+run+"/"+evText(cell, "runId"))
		}
		for _, key := range keys {
			g.need(!seen[key], "PHYSICAL_IDENTITY_REUSED")
			seen[key] = true
		}
		g.need(g.ns(row["start"]).Cmp(end) >= 0, "ARM_WINDOWS_OVERLAP")
		end = g.ns(row["finalCommandFinishedMonotonicNs"])
	}
}

func (p *gatePlan) headroomClosure(g *gateChecks, actions []*gateLifecycle) {
	units := headroomUnits(g, p.seq)
	allowed, used := map[string]bool{}, map[int]bool{}
	jobs := map[string]gateCommands{}
	docker := asText(p.spec["dockerExecutable"])
	for _, unit := range units {
		cmd := gateUnitCommand(unit)
		gateAllowed(allowed, cmd)
		jobs[unit] = p.commands.find(cmd)
	}
	for i, l := range actions {
		for id, argv := range l.ops {
			if id != "wait-original-http" {
				gateAllowed(allowed, argv)
			}
		}
		for _, id := range []string{l.target, l.driver, evText(p.arms[i], "runId") + "-driver"} {
			gateAllowed(allowed, p.inspect(id))
		}
		gateAllowed(allowed, []string{docker, "inspect", l.target})
		gateAllowed(allowed, []string{docker, "stats", "--no-stream", "--format", "{{json .}}", l.target, l.driver})
		first, last := l.steps["start-fresh-target"], l.steps["phase-windows"]
		for _, unit := range units {
			prior := jobs[unit].filter(func(c gateCommand) bool {
				return c.index < first.index && (i == 0 || c.start.Cmp(actions[i-1].steps["phase-windows"].end) >= 0)
			})
			next := jobs[unit].filter(func(c gateCommand) bool {
				return c.index > last.index && (i+1 == len(actions) || c.end.Cmp(actions[i+1].steps["start-fresh-target"].start) < 0)
			})
			if len(prior) == 0 || len(next) == 0 {
				g.need(false, "PRE_POST_UNIT_MISSING")
				return
			}
			for _, c := range []gateCommand{prior[len(prior)-1], next[0]} {
				g.need(!used[c.index], "UNIT_WINDOW_REUSED")
				used[c.index] = true
				fields := g.job(c, unit, gateProtectedUnit)
				g.need(matchesString(nodeDecimal, fields["MainPID"]), "UNIT_IDENTITY")
			}
		}
	}
	g.need(len(used) == len(p.commands.filter(func(c gateCommand) bool { return c.word(0) == "/usr/bin/systemctl" })), "UNIT_UNASSOCIATED")
	g.declared(p.commands, allowed)
}

func (p *gatePlan) headroomArms(g *gateChecks) ([]json.RawMessage, int, error) {
	wires, err := p.armWires()
	if err != nil {
		return nil, 0, err
	}
	arms := make([]json.RawMessage, len(wires))
	actions := make([]*gateLifecycle, len(wires))
	verified := 0
	for i, point := range headroomGrid() {
		if err := p.ctx.Err(); err != nil {
			return nil, 0, err
		}
		arm := asObject(p.arms[i])
		issue := "HEADROOM_ARM_NOT_VERIFIED"
		if g.err == nil {
			result, step, err := p.headroomArm(arm, wires[i])
			if err == nil {
				arms[i], actions[i] = result, step
				verified++
				continue
			}
			issue = gateIssue(err)
		}
		arms[i] = evRecord("runId blockId ratePerSecond driverCpus cellId valid issues", arm["runId"], point.Block, point.Rate, point.CPUs, point.ID, false, []string{issue})
	}
	g.headroomIdentities(arms)
	if g.err == nil && verified == len(arms) {
		p.headroomClosure(g, actions)
	}
	return arms, verified, nil
}
