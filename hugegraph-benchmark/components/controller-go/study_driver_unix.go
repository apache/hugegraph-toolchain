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
	"math/big"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"
)

var evControlBytes = regexp.MustCompile(`[\x00-\x1f]`)

func resourcePath(v any) bool {
	s := asText(v)
	return strings.HasPrefix(s, "/") && validPairedText(v, 2048) && !evControlBytes.MatchString(s)
}
func resourceUint(v any) (*big.Int, error) {
	n, err := nodeNanos(v)
	if err != nil {
		return nil, evIssue("RESOURCE_INTEGER_PRECISION")
	}
	return n, nil
}
func resourceCounter(v any) (uint64, error) {
	n, err := resourceUint(v)
	if err != nil {
		return 0, err
	}
	if !n.IsUint64() {
		return 0, evIssue("RESOURCE_COUNTER_RANGE")
	}
	return n.Uint64(), nil
}
func resourceTimes(values ...any) ([]*big.Int, error) {
	ns := make([]*big.Int, len(values))
	for i, v := range values {
		t, err := resourceUint(v)
		if err != nil {
			return nil, err
		}
		ns[i] = t
	}
	return ns, nil
}

type studyDriver struct {
	root, id        string
	roles           map[string]evidenceObject
	workflow, ready evidenceObject
}

func driverProcess(row, owner evidenceObject) (evidenceObject, error) {
	pid, stat := evString(row["hostPid"]), asText(row["statRaw"])
	pos := strings.LastIndexByte(stat, ')')
	if !withinInt(row["hostPid"], 1, 4194304) || !strings.HasPrefix(stat, pid+" (") || pos < 0 {
		return nil, evIssue("DRIVER_PROC_STAT")
	}
	tail := strings.Fields(stat[pos+1:])
	if len(tail) < 20 || tail[0] == "Z" || tail[0] == "X" || tail[0] == "x" {
		return nil, evIssue("DRIVER_PROC_NOT_LIVE")
	}
	ticks := tail[19]
	if _, err := resourceCounter(ticks); err != nil {
		return nil, err
	}
	values := map[string][]string{}
	for _, key := range []string{"NSpid", "Uid", "Gid"} {
		matched := regexp.MustCompile(`(?m)^`+key+`:\s+(.+)$`).FindAllStringSubmatch(asText(row["statusRaw"]), 2)
		if len(matched) != 1 {
			return nil, evIssue("DRIVER_PROC_STATUS")
		}
		values[key] = strings.Fields(matched[0][1])
	}
	var containerPid float64
	for _, v := range values["NSpid"] {
		n, err := resourceUint(v)
		if err != nil {
			return nil, err
		}
		if !n.IsInt64() || n.Int64() < 1 || n.Int64() > 4194304 {
			return nil, evIssue("DRIVER_NAMESPACE_PID_RANGE")
		}
		containerPid = float64(n.Int64())
	}
	if len(values["NSpid"]) == 0 || values["NSpid"][0] != pid || len(values["Uid"]) < 2 || len(values["Gid"]) < 2 ||
		values["Uid"][1] != evString(owner["uid"]) || values["Gid"][1] != evString(owner["gid"]) {
		return nil, evIssue("DRIVER_PROC_OWNER")
	}
	members := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(asText(row["cgroupRaw"]), "\r\n", "\n"), "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			members = append(members, path)
		}
	}
	if len(members) != 1 || !resourcePath(members[0]) {
		return nil, evIssue("DRIVER_PROC_CGROUP")
	}
	ns := asObject(row["namespaces"])
	if !evOnly(ns, "pid net mnt user") {
		return nil, evIssue("DRIVER_PROC_NAMESPACES")
	}
	for name, v := range ns {
		if !matchesString(regexp.MustCompile("^"+name+`:\[[0-9]+\]$`), v) {
			return nil, evIssue("DRIVER_PROC_NAMESPACES")
		}
	}
	return evidenceObject{"hostPid": row["hostPid"], "containerPid": containerPid, "startTimeTicks": ticks, "cgroupMember": members[0], "namespaces": ns}, nil
}

