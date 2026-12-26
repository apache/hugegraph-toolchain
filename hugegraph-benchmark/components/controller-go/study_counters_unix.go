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
	"maps"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

var (
	resourceRoleName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	devicePair       = regexp.MustCompile(`^[0-9]+:[0-9]+$`)
)

const resourceMetricFields = "cpu.stat cpu.max memory.current memory.peak memory.max memory.swap.current memory.swap.max memory.stat memory.events pids.current pids.max pids.events io.stat cpu.pressure memory.pressure io.pressure cgroup.events"

func resourceSpec(spec evidenceObject) error {
	if !evOnly(spec, "schemaVersion kind intervalMs durationMs maxSamples maxOutputBytes filesystemPath roles controlledStop") {
		return evIssue("RESOURCE_SPEC_FIELDS")
	}
	if spec["schemaVersion"] != 1.0 || spec["kind"] != "http-resource-collection" {
		return evIssue("RESOURCE_SPEC_IDENTITY")
	}
	if !withinInt(spec["intervalMs"], 100, 60000) || !withinInt(spec["durationMs"], 100, 86400000) || !withinInt(spec["maxSamples"], 1, 100000) || !withinInt(spec["maxOutputBytes"], 131072, 64<<20) ||
		evidenceNumber(spec, "intervalMs") > evidenceNumber(spec, "durationMs") || !resourcePath(spec["filesystemPath"]) {
		return evIssue("RESOURCE_SPEC_BUDGET")
	}
	stop := asObject(spec["controlledStop"])
	if !evOnly(stop, "path token") || !resourcePath(stop["path"]) || !matchesString(studyID, stop["token"]) {
		return evIssue("RESOURCE_STOP_SPEC")
	}
	list := asList(spec["roles"])
	if len(list) < 1 || len(list) > 8 {
		return evIssue("RESOURCE_ROLES")
	}
	seen := map[string]bool{}
	for _, item := range list {
		r := asObject(item)
		id := asText(r["role"])
		if seen[id] {
			return evIssue("RESOURCE_ROLES")
		}
		seen[id] = true
		pid, has := r["hostPid"]
		keys := "role hostPid"
		if !has {
			keys = "role anchorPid cgroupPath"
			pid = r["anchorPid"]
		}
		if !evOnly(r, keys) {
			return evIssue("RESOURCE_ROLE_FIELDS")
		}
		if !resourceRoleName.MatchString(id) || !withinInt(pid, 1, 4194304) || !has && !resourcePath(r["cgroupPath"]) {
			return evIssue("RESOURCE_ROLE_IDENTITY")
		}
	}
	return nil
}
func resourceMap(v any) error {
	if v == nil {
		return nil
	}
	row := asObject(v)
	if row == nil {
		return evIssue("RESOURCE_COUNTER_MAP")
	}
	for _, n := range row {
		if _, err := resourceCounter(n); err != nil {
			return err
		}
	}
	return nil
}
func pressureTotals(v any) (evidenceObject, error) {
	if v == nil {
		return nil, nil
	}
	if len(asObject(v)) == 0 {
		return nil, evIssue("RESOURCE_PRESSURE")
	}
	out := evidenceObject{}
	for k, val := range asObject(v) {
		row := asObject(val)
		if (k != "some" && k != "full") || !evOnly(row, "avg10 avg60 avg300 total") {
			return nil, evIssue("RESOURCE_PRESSURE")
		}
		for _, name := range []string{"avg10", "avg60", "avg300"} {
			if x := evidenceNumber(row, name); !(x >= 0 && x <= 100) {
				return nil, evIssue("RESOURCE_PRESSURE")
			}
		}
		if _, err := resourceCounter(row["total"]); err != nil {
			return nil, err
		}
		out[k] = row["total"]
	}
	return out, nil
}

func sameResourceNumber(a, b any) bool {
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return ok && math.Abs(x-y) <= 4*0x1p-52*max(1, math.Abs(x), math.Abs(y))
	case evidenceObject:
		other := asObject(b)
		if other == nil || len(x) != len(other) {
			return false
		}
		for k, v := range x {
			if !evHas(other, k) || !sameResourceNumber(v, other[k]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a, b)
	}
}

