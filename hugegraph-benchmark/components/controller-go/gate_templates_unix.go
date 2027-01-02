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

import "strings"

// These are data for matching historical command receipts only. Verification
// never executes these arguments, including the embedded legacy JS snippets.
var gateTemplate = map[string][]string{
	"start-fresh-target":            {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/target-tasks", "task", "run", "--plan", "{{directory}}/environment/task.json", "--detach", "--request-id", "{{runId}}-target"},
	"ready":                         {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "http", "environment", "status", "{{directory}}/environment"},
	"mode-pre":                      {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{target.container.id}}", "{{python}}", "-B", "/control/hugegraph-mode-probe.py", "--endpoint", "http://127.0.0.1:18080/gremlin", "--jcmd", "{{target.ready.jcmdExecutable}}", "--java-pid", "{{target.ready.java.pid}}", "--expected-mode", "forward", "--total-timeout-seconds", "45", "--out", "/work/mode-pre"},
	"create-driver":                 {"{{dockerExecutable}}", "create", "--name", "{{runId}}-driver", "--cidfile", "{{directory}}/driver.id", "--pull=never", "--restart", "no", "--init", "--label", "org.apache.hugegraph.hgbench.known-delay.request={{runId}}", "--network", "container:{{target.container.id}}", "--user", "{{owner}}", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--cpus", "1", "--memory", "805306368", "--memory-swap", "805306368", "--pids-limit", "128", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=67108864", "--log-driver", "none", "--stop-timeout", "5", "--workdir", "/source", "--mount", "type=bind,src={{sourceRoot}},dst=/source,readonly", "--mount", "type=bind,src={{nodeHome}},dst=/node,readonly", "--mount", "type=bind,src={{directory}}/driver-evidence,dst=/evidence", "--entrypoint", "{{python}}", "{{image}}", "-B", "-c", "import time; time.sleep(180)"},
	"start-driver":                  {"{{dockerExecutable}}", "start", "{{driver.container.id}}"},
	"plan-http-inside-driver":       {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver.container.id}}", "/node/bin/node", "/source/dist/cli.js", "http", "plan", "/evidence/profile.json", "--out", "/evidence/http-plan"},
	"run-http":                      {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver.container.id}}", "/node/bin/node", "/source/dist/cli.js", "--root", "/evidence/tasks", "task", "run", "--plan", "/evidence/http-plan/task.json", "--request-id", "{{requestId}}"},
	"wait-original-http":            {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver.container.id}}", "/node/bin/node", "/source/dist/cli.js", "--root", "/evidence/tasks", "task", "status", "--request-id", "{{requestId}}"},
	"http-artifacts":                {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{driver.container.id}}", "/node/bin/node", "/source/dist/cli.js", "--root", "/evidence/tasks", "task", "artifacts", "--id", "{{http.task.id}}"},
	"mode-post":                     {"{{dockerExecutable}}", "exec", "--user", "{{owner}}", "{{target.container.id}}", "{{python}}", "-B", "/control/hugegraph-mode-probe.py", "--endpoint", "http://127.0.0.1:18080/gremlin", "--jcmd", "{{target.ready.jcmdExecutable}}", "--java-pid", "{{target.ready.java.pid}}", "--expected-mode", "forward", "--total-timeout-seconds", "45", "--out", "/work/mode-post"},
	"stop-target":                   {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "http", "environment", "stop", "{{directory}}/environment"},
	"target-terminal":               {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/target-tasks", "task", "status", "--request-id", "{{runId}}-target"},
	"driver-inspect-before-cleanup": {"{{dockerExecutable}}", "inspect", "{{driver.container.id}}"},
	"stop-driver":                   {"{{dockerExecutable}}", "stop", "--time", "5", "{{driver.container.id}}"},
	"remove-owned-driver":           {"{{dockerExecutable}}", "rm", "{{driver.container.id}}"},
	"remove-owned-target":           {"{{dockerExecutable}}", "rm", "{{target.container.id}}"},
	"independent-http-rebuild":      {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "http", "report", "{{directory}}/driver-evidence/http-plan/output", "--out", "{{directory}}/rebuilt-http"},
}