func (d *studyDriver) container(info, settings, arm, ex evidenceObject, env *environmentStudy) error {
	h, c := asObject(info["HostConfig"]), asObject(info["Config"])
	b, owner := asObject(settings["driver"]), asObject(env.plan["owner"])
	run, id := asText(arm["runId"]), asText(ex["executionId"])
	name := "/hgbench-pair-" + id[:min(12, len(id))] + "-" + run[max(0, len(run)-24):]
	const label = "org.apache.hugegraph.hgbench.comparison"
	if !evSHA(info["Id"]) || !evidenceFields(info, evidenceObject{"Id": d.id, "Name": name, "Image": b["image"]}) || d.id == env.container ||
		!evidenceFields(asObject(c["Labels"]), evidenceObject{label + ".execution": id, label + ".run": run, label + ".runtime": ex["runtimeDigest"]}) {
		return evIssue("DRIVER_CONTAINER_IDENTITY")
	}
	if c["User"] != evString(owner["uid"])+":"+evString(owner["gid"]) || h["NetworkMode"] != "container:"+env.container || h["Init"] != true || !dockerIsolation(info, b) {
		return evIssue("DRIVER_ISOLATION")
	}
	if !evSame(h["Tmpfs"], evidenceObject{"/tmp": "rw,nosuid,nodev,noexec,size=" + evString(b["tmpfsBytes"])}) {
		return evIssue("DRIVER_TMPFS")
	}
	if !evSame(c["Entrypoint"], []any{b["python"]}) || !evSame(c["Cmd"], []any{"-B", "/control/comparison-workflow.py", "_driver", "--arm", arm["arm"], "--run-id", run}) || c["WorkingDir"] != "/source" {
		return evIssue("DRIVER_COMMAND")
	}
	expect := evidenceObject{"/source": []any{settings["sourceRoot"], false}, "/node": []any{settings["nodeHome"], false}, "/comparison": []any{d.root + "/comparison", false}, "/control": []any{d.root, false}, "/evidence": []any{d.root + "/work/" + run + "/driver", true}}
	if settings["schemaVersion"] == 2.0 {
		path := evText(settings, "executor.binary.path")
		expect[path] = []any{path, false}
	}
	if len(asList(info["Mounts"])) != len(expect) || !dockerBinds(info, expect) {
		return evIssue("DRIVER_MOUNTS")
	}
	return nil
}

func (d *studyDriver) processes(proof, ex, running, driver evidenceObject, env *environmentStudy, ready, dispatch *big.Int) error {
	when, err := resourceUint(proof["recordedMonotonicNs"])
	if err != nil {
		return err
	}
	if !evidenceFields(proof, evidenceObject{"schemaVersion": 1.0, "kind": "http-comparison-process-identities", "hostBootId": ex["hostBootId"]}) || when.Cmp(ready) < 0 || when.Cmp(dispatch) > 0 {
		return evIssue("DRIVER_PROC_SNAPSHOT")
	}
	list := asList(proof["roles"])
	if len(list) != 3 {
		return evIssue("DRIVER_PROC_ROLES")
	}
	d.roles = map[string]evidenceObject{}
	for _, name := range []string{"target", "driver", "driver-supervisor"} {
		row := evFind(list, "role", name)
		if row == nil {
			return evIssue("DRIVER_PROC_ROLES")
		}
		d.roles[name], err = driverProcess(row, asObject(env.plan["owner"]))
		if err != nil {
			return err
		}
	}
	t, c, s := d.roles["target"], d.roles["driver"], d.roles["driver-supervisor"]
	if c["hostPid"] != evAt(running, "State.Pid") || c["containerPid"] != 1.0 || !withinInt(d.ready["pid"], 1, 4194304) || s["containerPid"] != d.ready["pid"] ||
		s["startTimeTicks"] != evString(d.ready["startTimeTicks"]) || t["containerPid"] != env.pre.identity["pid"] || t["startTimeTicks"] != evString(env.pre.identity["startTimeTicks"]) {
		return evIssue("DRIVER_PROC_MAPPING")
	}
	if !reflect.DeepEqual(t["namespaces"], env.pre.identity["namespaces"]) {
		return evIssue("DRIVER_TARGET_NAMESPACES")
	}
	if !reflect.DeepEqual(c["namespaces"], s["namespaces"]) {
		return evIssue("DRIVER_SUPERVISOR_NAMESPACES")
	}
	if evAt(c, "namespaces.net") != evAt(t, "namespaces.net") || c["cgroupMember"] != s["cgroupMember"] || !strings.Contains(asText(c["cgroupMember"]), d.id) || !strings.Contains(asText(t["cgroupMember"]), env.container) {
		return evIssue("DRIVER_CGROUP_BINDING")
	}
	t["limits"], c["limits"] = evAt(env.plan, "settings.budget"), driver
	delete(d.roles, "driver-supervisor")
	return nil
}

