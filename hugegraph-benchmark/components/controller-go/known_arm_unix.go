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
)

func (p *gatePlan) begin(g *gateChecks, name string) {
	g.need(p.spec["runnable"] == true && p.seq["mode"] == "prepare", "NOT_EXECUTED")
	if g.err != nil {
		return
	}
	d := g.read(p.execution, "dispatch.json")
	g.need(d["executed"] == true && evSame(d["executionSpecSha256"], p.ref["executionSpecSha256"]) && matchesString(gateBootID, d["hostBootId"]), "DISPATCH_IDENTITY")
	g.same(g.read(p.plan, name), d, "PLAN_DISPATCH")
	if g.err != nil {
		return
	}
	p.dispatch = d
	var err error
	p.commands, err = p.readCommands()
	g.check(err)
	if err == nil {
		g.need(len(p.commands) > 0 && g.ns(d["startedMonotonicNs"]).Cmp(p.commands[0].start) <= 0, "DISPATCH_WINDOW")
	}
}

func gateIdentity(env *environmentStudy) json.RawMessage {
	id := env.pre.identity
	return evRecord("bootId pid startTimeTicks containerId", id["bootId"], id["pid"], evString(id["startTimeTicks"]), env.container)
}
func gateArmIdentity(arm evidenceObject, issue string) *graphState {
	out := newGraphState()
	for _, key := range []string{"runId", "group", "blockId", "arm"} {
		if evHas(arm, key) {
			out.set(key, arm[key])
		}
	}
	out.set("valid", false)
	out.set("issues", []string{issue})
	return out
}

func (p *gatePlan) knownArm(arm evidenceObject, row *graphState) (*gateLifecycle, error) {
	dir := p.plan.child("arms/" + asText(arm["blockId"]) + "-" + asText(arm["arm"]))
	folder := dir.child("driver-evidence/http-plan")
	raw := folder.child("output")
	stage, err := readNativeRawStage(p.ctx, raw.root, nil)
	if err != nil {
		return nil, err
	}
	report := evDecode(stage.Analysis)
	g := p.checks()
	profile := g.read(dir, "driver-evidence/profile.json")
	g.same(report["profile"], profile, "RAW_PROFILE")
	g.same(profile, p.knownProfile(asText(arm["arm"]), "/evidence"), "FIXED_PROFILE")
	g.need(len(asList(report["runs"])) == 1 && evAt(report, "gates.correctness") == "passed" && evAt(report, "gates.sampleAccounting") == "passed", "HTTP_GATES")
	run := gateItem(report["runs"], 0)
	g.need(evidenceFields(run, evidenceObject{"caseId": "arithmetic-control", "loadId": "open-20", "model": "open", "repeat": 0., "scheduled": 1200., "failed": 0., "dropped": 0., "late": 0.}) && evNumber(run, "correct") >= 1000 && evNumber(run, "correctEndToEndMs.count") == evNumber(run, "correct") && evSame(run["issues"], []string{}), "HTTP_QUALITY")
	task := g.read(folder, "task.json")
	p.checkBindings(g, raw, task, knownImplementation)
	p.checkInputs(g, folder, task, []string{"build.json", "environment.json", "settings.json", "source-verification.json"})
	if g.err != nil {
		return nil, g.err
	}
	env, err := p.controlled(dir.child("environment"), p.settings, asText(profile["endpoint"]))
	if err != nil {
		return nil, err
	}
	l := p.lifecycle(g, arm, dir, env, task)
	if g.err != nil {
		return nil, g.err
	}
	row.set("valid", true)
	row.set("issues", []string{})
	row.set("rawManifestSha256", report["rawManifestSha256"])
	row.set("endToEndP99", evAt(run, "correctEndToEndMs.p99"))
	row.set("observations", run["correct"])
	row.set("diagnostics", evRecord("responseP50 responseP99 endToEndP50 endToEndP95 goodput", evAt(run, "correctResponseMs.p50"), evAt(run, "correctResponseMs.p99"), evAt(run, "correctEndToEndMs.p50"), evAt(run, "correctEndToEndMs.p95"), run["correctCompletedInWindowPerSecond"]))
	l.appendTo(row)
	row.set("javaIdentity", gateIdentity(env))
	return l, nil
}

func (p *gatePlan) knownArms() ([]json.RawMessage, []string, error) {
	g := p.checks()
	p.begin(g, "known-delay-dispatch.json")
	rows := make([]json.RawMessage, len(p.arms))
	actions := make([]*gateLifecycle, len(p.arms))
	seen := map[string]bool{}
	end := new(big.Int)
	issues := []string{}
	complete := true
	for i, v := range p.arms {
		if err := p.ctx.Err(); err != nil {
			return nil, nil, err
		}
		arm := asObject(v)
		row := gateArmIdentity(arm, "KNOWN_ARM_NOT_VERIFIED")
		if g.err == nil {
			action, err := p.knownArm(arm, row)
			if err != nil {
				complete = false
				row.set("issues", []string{gateIssue(err)})
			} else {
				actions[i] = action
				current := evDecode(row.wire())
				invalid := []string{}
				for _, key := range []string{"raw:" + asText(current["rawManifestSha256"]), "driver:" + action.driver, "target:" + action.target, "java:" + evText(current, "javaIdentity.bootId") + ":" + evString(evAt(current, "javaIdentity.pid")) + ":" + evText(current, "javaIdentity.startTimeTicks")} {
					if seen[key] {
						invalid = append(invalid, "KNOWN_PHYSICAL_IDENTITY_REUSED")
						issues = append(issues, "KNOWN_PHYSICAL_IDENTITY_REUSED")
					}
					seen[key] = true
				}
				if g.ns(action.start).Cmp(end) < 0 {
					invalid = append(invalid, "KNOWN_ARM_WINDOWS_OVERLAP")
				}
				end = g.ns(action.end)
				if len(invalid) > 0 {
					complete = false
					row.set("valid", false)
					row.set("issues", invalid)
				}
			}
		}
		rows[i] = row.wire()
	}
	if complete && g.err == nil {
		g.check(p.knownClosure(actions))
	}
	if g.err != nil {
		issues = append(issues, gateIssue(g.err))
	}
	return rows, issues, nil
}
