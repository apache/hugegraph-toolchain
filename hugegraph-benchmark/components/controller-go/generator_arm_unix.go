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
	"math"
	"strconv"
	"strings"
)

type generatorArmEvidence struct {
	provider               evidenceObject
	providerRaw, collector json.RawMessage
	quality                []string
	intervals              []generatorInterval
}

type generatorInterval struct {
	start, end                     uint64
	available, hasCPU, hasThrottle bool
	cpu, throttle                  float64
}

// Keep only the two metrics used for conservative overlapping-window checks.
// Other counters and every input digest are still checked by resourceReplay.
func (a *generatorArmEvidence) sample(previous, current evidenceObject) {
	start, _ := calibrationTime(previous["startedMonotonicNs"])
	end, _ := calibrationTime(current["finishedMonotonicNs"])
	item := generatorInterval{start: start, end: end}
	role := evFind(current["roles"], "role", "provider")
	delta := asObject(role["interval"])
	item.available = delta != nil
	item.cpu, item.hasCPU = delta["averageCpuCores"].(float64)
	throttle := asObject(asObject(delta["counters"])["cpu.stat"])["throttled_usec"]
	if throttle != nil {
		var err error
		item.throttle, err = strconv.ParseFloat(evString(throttle), 64)
		item.hasThrottle = err == nil
	}
	a.intervals = append(a.intervals, item)
}

func (a *generatorArmEvidence) pressure(window evidenceObject) (json.RawMessage, []string, error) {
	start, e1 := calibrationTime(window["startedMonotonicNs"])
	end, e2 := calibrationTime(window["finishedMonotonicNs"])
	if e1 != nil || e2 != nil || end < start {
		return nil, nil, generatorFailure("workflow window")
	}
	count, peak, throttle := 0, 0., 0.
	issues := []string{}
	for _, item := range a.intervals {
		if item.end < start || item.start > end {
			continue
		}
		count++
		if !item.available {
			issues = append(issues, "provider-resource-unavailable")
			continue
		}
		if !item.hasCPU {
			issues = append(issues, "provider-cpu-unavailable")
		} else {
			peak = math.Max(peak, item.cpu)
		}
		if !item.hasThrottle {
			issues = append(issues, "provider-throttle-unavailable")
		} else {
			throttle += item.throttle
		}
	}
	if count == 0 {
		issues = append(issues, "provider-resource-unavailable")
	}
	if peak > 0.8 || throttle > 0 {
		issues = append(issues, "provider-pressure-observed")
	}
	issues = uniqueStudyIssues(issues)
	return evRecord("samples maxCpuCores throttledUsec issues scope", count, peak, throttle, issues, "Conservative whole-workflow overlapping collector intervals, including boundary intervals; no request-level attribution"), issues, nil
}

func (r *generatorReview) checkContainers(info evidenceObject, arm generatorArm, owner any) error {
	for _, role := range []string{"provider", "driver"} {
		cpu, memory := arm.CPUs, arm.Memory
		if role == "provider" {
			cpu, memory = 1, 512<<20
		}
		c := asObject(info[role])
		h := asObject(c["HostConfig"])
		config := asObject(c["Config"])
		if c["Image"] != evAt(r.plan, "request.runtime.image") || !evSHA(c["Id"]) || evAt(c, "State.Running") != true || !evidenceFields(h, evidenceObject{"NanoCpus": float64(cpu) * 1e9, "Memory": float64(memory), "MemorySwap": float64(memory), "PidsLimit": 128.0, "ReadonlyRootfs": true}) || evAt(h, "RestartPolicy.Name") != "no" || config["User"] != evString(evAt(r.plan, "user.uid"))+":"+evString(evAt(r.plan, "user.gid")) || asObject(config["Labels"])["hgbench.generator.owner"] != owner {
			return generatorFailure("actual Docker limits/ownership")
		}
	}
	if evAt(info, "provider.Id") == evAt(info, "driver.Id") || evText(info, "driver.HostConfig.NetworkMode") != "container:"+evText(info, "provider.Id") {
		return generatorFailure("separate cgroups with exact provider network")
	}
	return nil
}