func (dir evidenceRoot) driver(arm, receipt, ex, rt evidenceObject, env *environmentStudy) (*studyDriver, error) {
	root := asText(env.plan["root"])
	d := &studyDriver{root: filepath.Dir(filepath.Dir(filepath.Dir(root)))}
	settings := asObject(rt["settings"])
	limits := asObject(settings["driver"])
	var rec [3]evidenceObject
	for i, name := range []string{"driver-before-start.json", "driver-started.json", "driver-final.json"} {
		info, err := dir.object(name)
		if err != nil {
			return nil, err
		}
		rec[i] = info
		if i == 0 {
			d.id = asText(info["Id"])
		}
		if err = d.container(info, settings, arm, ex, env); err != nil {
			return nil, err
		}
	}
	before, live, final := rec[0], rec[1], rec[2]
	if evAt(before, "State.Status") != "created" || evAt(live, "State.Running") != true || !withinInt(evAt(live, "State.Pid"), 1, 4194304) ||
		!evidenceFields(asObject(final["State"]), evidenceObject{"Status": "exited", "Running": false, "OOMKilled": false, "ExitCode": 0.0}) || jsTruthy(evAt(final, "State.Error")) {
		return nil, evIssue("DRIVER_TERMINAL")
	}
	var err error
	var dispatch, release evidenceObject
	for _, dest := range []struct {
		name  string
		value *evidenceObject
	}{{"driver-ready", &d.ready}, {"go", &dispatch}, {"release", &release}, {"workflow-result", &d.workflow}} {
		*dest.value, err = dir.object(dest.name + ".json")
		if err != nil {
			return nil, err
		}
		if (*dest.value)["runId"] != arm["runId"] {
			return nil, evIssue("DRIVER_WORKFLOW_IDENTITY")
		}
	}
	if d.ready["bootId"] != ex["hostBootId"] || dispatch["runtimeDigest"] != ex["runtimeDigest"] || d.workflow["ok"] != true || !evStrings(d.workflow, "taskId") {
		return nil, evIssue("DRIVER_WORKFLOW_IDENTITY")
	}
	if !evidenceFields(d.workflow, evidenceObject{"startedMonotonicNs": receipt["workflowStartedMonotonicNs"], "finishedMonotonicNs": receipt["workflowFinishedMonotonicNs"]}) {
		return nil, evIssue("DRIVER_WORKFLOW_WINDOW")
	}
	times, err := resourceTimes(receipt["armStartedMonotonicNs"], d.ready["atMonotonicNs"], dispatch["atMonotonicNs"], d.workflow["startedMonotonicNs"], d.workflow["finishedMonotonicNs"], release["atMonotonicNs"], receipt["armFinishedMonotonicNs"])
	if err != nil {
		return nil, err
	}
	for i, v := range times {
		if i > 0 && v.Cmp(times[i-1]) < 0 {
			return nil, evIssue("DRIVER_WORKFLOW_ORDER")
		}
	}
	if env.post.window.end.Cmp(times[5]) > 0 {
		return nil, evIssue("DRIVER_WORKFLOW_ORDER")
	}
	started, e := time.Parse(time.RFC3339Nano, evText(live, "State.StartedAt"))
	ended, err := time.Parse(time.RFC3339Nano, evText(final, "State.FinishedAt"))
	if e != nil || err != nil || ended.UnixMilli() < started.UnixMilli() || !(float64(ended.UnixMilli()-started.UnixMilli()) <= (evidenceNumber(limits, "wallSeconds")+evidenceNumber(limits, "shutdownSeconds"))*1000) {
		return nil, evIssue("DRIVER_WALL_BUDGET")
	}
	proof, err := dir.object("process-identities.json")
	if err != nil {
		return nil, err
	}
	if err = d.processes(proof, ex, live, limits, env, times[1], times[2]); err != nil {
		return nil, err
	}
	return d, nil
}
