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
	"strings"
)

func (g *gateChecks) anchor(record, identity evidenceObject, cid, owner string) string {
	g.need(evSame(record["hostPid"], identity["pid"]) && g.procStart(record["statRaw"], record["hostPid"]) == identity["startTimeTicks"], "ANCHOR_STAT")
	group := g.cgroup(record["cgroupRaw"], cid, "ANCHOR_CGROUP")
	user, team, _ := strings.Cut(owner, ":")
	for key, want := range map[string]string{"Uid:": user, "Gid:": team} {
		count := 0
		for _, line := range strings.Split(asText(record["statusRaw"]), "\n") {
			if strings.HasPrefix(line, key) {
				fields := strings.Fields(line[len(key):])
				g.need(len(fields) >= 2 && fields[1] == want, "ANCHOR_OWNER")
				count++
			}
		}
		g.need(count == 1, "ANCHOR_OWNER")
	}
	return group
}
func (g *gateChecks) cgroup(raw any, cid, code string) string {
	rows := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(asText(raw), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "0::") {
			rows = append(rows, line[3:])
		}
	}
	if len(rows) != 1 || !strings.Contains(rows[0], cid) {
		g.need(false, code)
		return ""
	}
	return rows[0]
}

type cpuEndpoint struct {
	start, end, usage *big.Int
	group             string
}

func (g *gateChecks) cpuEndpoint(doc evidenceObject, label, cid, boot string, cpus int) cpuEndpoint {
	id := asObject(doc["identity"])
	g.need(evidenceFields(doc, evidenceObject{"kind": "http-driver-workflow-cpu-endpoint", "label": label, "containerId": cid}) && id["bootId"] == boot, "CPU_ENDPOINT_IDENTITY")
	c := cpuEndpoint{start: g.ns(doc["beforeMonotonicNs"]), end: g.ns(doc["afterMonotonicNs"])}
	g.need(c.start.Cmp(c.end) <= 0, "CPU_ENDPOINT_TIME")
	g.need(g.procStart(doc["procStatRaw"], id["pid"]) == id["startTimeTicks"], "CPU_ENDPOINT_PROC")
	c.group = g.cgroup(doc["procCgroupRaw"], cid, "CPU_ENDPOINT_CGROUP")
	counters := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(asText(doc["cpuStatRaw"])), "\n") {
		v := strings.Fields(line)
		if len(v) != 2 || counters[v[0]] != "" || !gateDecimal.MatchString(v[1]) {
			g.need(false, "CPU_ENDPOINT_COUNTER")
			continue
		}
		counters[v[0]] = v[1]
	}
	g.need(counters["usage_usec"] != "", "CPU_ENDPOINT_COUNTER")
	c.usage = g.ns(counters["usage_usec"])
	quota := strings.Fields(asText(doc["cpuMaxRaw"]))
	g.need(len(quota) == 2 && gatePositive.MatchString(quota[0]) && gatePositive.MatchString(quota[1]) && g.ns(quota[0]).Cmp(new(big.Int).Mul(g.ns(quota[1]), big.NewInt(int64(cpus)))) == 0, "CPU_ENDPOINT_QUOTA")
	return c
}
func (p *gatePlan) headroomCPU(g *gateChecks, run string, cpus int, l *gateLifecycle) json.RawMessage {
	first, last := g.read(p.execution, run+"-driver-cpu-before.json"), g.read(p.execution, run+"-driver-cpu-after.json")
	boot := asText(p.dispatch["hostBootId"])
	a := g.cpuEndpoint(first, "before", l.driver, boot, cpus)
	b := g.cpuEndpoint(last, "after", l.driver, boot, cpus)
	g.same(first["identity"], last["identity"], "CPU_ENDPOINT_ANCHOR")
	g.need(a.group == b.group, "CPU_ENDPOINT_ANCHOR")
	g.same(first["cpuMaxRaw"], last["cpuMaxRaw"], "CPU_ENDPOINT_QUOTA_CHANGED")
	cmd := l.steps["run-http"]
	g.need(a.end.Cmp(cmd.start) <= 0 && cmd.end.Cmp(b.start) <= 0 && a.start.Cmp(b.end) < 0 && b.usage.Cmp(a.usage) >= 0, "CPU_ENDPOINT_WINDOW")
	if g.err != nil {
		return nil
	}
	elapsed, usage := new(big.Int).Sub(b.end, a.start), new(big.Int).Sub(b.usage, a.usage)
	n, _ := elapsed.Float64()
	used, _ := usage.Float64()
	return evRecord("usageMicros envelopeElapsedNanoseconds averageCpuCores scope quotaCpus independentlyRecomputed", usage.String(), elapsed.String(), used*1000/n, "whole HTTP workflow including warmup, CLI and wrapper; descriptive only", cpus, true)
}
func (g *gateChecks) phaseCPU(phases []any) {
	g.same(evListField(phases, "name"), []string{"warmup", "measurement"}, "PHASE_INVENTORY")
	for _, v := range phases {
		ms := evNumber(v, "elapsedMs")
		g.need(ms > 0 && evInt(evAt(v, "cpu.user"), 0) && evInt(evAt(v, "cpu.system"), 0), "PHASE_CPU")
		cpu := (evNumber(v, "cpu.user") + evNumber(v, "cpu.system")) / (ms * 1000)
		elu := evNumber(v, "eventLoopUtilization")
		g.need(cpu == evNumber(v, "averageCpuCores") && elu >= 0 && elu <= 1, "PHASE_CPU_ELU")
	}
}
