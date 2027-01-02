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
	"slices"
	"strings"
)

// Reconstruct the workflow solely from immutable records. Container ownership,
// isolation, task identities, stop outcomes and order must agree independently.
func (p *gatePlan) driver(g *gateChecks, info, arm evidenceObject, target, expected string) string {
	cid, run := asText(info["Id"]), asText(arm["runId"])
	g.need(evSHA(cid) && (expected == "" || cid == expected), "DRIVER_ID")
	config, h := asObject(info["Config"]), asObject(info["HostConfig"])
	driver := asObject(p.spec["driver"])
	family, wait, entry, owner := "known-delay", "180", "DRIVER_ENTRYPOINT", "DRIVER_OWNER"
	cpu := 1.
	switch p.code {
	case "HEADROOM":
		family, wait, entry = "driver-headroom", "900", "DRIVER_COMMAND"
		cpu = evNumber(arm, "driverCpus")
	case "OBSERVER":
		family, wait, owner = "observer-cost", "960", "DRIVER_IDENTITY"
		driver = asObject(p.runtime["driver"])
	}
	g.need(info["Name"] == "/"+run+"-driver" && evSame(info["Image"], driver["image"]) && asObject(config["Labels"])["org.apache.hugegraph.hgbench."+family+".request"] == run && config["User"] == p.spec["owner"] && config["WorkingDir"] == "/source", owner)
	g.same(config["Entrypoint"], []any{driver["python"]}, entry)
	g.same(config["Cmd"], []string{"-B", "-c", "import time; time.sleep(" + wait + ")"}, entry)
	ok := evidenceFields(h, evidenceObject{"NetworkMode": "container:" + target, "ReadonlyRootfs": true, "Memory": 805306368., "MemorySwap": 805306368., "NanoCpus": cpu * 1e9, "PidsLimit": 128., "Init": true}) && len(asList(h["CapAdd"])) == 0 && slices.Contains(asList(h["SecurityOpt"]), any("no-new-privileges:true")) && evAt(h, "RestartPolicy.Name") == "no" && evAt(h, "LogConfig.Type") == "none" && len(asObject(h["PortBindings"])) == 0 && len(asList(h["Devices"])) == 0 && !jsTruthy(h["PidMode"])
	if p.code == "OBSERVER" {
		ok = ok && !jsTruthy(h["Privileged"])
	} else {
		ok = ok && h["Privileged"] == false
	}
	if p.code != "KNOWN" {
		ok = ok && !jsTruthy(h["PublishAllPorts"])
	}
	if p.code == "HEADROOM" {
		for _, ports := range asObject(evAt(info, "NetworkSettings.Ports")) {
			ok = ok && !jsTruthy(ports)
		}
	}
	g.need(ok, "DRIVER_ISOLATION")
	g.same(h["CapDrop"], []string{"ALL"}, "DRIVER_ISOLATION")
	g.same(h["Tmpfs"], evidenceObject{"/tmp": "rw,nosuid,nodev,noexec,size=67108864"}, "DRIVER_ISOLATION")
	mounts := map[string][]any{}
	for _, m := range asList(info["Mounts"]) {
		mounts[evText(m, "Destination")] = []any{evAt(m, "Source"), evAt(m, "RW")}
	}
	g.need(len(asList(info["Mounts"])) == 3, "DRIVER_MOUNTS")
	g.same(mounts, map[string][]any{"/source": {p.spec["sourceRoot"], false}, "/node": {p.runtime["nodeHome"], false}, "/evidence": {asText(arm["directory"]) + "/driver-evidence", true}}, "DRIVER_MOUNTS")
	return cid
}