func resourceHost(h evidenceObject, expected string) error {
	if !evOnly(h, "cpuTicks memoryBytes loadAverage disks pressure filesystem unavailable") {
		return evIssue("RESOURCE_HOST_INVENTORY")
	}
	missing := map[string]bool{}
	for _, k := range []string{"cpuTicks", "memoryBytes", "loadAverage", "disks"} {
		if h[k] == nil {
			missing[k] = true
		}
	}
	if err := resourceMap(h["cpuTicks"]); err != nil {
		return err
	}
	if h["cpuTicks"] != nil && !evOnly(asObject(h["cpuTicks"]), "user nice system idle iowait irq softirq steal") {
		return evIssue("RESOURCE_HOST_CPU_FIELDS")
	}
	if h["memoryBytes"] != nil {
		mem := asObject(h["memoryBytes"])
		if !evOnly(mem, "MemTotal MemAvailable MemFree Buffers Cached SwapTotal SwapFree") {
			return evIssue("RESOURCE_HOST_MEMORY_FIELDS")
		}
		for k, v := range mem {
			if v == nil {
				missing["memory."+k] = true
				continue
			}
			if _, err := resourceUint(v); err != nil {
				return err
			}
		}
	}
	if h["loadAverage"] != nil {
		vals := asList(h["loadAverage"])
		if len(vals) != 3 {
			return evIssue("RESOURCE_HOST_LOAD")
		}
		for _, v := range vals {
			if x, ok := v.(float64); !ok || x < 0 {
				return evIssue("RESOURCE_HOST_LOAD")
			}
		}
	}
	if h["disks"] != nil {
		devices := asObject(h["disks"])
		if devices == nil {
			return evIssue("RESOURCE_HOST_DISK")
		}
		for dev, x := range devices {
			obj := asObject(x)
			if !devicePair.MatchString(dev) || !evStrings(obj, "name") || !evOnly(obj, "name readOperations readSectors512 readMillis writeOperations writeSectors512 writeMillis inflight ioMillis weightedIoMillis") {
				return evIssue("RESOURCE_HOST_DISK")
			}
			for k, v := range obj {
				if k != "name" {
					if _, err := resourceCounter(v); err != nil {
						return err
					}
				}
			}
		}
	}
	p := asObject(h["pressure"])
	if !evOnly(p, "cpu memory io") {
		return evIssue("RESOURCE_HOST_PRESSURE")
	}
	for k, v := range p {
		if v == nil {
			missing[k+".pressure"] = true
			continue
		}
		if _, err := pressureTotals(v); err != nil {
			return err
		}
	}
	u := asObject(h["unavailable"])
	if u == nil || len(missing) != len(u) {
		return evIssue("RESOURCE_HOST_MISSING_REASONS")
	}
	for k := range missing {
		if !evHas(u, k) {
			return evIssue("RESOURCE_HOST_MISSING_REASONS")
		}
	}
	f := asObject(h["filesystem"])
	if !resourcePath(f["path"]) || expected != "" && f["path"] != expected {
		return evIssue("RESOURCE_HOST_SAMPLE")
	}
	ns, err := resourceTimes(f["device"], f["availableBytes"], f["totalBytes"])
	if err != nil {
		return err
	}
	if ns[1].Cmp(ns[2]) > 0 {
		return evIssue("RESOURCE_FILESYSTEM")
	}
	return nil
}

func checkResourceIdentity(id, spec evidenceObject, boot string, expected evidenceObject) error {
	pid, ok := spec["hostPid"]
	if !ok {
		pid = spec["anchorPid"]
	}
	if !evOnly(id, "pid startTimeTicks cgroupPath mountId bootId device inode cgroupType") || !evidenceFields(id, evidenceObject{"pid": pid, "bootId": boot}) || !resourcePath(id["cgroupPath"]) {
		return evIssue("RESOURCE_PROCESS_IDENTITY")
	}
	switch id["cgroupType"] {
	case "domain", "domain threaded", "domain invalid", "threaded":
	default:
		return evIssue("RESOURCE_PROCESS_IDENTITY")
	}
	for _, k := range []string{"startTimeTicks", "mountId", "device", "inode"} {
		if _, err := resourceCounter(id[k]); err != nil {
			return err
		}
	}
	if evHas(spec, "cgroupPath") && !reflect.DeepEqual(id["cgroupPath"], spec["cgroupPath"]) {
		return evIssue("RESOURCE_CGROUP_PATH")
	}
	if expected != nil && (!evidenceFields(id, evidenceObject{"pid": expected["hostPid"], "startTimeTicks": expected["startTimeTicks"]}) || !strings.HasSuffix(asText(id["cgroupPath"]), asText(expected["cgroupMember"]))) {
		return evIssue("RESOURCE_PROCESS_BINDING")
	}
	return nil
}