var headroomTemplate = map[string][]string{
	"create-driver":       {"{{dockerExecutable}}", "create", "--name", "{{runId}}-driver", "--cidfile", "{{directory}}/driver.id", "--pull=never", "--restart", "no", "--init", "--label", "org.apache.hugegraph.hgbench.driver-headroom.request={{runId}}", "--network", "container:{{target.container.id}}", "--user", "{{owner}}", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--cpus", "{{driverCpus}}", "--memory", "805306368", "--memory-swap", "805306368", "--pids-limit", "128", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=67108864", "--log-driver", "none", "--stop-timeout", "5", "--workdir", "/source", "--mount", "type=bind,src={{sourceRoot}},dst=/source,readonly", "--mount", "type=bind,src={{nodeHome}},dst=/node,readonly", "--mount", "type=bind,src={{directory}}/driver-evidence,dst=/evidence", "--entrypoint", "{{python}}", "{{image}}", "-B", "-c", "import time; time.sleep(900)"},
	"collector-plan":      {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "task", "plan", "{{directory}}/collector-task.source.json", "--out", "{{directory}}/collector-task.json"},
	"collector-start":     {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/collector-tasks", "task", "run", "--plan", "{{directory}}/collector-task.json", "--detach", "--request-id", "{{collectorRequestId}}"},
	"collector-status":    {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/collector-tasks", "task", "status", "--request-id", "{{collectorRequestId}}"},
	"collector-artifacts": {"{{runtimeNode}}", "{{sourceRoot}}/dist/cli.js", "--root", "{{directory}}/collector-tasks", "task", "artifacts", "--id", "{{collector.task.id}}"},
	"resource-verify":     {"{{runtimeNode}}", "--input-type=module", "-e", "import {readFileSync} from \"node:fs\"; import {pathToFileURL} from \"node:url\"; const m=await import(pathToFileURL(process.argv[1])); console.log(JSON.stringify(await m.verifyResourceEvidence(process.argv[2],JSON.parse(readFileSync(process.argv[3],\"utf8\")))));", "{{sourceRoot}}/components/http/resource-evidence.mjs", "{{directory}}/collector", "{{directory}}/collector-verification-context.json"},
	"jvm-original":        {"{{hostPython}}", "-B", "{{directory}}/environment/jvm-observation.py", "--json", "parse", "--plan", "{{directory}}/environment/jvm-observation", "--raw", "{{directory}}/environment/work/server.log", "--launch", "{{directory}}/environment/work/jvm-launch.json", "--capture", "{{directory}}/environment/work/jvm-capture.json", "--out", "{{directory}}/jvm-original"},
	"jvm-verify":          {"{{runtimeNode}}", "--input-type=module", "-e", "import {readFileSync} from \"node:fs\"; import {pathToFileURL} from \"node:url\"; const m=await import(pathToFileURL(process.argv[1])); console.log(JSON.stringify(await m.verifyJvmEvidence(process.argv[2],process.argv[3],JSON.parse(readFileSync(process.argv[4],\"utf8\")))));", "{{sourceRoot}}/components/http/jvm-evidence.mjs", "{{directory}}/environment", "{{directory}}/jvm-original", "{{directory}}/jvm-verification-context.json"},
	"phase-windows":       {"{{runtimeNode}}", "{{planRoot}}/analysis/phase-windows.mjs", "report", "--input", "{{directory}}/driver-evidence/http-plan/output", "--output", "{{directory}}/phase-windows", "--window-ms", "10000", "--minimum-requests-per-window", "50", "--minimum-p99-requests", "1000"},
}

func gateOperations(seq, spec, arm evidenceObject, headroom bool) map[string][]string {
	replacements := []string{}
	for _, pair := range []struct {
		obj  evidenceObject
		keys string
	}{
		{seq, "runtimeNode nodeHome sourceRoot hostPython"}, {spec, "dockerExecutable owner planRoot"}, {asObject(spec["driver"]), "python image"}, {arm, "directory runId requestId driverCpus collectorRequestId"},
	} {
		for _, key := range strings.Fields(pair.keys) {
			replacements = append(replacements, "{{"+key+"}}", evString(pair.obj[key]))
		}
	}
	ops := map[string][]string{}
	add := func(table map[string][]string) {
		replace := strings.NewReplacer(replacements...)
		for id, argv := range table {
			out := make([]string, len(argv))
			for i, v := range argv {
				out[i] = replace.Replace(v)
			}
			ops[id] = out
		}
	}
	add(gateTemplate)
	if headroom {
		add(headroomTemplate)
	}
	return ops
}
func resolveGateOperations(ops map[string][]string, target, driver, jcmd, java, task, collector string) {
	_, headroom := ops["collector-plan"]
	replace := strings.NewReplacer("{{collector.task.id}}", collector, "{{target.container.id}}", target, "{{driver.container.id}}", driver, "{{target.ready.jcmdExecutable}}", jcmd, "{{target.ready.java.pid}}", java, "{{http.task.id}}", task)
	for id, argv := range ops {
		for i := range argv {
			argv[i] = replace.Replace(argv[i])
			if !headroom && id == "mode-post" && i > 0 && argv[i-1] == "--total-timeout-seconds" {
				argv[i] = "30"
			}
		}
	}
}