func (g *gateChecks) finalTarget(actual, sealed evidenceObject) {
	if g.prefix == "KNOWN" {
		project := func(value evidenceObject) evidenceObject {
			labels := asObject(evAt(value, "Config.Labels"))
			attempt := asText(labels[studyLabel+".attempt"])
			g.need(evSHA(value["Id"]) && matchesString(studyImage, value["Image"]) && matchesString(gateOwner, evAt(value, "Config.User")) && studyID.MatchString(attempt) && evSHA(labels[studyLabel+".plan"]) && studyID.MatchString(strings.TrimPrefix(asText(value["Name"]), "/hgbench-http-")) && strings.HasPrefix(asText(value["Name"]), "/hgbench-http-"), "TARGET_FINAL_IDENTITY")
			return evidenceObject{"Id": value["Id"], "Name": value["Name"], "Image": value["Image"], "User": evAt(value, "Config.User"), "attempt": attempt, "plan": labels[studyLabel+".plan"]}
		}
		g.same(project(actual), project(sealed), "TARGET_ENVIRONMENT_FINAL")
		return
	}
	for _, key := range []string{"Id", "Name", "Image", "Config", "HostConfig", "State"} {
		g.same(actual[key], sealed[key], "TARGET_FINAL_ENVIRONMENT")
	}
	mounts := func(v evidenceObject) evidenceObject {
		out := evidenceObject{}
		items := asList(v["Mounts"])
		g.need(items != nil, "TARGET_FINAL_MOUNT_IDENTITY")
		for _, item := range items {
			name := evText(item, "Destination")
			g.need(name != "" && !evHas(out, name), "TARGET_FINAL_MOUNT_IDENTITY")
			out[name] = item
		}
		return out
	}
	g.same(mounts(actual), mounts(sealed), "TARGET_FINAL_ENVIRONMENT")
}

type gateLifecycle struct {
	driver, target, digest, start, end string
	ops                                map[string][]string
	steps                              map[string]gateCommand
}

func (g *gateChecks) stopped(actual evidenceObject, driver bool) {
	state := asObject(actual["State"])
	ok := evidenceFields(state, evidenceObject{"Running": false, "OOMKilled": false, "Status": "exited"})
	if driver {
		g.need(ok && slices.Contains([]float64{0, 143, -15}, evNumber(state, "ExitCode")), "DRIVER_STOP")
	} else {
		g.need(ok && state["ExitCode"] == 0., "TARGET_STOP")
	}
}
func (p *gatePlan) inspect(cid string) []string {
	return []string{asText(p.spec["dockerExecutable"]), "inspect", "--type", "container", cid}
}

