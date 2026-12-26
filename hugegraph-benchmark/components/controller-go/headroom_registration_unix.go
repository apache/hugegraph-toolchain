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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var gateDecimal = regexp.MustCompile(`^[0-9]+$`)
var gatePositive = regexp.MustCompile(`^[1-9][0-9]*$`)
var gateLaunchPath = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,240}$`)

func (g *gateChecks) procStart(stat any, pid any) string {
	text := asText(stat)
	n := strings.LastIndexByte(text, ')')
	g.need(n >= 0 && strings.HasPrefix(text, evString(pid)+" ("), "PROC_STAT")
	fields := strings.Fields(text[n+1:])
	if len(fields) < 20 || slices.Contains([]string{"Z", "X", "x"}, fields[0]) || !gateDecimal.MatchString(fields[19]) {
		g.need(false, "PROC_IDENTITY")
		return ""
	}
	return fields[19]
}
func (g *gateChecks) headroomRegistration(binding, launch, controller, dispatch, plan, runtime evidenceObject, bindingSHA string) json.RawMessage {
	ref := asObject(binding["preDispatchLaunchRecordReference"])
	g.need(evOnly(binding, "schemaVersion kind criteriaSha256 planLockSha256 executionSpecSha256 sourceSelectionSha256 preparedPlanDirectory executionDirectory preDispatchLaunchRecordReference") && evOnly(ref, "path"), "FIELDS")
	g.need(evidenceFields(binding, evidenceObject{"schemaVersion": 1., "kind": "http-headroom-engineering-assessment-binding", "criteriaSha256": headroomCriteria, "planLockSha256": plan["planLockSha256"], "executionSpecSha256": dispatch["executionSpecSha256"], "sourceSelectionSha256": calibrationSourceSelection, "preparedPlanDirectory": plan["planRoot"], "executionDirectory": dispatch["executionRoot"]}), "BINDING")
	g.need(matchesString(gateLaunchPath, ref["path"]) && ref["path"] != "." && ref["path"] != "..", "BINDING_LAUNCH_PATH")
	g.need(evOnly(launch, "schemaVersion kind operationVersion bindingSha256 planLockSha256 executionSpecSha256 sourceSelectionSha256 hostBootId startedMonotonicNs finishedMonotonicNs argv"), "FIELDS")
	g.need(evidenceFields(launch, evidenceObject{"schemaVersion": 1., "kind": "http-headroom-engineering-launch", "operationVersion": "http-driver-headroom-002", "bindingSha256": bindingSHA, "planLockSha256": binding["planLockSha256"], "executionSpecSha256": binding["executionSpecSha256"], "sourceSelectionSha256": calibrationSourceSelection, "hostBootId": dispatch["hostBootId"]}), "LAUNCH_BINDING")
	args := asList(launch["argv"])
	g.need(len(args) == 6 && evSame(args[0], runtime["hostPython"]) && args[1] == "-B" && gateAbsolute(args[2]) && strings.HasSuffix(asText(args[2]), "/http-driver-headroom-002-execute.py") && args[3] == "run" && args[4] == "--execution" && evSame(args[5], dispatch["executionRoot"]), "LAUNCH_COMMAND")
	unit := asObject(controller["systemd"])
	g.need(evOnly(controller, "schemaVersion kind hostBootId observedMonotonicNs systemd procStatRaw") && evOnly(unit, "argv stdout exitCode"), "FIELDS")
	g.need(evidenceFields(controller, evidenceObject{"schemaVersion": 1., "kind": "http-headroom-controller-start-evidence", "hostBootId": dispatch["hostBootId"]}) && unit["exitCode"] == 0., "CONTROLLER_START")
	args = asList(unit["argv"])
	keys := strings.Fields("MainPID ExecMainPID ExecMainStartTimestampMonotonic ControlGroup ActiveState")
	g.need(len(args) == 14 && evSame(args[:4], []string{"/usr/bin/systemctl", "--user", "show", "hgbench-http-driver-headroom-002.service"}), "SYSTEMD_COMMAND")
	if g.err != nil {
		return nil
	}
	properties := map[string]bool{}
	for i := 4; i < len(args); i += 2 {
		name := asText(args[i+1])
		g.need(args[i] == "-p", "SYSTEMD_COMMAND")
		g.need(slices.Contains(keys, name) && !properties[name], "SYSTEMD_PROPERTIES")
		properties[name] = true
	}
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimRight(asText(unit["stdout"]), "\r\n\t "), "\n") {
		k, v, ok := strings.Cut(line, "=")
		_, seen := fields[k]
		g.need(ok && !seen && properties[k], "SYSTEMD_FIELDS")
		fields[k] = v
	}
	g.need(len(fields) == len(keys), "FIELDS")
	pid := evString(dispatch["pid"])
	timestamp := fields["ExecMainStartTimestampMonotonic"]
	g.need(fields["MainPID"] == pid && fields["ExecMainPID"] == pid && evInt(dispatch["pid"], 1) && len(fields["ControlGroup"]) > 1 && strings.HasPrefix(fields["ControlGroup"], "/") && (fields["ActiveState"] == "active" || fields["ActiveState"] == "activating") && gatePositive.MatchString(timestamp), "SYSTEMD_IDENTITY")
	g.need(g.procStart(controller["procStatRaw"], dispatch["pid"]) == dispatch["startTicks"], "CONTROLLER_PROC")
	if g.err != nil {
		return nil
	}
	started := g.ns(timestamp)
	started.Mul(started, big.NewInt(1000))
	a, b, c := g.ns(launch["startedMonotonicNs"]), g.ns(launch["finishedMonotonicNs"]), g.ns(controller["observedMonotonicNs"])
	g.need(a.Cmp(b) <= 0 && b.Cmp(started) < 0 && c.Cmp(started) >= 0, "REGISTRATION_TOO_LATE")
	if g.err != nil {
		return nil
	}
	return evRecord("verified controllerPid controllerStartMonotonicNs hostBootId source externalAttestation", true, dispatch["pid"], started.String(), dispatch["hostBootId"], "recorded-systemd-and-procfs-producer-evidence", false)
}

func (p *gatePlan) registration(g *gateChecks) (json.RawMessage, []presetFile) {
	g.need(p.spec["runnable"] == true && p.seq["mode"] == "prepare", "NOT_EXECUTED")
	d := g.read(p.execution, "dispatch.json")
	g.need(d["executed"] == true && evSame(d["executionSpecSha256"], p.ref["executionSpecSha256"]) && matchesString(gateBootID, d["hostBootId"]) && evInt(d["pid"], 1) && matchesString(gateDecimal, d["startTicks"]), "DISPATCH_IDENTITY")
	g.same(g.read(p.plan, "headroom-dispatch.json"), d, "PLAN_DISPATCH")
	p.dispatch = d
	files := []presetFile{}
	data := []evidenceObject{}
	n := p.beforePlan.bytes + p.beforeExecution.bytes
	for _, key := range headroomAssets {
		if g.err != nil {
			return nil, files
		}
		path := p.assets[key]
		raw, err := calibrationRead(p.ctx, path, 1<<20)
		g.check(err)
		hash := evidenceSHA(raw)
		g.need(hash == p.ref[strings.TrimSuffix(key, "File")+"Sha256"], "ASSESSMENT_REFERENCE")
		n += int64(len(raw))
		files = append(files, lockedFile(path, raw))
		data = append(data, evDecode(raw))
	}
	g.need(n <= p.budget, "INPUT_BYTE_LIMIT")
	name := evText(data[0], "preDispatchLaunchRecordReference.path")
	path, err := confirmationCanonical(resolveStudyFile(filepath.Dir(files[0].Path), name))
	g.check(err)
	g.need(path == files[1].Path, "BINDING_LAUNCH_REFERENCE")
	registration := g.headroomRegistration(data[0], data[1], data[2], d, p.spec, p.runtime, files[0].SHA256)
	if g.err == nil {
		p.commands, err = p.readCommands()
		g.check(err)
		g.need(len(p.commands) > 0 && p.commands[0].start.Cmp(g.ns(evDecode(registration)["controllerStartMonotonicNs"])) >= 0, "CONTROLLER_COMMAND_WINDOW")
	}
	return registration, files
}
