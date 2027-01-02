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
	"regexp"
	"slices"
	"strings"
)

// Match immutable observer003 receipts. No recorded command is ever executed.
var observerTemplate = map[string][]string{
	"create":             {"{{dockerExecutable}}", "create", "--name", "{{runId}}-driver", "--cidfile", "{{directory}}/driver.id", "--pull=never", "--restart", "no", "--init", "--label", "org.apache.hugegraph.hgbench.observer-cost.request={{runId}}", "--network", "container:{{target}}", "--user", "{{owner}}", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--cpus", "1", "--memory", "{{memoryBytes}}", "--memory-swap", "{{memoryBytes}}", "--pids-limit", "{{pids}}", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size={{tmpfsBytes}}", "--log-driver", "none", "--stop-timeout", "5", "--workdir", "/source", "--mount", "type=bind,src={{sourceRoot}},dst=/source,readonly", "--mount", "type=bind,src={{nodeHome}},dst=/node,readonly", "--mount", "type=bind,src={{directory}}/driver-evidence,dst=/evidence", "--entrypoint", "{{python}}", "{{image}}", "-B", "-c", "import time; time.sleep(960)"},
	"target":             {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/target-tasks", "task", "run", "--plan", "{{directory}}/environment/task.json", "--detach", "--request-id", "{{targetRequestId}}"},
	"ready":              {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "http", "environment", "status", "{{directory}}/environment"},
	"pre":                {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{target}}", "{{python}}", "-B", "/control/hugegraph-mode-probe.py", "--endpoint", "http://127.0.0.1:18080/gremlin", "--jcmd", "{{jcmd}}", "--java-pid", "{{java}}", "--expected-mode", "forward", "--total-timeout-seconds", "45", "--out", "/work/mode-pre"},
	"post":               {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{target}}", "{{python}}", "-B", "/control/hugegraph-mode-probe.py", "--endpoint", "http://127.0.0.1:18080/gremlin", "--jcmd", "{{jcmd}}", "--java-pid", "{{java}}", "--expected-mode", "forward", "--total-timeout-seconds", "45", "--out", "/work/mode-post"},
	"generate":           {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver}}", "/node/bin/node", "/source/dist/cli.js", "http", "generate", "/evidence/suite-settings.json", "--out", "/evidence/profile.json"},
	"plan":               {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver}}", "/node/bin/node", "/source/dist/cli.js", "http", "plan", "/evidence/profile.json", "--out", "/evidence/http-plan"},
	"http":               {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver}}", "/node/bin/node", "/source/dist/cli.js", "--root", "/evidence/tasks", "task", "run", "--plan", "/evidence/http-plan/task.json", "--request-id", "{{httpRequestId}}"},
	"artifacts":          {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver}}", "/node/bin/node", "/source/dist/cli.js", "--root", "/evidence/tasks", "task", "artifacts", "--id", "{{httpTaskId}}"},
	"start":              {"{{dockerExecutable}}", "start", "{{driver}}"},
	"driverStop":         {"{{dockerExecutable}}", "stop", "--time", "5", "{{driver}}"},
	"driverRemove":       {"{{dockerExecutable}}", "rm", "{{driver}}"},
	"targetStop":         {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "http", "environment", "stop", "{{directory}}/environment"},
	"targetStatus":       {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/target-tasks", "task", "status", "--request-id", "{{targetRequestId}}"},
	"targetRemove":       {"{{dockerExecutable}}", "rm", "{{target}}"},
	"rebuild":            {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "http", "report", "{{directory}}/driver-evidence/http-plan/output", "--out", "{{directory}}/rebuilt-http"},
	"inspectTarget":      {"{{dockerExecutable}}", "inspect", "--type", "container", "{{target}}"},
	"inspectDriver":      {"{{dockerExecutable}}", "inspect", "--type", "container", "{{driver}}"},
	"inspectName":        {"{{dockerExecutable}}", "inspect", "--type", "container", "{{runId}}-driver"},
	"collectorPlan":      {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "task", "plan", "{{directory}}/collector-task.source.json", "--out", "{{directory}}/collector-task.json"},
	"collectorStart":     {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/collector-tasks", "task", "run", "--plan", "{{directory}}/collector-task.json", "--detach", "--request-id", "{{collectorRequestId}}"},
	"collectorStatus":    {"{{node}}", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/collector-tasks", "task", "status", "--request-id", "{{collectorRequestId}}"},
	"collectorArtifacts": {"{{nodeHome}}/bin/node", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/collector-tasks", "task", "artifacts", "--id", "{{collectorTaskId}}"},
	"collectorVerify":    {"{{node}}", "--input-type=module", "-e", "import {readFileSync} from \"node:fs\"; import {pathToFileURL} from \"node:url\"; const m=await import(pathToFileURL(process.argv[1])); console.log(JSON.stringify(await m.verifyResourceEvidence(process.argv[2],JSON.parse(readFileSync(process.argv[3],\"utf8\")))));", "{{sourceRoot}}/components/http/resource-evidence.mjs", "{{directory}}/collector", "{{directory}}/collector-verification-context.json"},
	"targetStatusAlt":    {"{{node}}", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/target-tasks", "task", "status", "--request-id", "{{targetRequestId}}"},
	"jvmParse":           {"{{hostPython}}", "-B", "{{directory}}/environment/jvm-observation.py", "--json", "parse", "--plan", "{{directory}}/environment/jvm-observation", "--raw", "{{directory}}/environment/work/server.log", "--launch", "{{directory}}/environment/work/jvm-launch.json", "--capture", "{{directory}}/environment/work/jvm-capture.json", "--out", "{{directory}}/jvm-rebuilt"},
	"jvmVerify":          {"{{node}}", "--input-type=module", "-e", "import {readFileSync} from \"node:fs\"; import {pathToFileURL} from \"node:url\"; const m=await import(pathToFileURL(process.argv[1])); console.log(JSON.stringify(await m.verifyJvmEvidence(process.argv[2],process.argv[3],JSON.parse(readFileSync(process.argv[4],\"utf8\")))));", "{{sourceRoot}}/components/http/jvm-evidence.mjs", "{{directory}}/environment", "{{directory}}/jvm-rebuilt", "{{directory}}/jvm-verification-context.json"},
}

func (p *gatePlan) observerOperations(arm evidenceObject, driver, target string, ready evidenceObject) map[string][]string {
	bindings := []string{"{{driver}}", driver, "{{target}}", target, "{{jcmd}}", asText(ready["jcmdExecutable"]), "{{java}}", evString(evAt(ready, "java.pid")), "{{collectorTaskId}}", gateTaskID(asText(arm["collectorRequestId"])), "{{httpTaskId}}", gateTaskID(asText(arm["httpRequestId"]))}
	for _, row := range []struct {
		o    evidenceObject
		keys string
	}{
		{arm, "collectorRequestId directory httpRequestId runId targetRequestId"}, {p.spec, "owner sourceRoot node"}, {p.runtime, "nodeHome hostPython dockerExecutable"}, {asObject(p.runtime["driver"]), "image memoryBytes pids python tmpfsBytes"},
	} {
		for _, k := range strings.Fields(row.keys) {
			bindings = append(bindings, "{{"+k+"}}", evString(row.o[k]))
		}
	}
	transform := strings.NewReplacer(bindings...)
	ops := map[string][]string{}
	for id, argv := range observerTemplate {
		if strings.HasPrefix(id, "collector") && arm["collector"] != true || strings.HasPrefix(id, "jvm") && arm["jvmObservation"] != true {
			continue
		}
		for _, arg := range argv {
			ops[id] = append(ops[id], transform.Replace(arg))
		}
	}
	return ops
}

var observerUnit = regexp.MustCompile(`^[A-Za-z0-9_.@-]+\.service$`)

func (p *gatePlan) observerUnits(g *gateChecks) []string {
	rows := asList(p.seq["declaredInactiveUnits"])
	g.need(len(rows) <= 256 && p.seq["protectedObservedUnit"] == gateProtectedUnit, "UNIT_SCOPE")
	out := []string{}
	for _, v := range rows {
		g.need(matchesString(observerUnit, v) && v != gateProtectedUnit, "UNIT_SCOPE")
		if !slices.Contains(out, asText(v)) {
			out = append(out, asText(v))
		}
	}
	required := append(slices.Clone(gateHeavyUnits), "hgbench-http-aa-cohort-005.service", "hgbench-http-known-delay-002.service", "hgbench-http-driver-headroom-002.service", "hgbench-http-observer-cost-002.service")
	for _, name := range required {
		g.need(slices.Contains(out, name), "UNIT_SCOPE")
	}
	return append(out, gateProtectedUnit)
}
func (g *gateChecks) observerJob(cmd gateCommand, name string) evidenceObject {
	fields := g.job(cmd, name, gateProtectedUnit)
	g.need(matchesString(nodeDecimal, fields["MainPID"]), "UNIT_IDENTITY")
	inactive := fields["ActiveState"] == "inactive" && fields["SubState"] == "dead" && fields["MainPID"] == "0" && fields["ControlGroup"] == ""
	g.need(fields["LoadState"] != "not-found" || inactive, "UNIT_STATE")
	state := "protected-state-observed"
	if inactive {
		state = "loaded-inactive"
		if fields["LoadState"] == "not-found" {
			state = "unit-absent"
		}
	}
	return evidenceObject{"unit": name, "raw": cmd.stdout, "observed": fields, "protectedObservedOnly": name == gateProtectedUnit, "stateEvidence": state, "priorTaskSuccessProven": false, "wholeHostExclusivityProven": false}
}

func (p *gatePlan) observerJobs(g *gateChecks, arm evidenceObject, l *gateLifecycle) []int {
	units := p.observerUnits(g)
	previous, next := -1, len(p.commands)
	start, finish := l.steps["target"].index, l.steps["rebuild"].index
	for _, v := range p.arms {
		command := p.observerOperations(asObject(v), "", "", nil)["target"]
		if matches := p.commands.find(command); len(matches) > 0 {
			i := matches[0].index
			if i < start {
				previous = max(previous, i)
			} else if i > start {
				next = min(next, i)
			}
		}
	}
	used := []int{}
	for _, phase := range []string{"pre", "post"} {
		data := g.bytes(p.execution, asText(arm["runId"])+"-jobs-"+phase+".json")
		var saved []evidenceObject
		if json.Unmarshal(data, &saved) != nil || len(saved) != len(units) {
			g.need(false, "UNIT_RECEIPTS")
			return nil
		}
		for i, name := range units {
			candidates := p.commands.find(gateUnitCommand(name)).filter(func(c gateCommand) bool {
				if phase == "pre" {
					return c.between(previous, start)
				}
				return c.between(finish, next)
			})
			if len(candidates) == 0 {
				g.need(false, "UNIT_COMMAND_WINDOW")
				return nil
			}
			cmd := candidates[0]
			if phase == "pre" {
				cmd = candidates[len(candidates)-1]
			}
			g.same(saved[i], g.observerJob(cmd, name), "UNIT_RECEIPT")
			used = append(used, cmd.index)
		}
	}
	return used
}

func (p *gatePlan) observerClosure(steps []*gateLifecycle, rows []*graphState) error {
	g := p.checks()
	allowed, ids := map[string]bool{}, map[string]bool{}
	units := p.observerUnits(g)
	for _, l := range steps {
		for _, argv := range l.ops {
			gateAllowed(allowed, argv)
		}
		ids[l.driver], ids[l.target] = true, true
	}
	last := -1
	for _, cmd := range p.commands {
		if allowed[evString(cmd.argv)] {
			last = cmd.index
		}
	}
	for _, group := range observerGroups {
		root := asText(p.dispatch["executionRoot"]) + "/group-" + group
		argv := []string{asText(p.spec["node"]), asText(p.spec["sourceRoot"]) + "/components/paired/analyzer.mjs", "--input", root + "/verified-observations.json", "--output", root + "/paired-analysis"}
		cmd := g.once(p.commands, "group-analysis", argv)
		g.need(cmd.index > last, "GROUP_ANALYSIS_ORDER")
		gateAllowed(allowed, argv)
	}
	for _, unit := range units {
		argv := gateUnitCommand(unit)
		gateAllowed(allowed, argv)
		g.need(len(p.commands.find(argv)) == 32, "UNIT_COMMAND_COUNT")
	}
	g.declared(p.commands, allowed)
	for _, cmd := range p.commands {
		if cmd.ok() {
			continue
		}
		cid := cmd.word(4)
		g.need(ids[cid] && slices.Equal(cmd.argv, p.observerInspect(cid)) && cmd.absent(cid), "COMMAND_FAILURE")
	}
	used := map[int]bool{}
	for _, row := range rows {
		var jobs []int
		g.need(json.Unmarshal(row.get("jobCommandIndices"), &jobs) == nil, "UNIT_RECORD_REUSED")
		for _, job := range jobs {
			g.need(!used[job], "UNIT_RECORD_REUSED")
			used[job] = true
		}
	}
	g.need(len(used) > 0, "UNIT_RECORD_REUSED")
	return g.err
}
func (p *gatePlan) observerInspect(cid string) []string {
	return []string{asText(p.runtime["dockerExecutable"]), "inspect", "--type", "container", cid}
}
