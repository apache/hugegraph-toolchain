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
package main

import "math"

func jsTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	}
	return true
}
func verifyGoResources(phase, e map[string]any) string {
	r := evidenceChild(phase, "resources")
	if !evidenceNull(phase, "eventLoopUtilization") || !evidenceNull(phase, "eventLoopDelayMs") || !evidenceFields(r, map[string]any{
		"contract": "go-process-cgroup-v1", "nodeEluApplicable": false, "gomaxprocs": e["gomaxprocs"], "declaredQuotaCores": e["cpuQuotaCores"], "declaredMaxRssBytes": e["maxRssBytes"],
	}) {
		return "resource engine/declared limits differ"
	}
	a, b := evidenceChild(r, "start"), evidenceChild(r, "end")
	snapshots := [2]map[string]any{a, b}
	for _, s := range snapshots {
		if !(evidenceNumber(s, "heapAllocBytes") >= 0 && evidenceNumber(s, "heapSysBytes") >= 0 && withinInt(s["numGc"], 0, maxJSSafeInteger) && withinInt(s["gcPauseNs"], 0, maxJSSafeInteger) && withinInt(s["goroutines"], 1, maxJSSafeInteger)) {
			return "invalid Go runtime resource snapshot"
		}
	}
	for _, s := range snapshots {
		cpu := evidenceNumber(s, "cpuUsec")
		if _, ok := s["cgroupPath"].(string); !ok || !(cpu == -1 || cpu >= 0) || !(s["maxRssKiB"] == -1.0 || withinInt(s["maxRssKiB"], 0, maxJSSafeInteger)) || !(evidenceNull(s, "quotaCores") || evidenceNumber(s, "quotaCores") > 0) {
			return "invalid process/cgroup counters"
		}
		counters := evidenceChild(s, "cgroup")
		if counters == nil {
			return "invalid process/cgroup counters"
		}
		for _, v := range counters {
			if !withinInt(v, 0, maxJSSafeInteger) {
				return "invalid process/cgroup counters"
			}
		}
	}
	for _, k := range []string{"numGc", "gcPauseNs"} {
		x, y := evidenceNumber(a, k), evidenceNumber(b, k)
		if y < x || r[k] != y-x {
			return "GC accounting differs"
		}
	}
	first, last := evidenceNumber(a, "cpuUsec"), evidenceNumber(b, "cpuUsec")
	if first >= 0 && last >= first {
		cores := (last - first) / (evidenceNumber(phase, "elapsedMs") * 1000)
		reported, fraction := evidenceNumber(phase, "averageCpuCores"), evidenceNumber(r, "cpuFractionOfDeclaredQuota")
		if !(reported >= 0 && math.Abs(cores-reported) < 1e-9 && fraction >= 0 && math.Abs(fraction-cores/evidenceNumber(e, "cpuQuotaCores")) < 1e-9) {
			return "CPU accounting differs"
		}
	} else if !evidenceNull(phase, "averageCpuCores") || !evidenceNull(r, "cpuFractionOfDeclaredQuota") {
		return "unavailable CPU invented"
	}
	rss := evidenceNumber(b, "maxRssKiB")
	if (rss < 0 && !evidenceNull(phase, "maxRssKiB")) || (rss >= 0 && phase["maxRssKiB"] != rss) {
		return "RSS accounting differs"
	}
	x, y := evidenceNumber(evidenceChild(a, "cgroup"), "throttled_usec"), evidenceNumber(evidenceChild(b, "cgroup"), "throttled_usec")
	if x >= 0 && y >= x {
		if r["throttledUsec"] != y-x {
			return "throttling accounting differs"
		}
	} else if !evidenceNull(r, "throttledUsec") {
		return "throttling accounting differs"
	}
	return ""
}
func goPhaseIssues(phase, e map[string]any) []string {
	issues := []string{}
	r := evidenceChild(phase, "resources")
	a, b := evidenceChild(r, "start"), evidenceChild(r, "end")
	quota := evidenceNumber(e, "cpuQuotaCores")
	name, _ := phase["name"].(string)
	if evidenceNull(phase, "averageCpuCores") || evidenceNull(a, "quotaCores") || evidenceNull(b, "quotaCores") ||
		math.Abs(evidenceNumber(a, "quotaCores")-quota) > 1e-6 || math.Abs(evidenceNumber(b, "quotaCores")-quota) > 1e-6 || evidenceNull(r, "throttledUsec") {
		issues = append(issues, name+":go-resource-isolation-unverified")
	}
	if evidenceNumber(r, "cpuFractionOfDeclaredQuota") > 0.8 || evidenceNumber(r, "throttledUsec") > 0 || evidenceNumber(phase, "late") > 0 || evidenceNumber(phase, "maxRssKiB")*1024 > evidenceNumber(e, "maxRssBytes") {
		issues = append(issues, name+":driver-pressure-observed")
	}
	return issues
}
func verifyGoTraceWriter(run map[string]any, bytes int64, e map[string]any) string {
	w := evidenceChild(run, "traceWriter")
	if w["mode"] != "go-async-byte-bounded-v1" || w["complete"] != true {
		return "trace writer incomplete"
	}
	for _, k := range []string{"maximumPendingBytes", "peakPendingBytes", "enqueuedBytes", "persistedBytes", "records", "writeCalls"} {
		if !withinInt(w[k], 0, maxJSSafeInteger) {
			return "invalid writer counter"
		}
	}
	maximum, peak := evidenceNumber(w, "maximumPendingBytes"), evidenceNumber(w, "peakPendingBytes")
	if bytes > 0 && (maximum == 0 || peak == 0) {
		return "missing pending byte peak"
	}
	phases, ok := run["phases"].([]any)
	if !ok {
		return evidenceCompatibility
	}
	var records float64
	for _, v := range phases {
		p, ok := v.(map[string]any)
		if !ok || !withinInt(p["scheduled"], 0, maxJSSafeInteger) {
			return evidenceCompatibility
		}
		records += evidenceNumber(p, "scheduled")
	}
	if !(maximum <= evidenceNumber(e, "maxPendingBytes") && peak <= maximum && w["enqueuedBytes"] == float64(bytes) && w["persistedBytes"] == float64(bytes) && run["traceBytes"] == float64(bytes) && w["records"] == records && evidenceNumber(w, "writeCalls") >= records) {
		return "trace writer byte/count accounting differs"
	}
	for _, k := range []string{"serializationAndEnqueueMs", "asynchronousWriteWaitMs", "finalFlushWaitMs", "finalSyncMs"} {
		if !(evidenceNumber(w, k) >= 0) {
			return "invalid writer timing"
		}
	}
	return ""
}
