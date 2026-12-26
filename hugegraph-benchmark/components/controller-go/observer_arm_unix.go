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
	"path/filepath"
	"slices"
	"strings"
)

func (p *gatePlan) observerRaw(dir evidenceRoot, arm evidenceObject) (*graphState, evidenceObject, error) {
	folder := dir.child("driver-evidence/http-plan")
	raw := folder.child("output")
	if _, err := os.Lstat(filepath.Join(raw.root, "raw.lock.json")); err != nil {
		return nil, nil, err
	}
	stage, err := readNativeRawStage(p.ctx, raw.root, nil)
	if err != nil {
		return nil, nil, err
	}
	report := evDecode(stage.Analysis)
	g := p.checks()
	sub := "arms/" + asText(arm["cellId"]) + "/"
	expected := p.load(g, sub+"profile.json")
	target := asObject(expected["target"])
	attached := asList(target["evidenceFiles"])
	if attached == nil {
		return nil, nil, p.failure("RAW_PROFILE")
	}
	names := []string{}
	for _, name := range attached {
		names = append(names, "/evidence/"+filepath.Base(asText(name)))
	}
	target["evidenceFiles"] = names
	g.same(report["profile"], expected, "RAW_PROFILE")
	g.observerProfile(asObject(report["profile"]))
	g.need(len(asList(report["runs"])) == 3 && evAt(report, "gates.correctness") == "passed" && evAt(report, "gates.sampleAccounting") == "passed", "HTTP_GATES")
	values := newGraphState()
	for i, name := range representativeCases {
		run := gateItem(report["runs"], i)
		n := evNumber(run, "correct")
		g.need(evidenceFields(run, evidenceObject{"caseId": name, "loadId": "open-10", "repeat": 0., "scheduled": 1200., "failed": 0., "dropped": 0., "late": 0.}) && n >= 1000 && evSame(run["issues"], []string{}) && evNumber(run, "correctEndToEndMs.count") == n && evNumber(run, "correctResponseMs.count") == n, "HTTP_QUALITY")
		for _, metric := range observerMetrics {
			values.set(name+"."+metric, evRecord("value observations", evAt(run, metric), n))
		}
	}
	task := g.read(folder, "task.json")
	p.checkBindings(g, raw, task, knownImplementation)
	g.need(evidenceFields(asObject(task["plan"]), evidenceObject{"timeoutMs": 609000., "terminateGraceMs": 5000., "effect": "database"}), "HTTP_TASK_BUDGET")
	g.same(evAt(task, "plan.command"), []string{"/node/bin/node", "/source/components/http/workflow.mjs", "--plan", "/evidence/http-plan"}, "HTTP_TASK_COMMAND")
	p.checkInputs(g, folder, task, []string{"build.json", "environment.json", "source-verification.json", "scope.json", sub + "settings.json", sub + "arm-context.json"})
	out := gateArmIdentity(arm, "OBSERVER_ARM_UNVERIFIED")
	out.set("valid", true)
	out.set("issues", []string{})
	out.set("values", values.wire())
	out.set("rawManifestSha256", report["rawManifestSha256"])
	return out, task, g.err
}