func (r *generatorReview) arm(folder evidenceRoot, arm generatorArm, execution evidenceObject) (*generatorArmEvidence, error) {
	before, err := folder.object("containers-before.json")
	if err != nil {
		return nil, err
	}
	after, err := folder.object("containers-after.json")
	if err != nil {
		return nil, err
	}
	for _, info := range []evidenceObject{before, after} {
		if err = r.checkContainers(info, arm, execution["owner"]); err != nil {
			return nil, err
		}
	}
	for _, role := range []string{"provider", "driver"} {
		if evAt(before, role+".Id") != evAt(after, role+".Id") {
			return nil, generatorFailure(role + " identity continuous")
		}
	}
	window, err := folder.object("window.json")
	if err != nil {
		return nil, err
	}
	dir := folder.child("collector")
	s, entry, err := resourceDocuments(dir)
	if err != nil {
		return nil, err
	}
	identities := asList(s.summary["identities"])
	if len(identities) != 2 {
		return nil, evIssue("RESOURCE_IDENTITIES")
	}
	a := &generatorArmEvidence{quality: []string{}}
	s.expected = map[string]evidenceObject{}
	for i, role := range []string{"provider", "driver"} {
		cpu, memory := arm.CPUs, arm.Memory
		if i == 0 {
			cpu, memory = 1, 512<<20
		}
		if evAt(identities[i], "role") != role {
			return nil, evIssue("RESOURCE_ROLE_ORDER")
		}
		s.expected[role] = evidenceObject{"hostPid": evAt(before, role+".State.Pid"), "startTimeTicks": evAt(identities[i], "startTimeTicks"), "cgroupMember": evText(before, role+".Id") + ".scope", "limits": evidenceObject{"cpus": float64(cpu), "memoryBytes": float64(memory), "pids": 128.0}}
	}
	boot, component := asText(execution["hostBootId"]), r.sourceSHA("resource-collector.py")
	if err = s.init(boot, component, nil); err != nil {
		return nil, err
	}
	s.onInterval = a.sample
	if err = s.stream(dir, entry); err != nil {
		return nil, err
	}
	if _, err = s.controlledStop(folder, evidenceObject{"workflowStartedMonotonicNs": window["startedMonotonicNs"], "workflowFinishedMonotonicNs": window["finishedMonotonicNs"]}, boot); err != nil {
		return nil, err
	}
	s.clock, err = replayCollectorClock(s.summary, s.summaryWire, boot, component, "", false)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"provider", "driver"} {
		for _, key := range []string{"oomKillsWithinObservedIntervals", "pidFailuresWithinObservedIntervals"} {
			if v := asObject(s.observed[name])[key]; v != nil && v != "0" {
				a.quality = append(a.quality, name+":"+key)
			}
		}
	}
	a.collector = s.verifiedSummary(a.quality)
	a.provider, a.providerRaw, err = folder.document("provider/summary.json", 8<<20)
	if err != nil {
		return nil, err
	}
	ready, data, err := folder.document("provider/ready.json", 8<<20)
	if err != nil {
		return nil, err
	}
	p := a.provider
	invalid := generatorFailure("provider identity/errors/terminal")
	if p["status"] != "completed" || p["reason"] != "SIGTERM" || jsTruthy(p["failure"]) || asObject(p["errors"]) == nil || ready["environmentKind"] != generatorKind || ready["assetsManifestSha256"] != r.assets.manifestSHA || ready["sourceSha256"] != r.sourceSHA("generator-provider.mjs") {
		return nil, invalid
	}
	for _, n := range asObject(p["errors"]) {
		if n != 0.0 {
			return nil, invalid
		}
	}
	host, err := folder.object("provider-host-process.json")
	if err != nil {
		return nil, err
	}
	if host["hostPid"] != evAt(before, "provider.State.Pid") || host["executableSha256"] != ready["executableSha256"] || host["readySha256"] != evidenceSHA(data) || !strings.HasPrefix(asText(ready["node"]), "v22.") || !r.legacyDevelopment() && ready["executableSha256"] != r.runtimeSHA("node") {
		return nil, generatorFailure("provider host PID/executable binding")
	}
	stat := asText(host["statRaw"])
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	if len(fields) < 20 || fields[19] != evAt(identities[0], "startTimeTicks") {
		return nil, generatorFailure("provider host start binding")
	}
	return a, nil
}