func resourceValues(role, limits evidenceObject) error {
	v, u := asObject(role["values"]), asObject(role["unavailable"])
	if !evOnly(v, resourceMetricFields) {
		return evIssue("RESOURCE_METRIC_INVENTORY")
	}
	if u == nil {
		return evIssue("RESOURCE_MISSING_REASONS")
	}
	missing := 0
	for _, k := range strings.Fields(resourceMetricFields) {
		x := v[k]
		if x == nil {
			missing++
			if !validPairedText(u[k], 128) {
				return evIssue("RESOURCE_MISSING_REASONS")
			}
			continue
		}
		switch k {
		case "cpu.pressure", "memory.pressure", "io.pressure":
			if _, err := pressureTotals(x); err != nil {
				return err
			}
		case "cpu.max":
			val := asObject(x)
			if !evOnly(val, "quotaMicros periodMicros") {
				return evIssue("RESOURCE_CPU_LIMIT")
			}
			period, err := resourceCounter(val["periodMicros"])
			if err != nil {
				return err
			}
			if period == 0 {
				return evIssue("RESOURCE_CPU_LIMIT")
			}
			if val["quotaMicros"] == "max" {
				if limits != nil {
					return evIssue("RESOURCE_CPU_LIMIT_DIFFER")
				}
				continue
			}
			quota, err := resourceCounter(val["quotaMicros"])
			if err != nil {
				return err
			}
			if quota == 0 {
				return evIssue("RESOURCE_CPU_LIMIT")
			}
			if limits != nil {
				derived := big.NewInt(int64(math.Round(evidenceNumber(limits, "cpus") * 1e9)))
				derived.Mul(derived, new(big.Int).SetUint64(period)).Quo(derived, big.NewInt(1e9))
				derived.Sub(derived, new(big.Int).SetUint64(quota))
				if derived.Abs(derived).Cmp(big.NewInt(1)) > 0 {
					return evIssue("RESOURCE_CPU_LIMIT_DIFFER")
				}
			}
		case "io.stat":
			io := asObject(x)
			if io == nil {
				return evIssue("RESOURCE_IO_SHAPE")
			}
			for device, row := range io {
				if !devicePair.MatchString(device) || row == nil {
					return evIssue("RESOURCE_IO_DEVICE")
				}
				if err := resourceMap(row); err != nil {
					return err
				}
			}
		case "cpu.stat", "memory.stat", "memory.events", "pids.events", "cgroup.events":
			if err := resourceMap(x); err != nil {
				return err
			}
			if len(asObject(x)) == 0 {
				return evIssue("RESOURCE_EMPTY_COUNTERS")
			}
		default:
			if x != "max" || k != "memory.max" && k != "memory.swap.max" && k != "pids.max" {
				if _, err := resourceCounter(x); err != nil {
					return err
				}
			}
		}
	}
	if missing != len(u) {
		return evIssue("RESOURCE_MISSING_REASONS")
	}
	for family, fields := range map[string]string{"cpu.stat": "usage_usec", "memory.events": "oom oom_kill", "pids.events": "max", "cgroup.events": "populated"} {
		if v[family] == nil {
			continue
		}
		for _, name := range strings.Fields(fields) {
			if !evHas(asObject(v[family]), name) {
				return evIssue("RESOURCE_REQUIRED_COUNTER_MISSING")
			}
		}
	}
	if limits != nil {
		for k, want := range map[string]string{"memory.max": evString(limits["memoryBytes"]), "memory.swap.max": "0", "pids.max": evString(limits["pids"])} {
			if v[k] != nil && v[k] != want {
				return evIssue("RESOURCE_LIMIT_DIFFER")
			}
		}
	}
	return nil
}

// The values have already passed resourceValues/Host. Preserve a missing
// metric as null and reject backwards counters, including across hotplug.
func deltaCounters(a, b evidenceObject) (any, error) {
	if a == nil || b == nil {
		return nil, nil
	}
	delta := evidenceObject{}
	for k := range a {
		delta[k] = nil
	}
	for k, v := range b {
		if a[k] == nil {
			delta[k] = nil
			continue
		}
		x, err := resourceCounter(a[k])
		if err != nil {
			return nil, err
		}
		y, err := resourceCounter(v)
		if err != nil {
			return nil, err
		}
		if y < x {
			return nil, evIssue("RESOURCE_COUNTER_RESET")
		}
		delta[k] = strconv.FormatUint(y-x, 10)
	}
	return delta, nil
}