func observerTarget(info evidenceObject) evidenceObject {
	return evidenceObject{"Id": info["Id"], "Name": info["Name"], "Image": info["Image"], "User": evAt(info, "Config.User"), "Labels": evAt(info, "Config.Labels")}
}
func (p *gatePlan) observerLifecycle(g *gateChecks, arm evidenceObject, dir evidenceRoot, env *environmentStudy, httpTask evidenceObject) *gateLifecycle {
	run := asText(arm["runId"])
	read := func(suffix string) evidenceObject { return g.read(p.execution, run+"-"+suffix+".json") }
	ready, final, targetFinal := read("ready"), read("driver-final"), read("target-final")
	beforeDriver, beforeTarget := read("driver-prestop"), read("target-prestop")
	httpEnd, targetEnd := read("http-terminal"), read("target-terminal")
	g.same(ready["ready"], env.ready, "READY")
	g.same(observerTarget(targetFinal), observerTarget(env.final), "TARGET_FINAL_IDENTITY")
	g.need(evidenceFields(asObject(targetFinal["State"]), evidenceObject{"Status": "exited", "Running": false, "OOMKilled": false, "ExitCode": 0.}), "TARGET_FINAL_STATE")
	driver := p.driver(g, final, arm, env.container, "")
	p.driver(g, beforeDriver, arm, env.container, driver)
	g.need(evAt(final, "State.Running") == false && evAt(final, "State.OOMKilled") == false && slices.Contains([]float64{0, 143, -15}, evNumber(final, "State.ExitCode")) && evAt(beforeDriver, "State.Running") == true && !jsTruthy(evAt(beforeDriver, "State.OOMKilled")), "DRIVER_NORMAL_STOP")
	g.same(observerTarget(beforeTarget), observerTarget(targetFinal), "TARGET_PRESTOP_IDENTITY")
	g.need(evAt(beforeTarget, "State.Running") == true && evAt(beforeTarget, "State.OOMKilled") == false, "TARGET_PRESTOP_STATE")
	g.task(httpTask, httpEnd, asText(arm["httpRequestId"]))
	g.task(g.read(dir, "environment/task.json"), targetEnd, asText(arm["targetRequestId"]))
	if g.err != nil {
		return nil
	}
	ops := p.observerOperations(arm, driver, env.container, env.ready)
	steps := g.ordered(p.commands, ops, "target pre create start generate plan http artifacts driverStop driverRemove post targetStop targetRemove rebuild")
	if g.err != nil {
		return nil
	}
	g.same(g.commandData(steps["http"]), httpEnd, "HTTP_TERMINAL_COMMAND")
	for _, name := range []string{"create", "start", "driverStop", "driverRemove"} {
		text := steps[name].stdout
		g.need(strings.TrimSpace(text) == driver || name == "driverStop" && text == "Flag --time has been deprecated, use --timeout instead\n"+driver+"\n", "DRIVER_COMMAND_CID")
	}
	g.need(strings.TrimSpace(steps["targetRemove"].stdout) == env.container, "TARGET_REMOVE_CID")
	submitted := g.commandData(steps["target"])
	g.need(submitted["taskId"] == gateTaskID(asText(arm["targetRequestId"])) && evSame(submitted["planDigest"], targetEnd["planDigest"]) && !jsTruthy(submitted["reused"]), "TARGET_SUBMIT")
	checkReply := func(id, from, to string, expected evidenceObject) bool {
		return slices.ContainsFunc(p.commands.find(ops[id]), func(c gateCommand) bool {
			return c.between(steps[from].index, steps[to].index) && evSame(g.commandData(c), expected)
		})
	}
	g.need(checkReply("ready", "target", "pre", ready), "READY_COMMAND")
	g.need(checkReply("targetStatus", "targetStop", "targetRemove", targetEnd) || checkReply("targetStatusAlt", "targetStop", "targetRemove", targetEnd), "TARGET_TERMINAL_COMMAND")
	l := &gateLifecycle{driver: driver, target: env.container, steps: steps, ops: ops, start: steps["target"].startText}
	for _, pair := range []struct {
		id, role, issue string
		before, after   evidenceObject
	}{
		{driver, "driver", "DRIVER_FINAL_COMMAND", beforeDriver, final}, {env.container, "target", "TARGET_FINAL_COMMAND", beforeTarget, targetFinal},
	} {
		inspected := p.commands.find(p.observerInspect(pair.id))
		matches := func(from, to string, info evidenceObject) bool {
			return slices.ContainsFunc(inspected, func(c gateCommand) bool {
				return c.ok() && c.between(steps[from].index, steps[to].index) && evSame(c.value(), []evidenceObject{info})
			})
		}
		g.need(matches(pair.role+"Stop", pair.role+"Remove", pair.after), pair.issue)
		g.need(matches("http", "driverStop", pair.before), "PRESTOP_COMMAND")
		absent := inspected.filter(func(c gateCommand) bool { return c.index > steps[pair.role+"Remove"].index })
		g.need(len(absent) == 1 && absent[0].absent(pair.id), "CID_ABSENCE")
		if pair.role == "target" && len(absent) == 1 {
			l.end = absent[0].endText
		}
	}
	return l
}

func (p *gatePlan) observerArm(arm evidenceObject) (*graphState, *gateLifecycle, error) {
	name := "arms/" + asText(arm["cellId"])
	dir := p.plan.child(name)
	row, task, err := p.observerRaw(dir, arm)
	if err != nil {
		return nil, nil, err
	}
	g := p.checks()
	settings := p.load(g, name+"/settings.json")
	if g.err != nil {
		return nil, nil, g.err
	}
	env, err := p.controlled(dir.child("environment"), settings, gateEndpoint)
	if err != nil {
		return nil, nil, err
	}
	l := p.observerLifecycle(g, arm, dir, env, task)
	if g.err != nil {
		return nil, nil, g.err
	}
	jobs := p.observerJobs(g, arm, l)
	if g.err != nil {
		return nil, nil, g.err
	}
	collector, err := p.observerCollector(dir, arm, l)
	if err != nil {
		return nil, nil, err
	}
	var jvm json.RawMessage
	if arm["jvmObservation"] == true {
		parsed := g.once(p.commands, "jvmParse", l.ops["jvmParse"])
		rechecked := g.once(p.commands, "jvmVerify", l.ops["jvmVerify"])
		g.need(parsed.index > l.steps["rebuild"].index && rechecked.index > parsed.index, "JVM_COMMAND_ORDER")
		if g.err != nil {
			return nil, nil, g.err
		}
		if _, err = p.jvmReport(dir, settings, env); err != nil {
			return nil, nil, err
		}
		jvm = evRecord("enabled verified captureComplete parserRecomputed clockAlignment phaseAttribution", true, true, true, true, "unverified", "unavailable")
	} else {
		g.need(!jsTruthy(settings["jvmObservation"]), "JVM_OFF_SETTING")
		entries, err := os.ReadDir(dir.child("environment/work").root)
		if err != nil {
			return nil, nil, err
		}
		for _, file := range entries {
			g.need(!slices.Contains([]string{"jvm-launch.json", "jvm-runtime.json", "jvm-capture.json"}, file.Name()), "JVM_OFF_DATA")
		}
		jvm = evRecord("enabled verified applicationStdoutStillCaptured", false, true, true)
	}
	row.set("targetCid", l.target)
	row.set("driverCid", l.driver)
	row.set("start", l.start)
	row.set("end", l.end)
	row.set("jobCommandIndices", jobs)
	identity := env.pre.identity
	row.set("javaIdentity", evRecord("bootId pid startTimeTicks", identity["bootId"], identity["pid"], identity["startTimeTicks"]))
	row.set("collector", collector)
	row.set("jvm", jvm)
	return row, l, g.err
}