func (p *gatePlan) lifecycle(g *gateChecks, arm evidenceObject, dir evidenceRoot, env *environmentStudy, httpTask evidenceObject) *gateLifecycle {
	run, request := asText(arm["runId"]), asText(arm["requestId"])
	read := func(id string) evidenceObject { return g.read(p.execution, run+"-"+id+".json") }
	ready, httpEnd, targetEnd := read("ready"), read("http-terminal"), read("target-terminal")
	driverFinal, targetFinal := read("driver-final"), read("target-final")
	targetTask := g.read(dir, "environment/task.json")
	target := env.container
	g.same(evAt(ready, "container.id"), target, "READY_CID")
	g.same(ready["ready"], env.ready, "READY_RECEIPT")
	driver := p.driver(g, driverFinal, arm, target, "")
	g.same(targetFinal["Id"], target, "TARGET_FINAL_ID")
	g.stopped(targetFinal, false)
	g.finalTarget(targetFinal, env.final)
	g.stopped(driverFinal, true)
	digest := g.task(httpTask, httpEnd, request)
	g.task(targetTask, targetEnd, run+"-target")
	timeout := 145000.
	head := p.code == "HEADROOM"
	if head {
		timeout = 609000
	}
	plan := asObject(httpTask["plan"])
	command := asList(plan["command"])
	g.need(plan["timeoutMs"] == timeout && plan["terminateGraceMs"] == 5000. && len(command) >= 4 && evSame(command[:4], []string{"/node/bin/node", "/source/components/http/workflow.mjs", "--plan", "/evidence/http-plan"}), "HTTP_TASK_COMMAND")
	ops := gateOperations(p.seq, p.spec, arm, head)
	resolveGateOperations(ops, target, driver, evText(ready, "ready.jcmdExecutable"), evString(evAt(ready, "ready.java.pid")), gateTaskID(request), gateTaskID(asText(arm["collectorRequestId"])))
	steps := g.ordered(p.commands, ops, "start-fresh-target mode-pre create-driver start-driver plan-http-inside-driver run-http http-artifacts stop-driver remove-owned-driver mode-post stop-target remove-owned-target independent-http-rebuild")
	l := &gateLifecycle{driver: driver, target: target, digest: digest, steps: steps, ops: ops, start: steps["start-fresh-target"].startText}
	if g.err != nil {
		return l
	}
	start := g.commandData(steps["start-fresh-target"])
	g.need(start["taskId"] == gateTaskID(run+"-target") && start["planDigest"] == targetTask["digest"] && start["reused"] != true, "TARGET_SUBMISSION")
	g.same(g.commandData(steps["run-http"]), httpEnd, "HTTP_TERMINAL_COMMAND")
	reply := func(id, from, to string, expected evidenceObject) bool {
		for _, c := range p.commands.find(ops[id]) {
			if c.between(steps[from].index, steps[to].index) && evSame(g.commandData(c), expected) {
				return true
			}
		}
		return false
	}
	g.need(reply("target-terminal", "stop-target", "remove-owned-target", targetEnd), "TARGET_TERMINAL_COMMAND")
	g.need(reply("ready", "start-fresh-target", "mode-pre", ready), "READY_COMMAND")
	before, running, final := false, false, false
	for _, cid := range []string{driver, run + "-driver"} {
		for _, c := range p.commands.find(p.inspect(cid)) {
			if c.exit != 0 {
				continue
			}
			g.need(c.clean, "DRIVER_INSPECT_ERROR")
			values := asList(c.value())
			g.need(len(values) == 1, "DRIVER_INSPECT")
			info := gateItem(values, 0)
			p.driver(g, info, arm, target, driver)
			healthy := evAt(info, "State.Running") == true && !jsTruthy(evAt(info, "State.OOMKilled"))
			before = before || healthy && c.between(steps["start-driver"].index, steps["plan-http-inside-driver"].index)
			running = running || healthy && c.between(steps["http-artifacts"].index, steps["stop-driver"].index)
			final = final || c.between(steps["stop-driver"].index, steps["remove-owned-driver"].index) && evSame(info, driverFinal)
		}
	}
	g.need(before && running && final, "DRIVER_RUNNING_AND_FINAL")
	for _, pair := range [][2]string{{driver, "remove-owned-driver"}, {target, "remove-owned-target"}} {
		absent := p.commands.find(p.inspect(pair[0])).filter(func(c gateCommand) bool { return c.index > steps[pair[1]].index })
		g.need(len(absent) == 1 && absent[0].absent(pair[0]), "EXACT_CID_ABSENCE")
		if len(absent) == 1 && pair[0] == target {
			l.end = absent[0].endText
		}
	}
	g.need(slices.ContainsFunc(p.commands.find(p.inspect(target)), func(c gateCommand) bool {
		return c.ok() && c.between(steps["stop-target"].index, steps["remove-owned-target"].index) && evSame(c.value(), []any{targetFinal})
	}), "TARGET_FINAL_COMMAND")
	g.need(steps["mode-pre"].contains(env.pre.window) && steps["mode-post"].contains(env.post.window), "MODE_COMMAND_WINDOW")
	return l
}
func (l *gateLifecycle) window() []int {
	return []int{l.steps["start-fresh-target"].index, l.steps["remove-owned-target"].index}
}
func (l *gateLifecycle) appendTo(report *graphState) {
	report.set("driverCid", l.driver)
	report.set("targetCid", l.target)
	report.set("httpDigest", l.digest)
	report.set("start", l.start)
	report.set("end", l.end)
	report.set("commandWindow", l.window())
}