func resourceInterval(before, after evidenceObject) (evidenceObject, error) {
	times, err := resourceTimes(before["finishedMonotonicNs"], after["finishedMonotonicNs"])
	if err != nil {
		return nil, err
	}
	elapsed := new(big.Int).Sub(times[1], times[0])
	if elapsed.Sign() <= 0 {
		return nil, evIssue("RESOURCE_SAMPLE_INTERVAL")
	}
	a, b := asObject(before["values"]), asObject(after["values"])
	for _, k := range []string{"cpu.max", "memory.max", "memory.swap.max", "pids.max"} {
		if a[k] != nil && b[k] != nil && !reflect.DeepEqual(a[k], b[k]) {
			return nil, evIssue("RESOURCE_CONTROLS_CHANGED")
		}
	}
	counters := evidenceObject{"io.stat": nil}
	for _, k := range []string{"cpu.stat", "memory.events", "pids.events", "cpu.pressure", "memory.pressure", "io.pressure"} {
		x, y := asObject(a[k]), asObject(b[k])
		if strings.HasSuffix(k, ".pressure") {
			x, err = pressureTotals(a[k])
			if err != nil {
				return nil, err
			}
			y, err = pressureTotals(b[k])
			if err != nil {
				return nil, err
			}
		}
		counters[k], err = deltaCounters(x, y)
		if err != nil {
			return nil, err
		}
	}
	if a["io.stat"] != nil && b["io.stat"] != nil {
		x, y := asObject(a["io.stat"]), asObject(b["io.stat"])
		devs := maps.Clone(x)
		maps.Copy(devs, y)
		for dev := range devs {
			devs[dev], err = deltaCounters(asObject(x[dev]), asObject(y[dev]))
			if err != nil {
				return nil, err
			}
		}
		counters["io.stat"] = devs
	}
	var average any
	if v := asObject(counters["cpu.stat"])["usage_usec"]; v != nil {
		n, err := resourceCounter(v)
		if err != nil {
			return nil, err
		}
		ns, _ := elapsed.Float64()
		average = float64(n) * 1000 / ns
	}
	return evidenceObject{"elapsedNs": elapsed.String(), "counters": counters, "averageCpuCores": average}, nil
}

const resourceSummaryNames = "samples maximumObservedMemoryCurrentBytes maximumObservedPids cumulativeMemoryPeakBytesAtLastSample cpuUsageMicros cpuCoveredIntervalNs cpuObservedIntervals averageCpuCoresOverObservedIntervals oomKillsWithinObservedIntervals pidFailuresWithinObservedIntervals"

func accumulateResources(observed evidenceObject, role evidenceObject) error {
	key := asText(role["role"])
	row := asObject(observed[key])
	if row == nil {
		row = evidenceObject{}
		for _, field := range strings.Fields(resourceSummaryNames) {
			row[field] = nil
		}
		row["samples"], row["cpuObservedIntervals"], row["cpuCoveredIntervalNs"] = 0.0, 0.0, "0"
		observed[key] = row
	}
	row["samples"] = evidenceNumber(row, "samples") + 1
	values := asObject(role["values"])
	for field, target := range map[string]string{"memory.current": "maximumObservedMemoryCurrentBytes", "pids.current": "maximumObservedPids"} {
		if values[field] == nil {
			continue
		}
		n, err := resourceCounter(values[field])
		if err != nil {
			return err
		}
		if row[target] != nil {
			old, err := resourceCounter(row[target])
			if err != nil {
				return err
			}
			n = max(n, old)
		}
		row[target] = strconv.FormatUint(n, 10)
	}
	row["cumulativeMemoryPeakBytesAtLastSample"] = values["memory.peak"]
	interval := asObject(role["interval"])
	if interval == nil {
		return nil
	}
	counters := asObject(interval["counters"])
	add := func(key string, v any) error {
		n, err := resourceUint(v)
		if err != nil {
			return err
		}
		if row[key] != nil {
			old, err := resourceUint(row[key])
			if err != nil {
				return err
			}
			n.Add(n, old)
		}
		row[key] = n.String()
		return nil
	}
	if usage := asObject(counters["cpu.stat"])["usage_usec"]; usage != nil {
		if err := add("cpuUsageMicros", usage); err != nil {
			return err
		}
		if err := add("cpuCoveredIntervalNs", interval["elapsedNs"]); err != nil {
			return err
		}
		row["cpuObservedIntervals"] = evidenceNumber(row, "cpuObservedIntervals") + 1
		ns, err := resourceTimes(row["cpuUsageMicros"], row["cpuCoveredIntervalNs"])
		if err != nil {
			return err
		}
		u, _ := ns[0].Float64()
		n, _ := ns[1].Float64()
		row["averageCpuCoresOverObservedIntervals"] = u * 1000 / n
	}
	for _, field := range [][3]string{{"memory.events", "oom_kill", "oomKillsWithinObservedIntervals"}, {"pids.events", "max", "pidFailuresWithinObservedIntervals"}} {
		if v := asObject(counters[field[0]])[field[1]]; v != nil {
			if err := add(field[2], v); err != nil {
				return err
			}
		}
	}
	return nil
}
