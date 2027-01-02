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
	"maps"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	evTimeNamespace = regexp.MustCompile(`^time:\[[0-9]{1,20}\]$`)
	evOffsetSec     = regexp.MustCompile(`^-?[0-9]{1,12}$`)
	evOffsetNs      = regexp.MustCompile(`^[0-9]{1,9}$`)
	evPythonImpl    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

func evOffsets(value any, code string) (evidenceObject, error) {
	raw, ok := value.(string)
	if !ok || len(raw) > 256 {
		return nil, evIssue(code)
	}
	rows := strings.Split(strings.TrimSpace(raw), "\n")
	if len(rows) != 2 {
		return nil, evIssue(code)
	}
	result := evidenceObject{}
	for i, key := range []string{"monotonic", "boottime"} {
		parts := strings.Fields(rows[i])
		if len(parts) != 3 || parts[0] != key || !evOffsetSec.MatchString(parts[1]) || !evOffsetNs.MatchString(parts[2]) {
			return nil, evIssue(code)
		}
		sec, _ := strconv.ParseInt(parts[1], 10, 64)
		ns, _ := strconv.ParseInt(parts[2], 10, 64)
		result[key] = evidenceObject{"seconds": strconv.FormatInt(sec, 10), "nanoseconds": strconv.FormatInt(ns, 10)}
	}
	return result, nil
}
func evClockText(v any, limit int) bool {
	s := asText(v)
	return len(s) > 0 && len(s) <= limit && !evControlBytes.MatchString(s)
}
func evBool(v any) bool { _, ok := v.(bool); return ok }
func collectorClockInfo(o evidenceObject) bool {
	return evClockText(o["implementation"], 256) && evBool(o["adjustable"]) && evidenceNumber(o, "resolutionSeconds") > 0
}

func checkCollectorExecutable(o evidenceObject, digest, missing bool) error {
	if !evOnly(o, "sourcePath metadata sha256 digestRead") {
		return evIssue("COLLECTOR_CLOCK_EXECUTABLE_FIELDS")
	}
	if o["sourcePath"] != "/proc/self/exe" || o["digestRead"] != digest {
		return evIssue("COLLECTOR_CLOCK_EXECUTABLE_SOURCE")
	}
	if o["metadata"] != nil {
		m := asObject(o["metadata"])
		if !evOnly(m, "bytes device inode mtimeNs ctimeNs") {
			return evIssue("COLLECTOR_CLOCK_EXECUTABLE_METADATA")
		}
		for _, v := range m {
			if !matchesString(nodeDecimal, v) {
				return evIssue("COLLECTOR_CLOCK_INTEGER")
			}
		}
		if !missing {
			size, _ := nodeNanos(m["bytes"])
			if size.Sign() == 0 || size.Cmp(big.NewInt(256<<20)) > 0 {
				return evIssue("COLLECTOR_CLOCK_EXECUTABLE_BUDGET")
			}
		}
	} else if !missing {
		return evIssue("COLLECTOR_CLOCK_EXECUTABLE_MISSING")
	}
	if (digest && !missing || o["sha256"] != nil) && (!digest || !evSHA(o["sha256"])) {
		return evIssue("COLLECTOR_CLOCK_EXECUTABLE_DIGEST")
	}
	return nil
}
func collectorCapture(c evidenceObject, origin string, digest bool) error {
	const fields = "pid startTimeTicks bootId statRaw timeNamespace timeForChildrenNamespace timeOffsetsRaw timeOffsets python clock executable"
	if !evOnly(c, "sourceOrigin availability "+fields+" unavailable captureDrift startedMonotonicNs finishedMonotonicNs") {
		return evIssue("COLLECTOR_CLOCK_CAPTURE_FIELDS")
	}
	if c["sourceOrigin"] != origin || c["availability"] != "observed" && c["availability"] != "unknown" {
		return evIssue("COLLECTOR_CLOCK_CAPTURE_SOURCE")
	}
	t, err := resourceTimes(c["startedMonotonicNs"], c["finishedMonotonicNs"])
	if err != nil {
		return evIssue("COLLECTOR_CLOCK_INTEGER")
	}
	if t[0].Cmp(t[1]) > 0 {
		return evIssue("COLLECTOR_CLOCK_CAPTURE_WINDOW")
	}
	u := asObject(c["unavailable"])
	if _, ok := loaderFields(u, "", "source stat statAfter bootId timeNamespace timeForChildrenNamespace timeOffsets clock executable"); u == nil || !ok {
		return evIssue("COLLECTOR_CLOCK_UNAVAILABLE")
	}
	for _, v := range u {
		if !evClockText(v, 128) {
			return evIssue("COLLECTOR_CLOCK_UNAVAILABLE")
		}
	}
	drift := asList(c["captureDrift"])
	if drift == nil || len(drift) > 2 || len(drift) == 2 && reflect.DeepEqual(drift[0], drift[1]) {
		return evIssue("COLLECTOR_CLOCK_CAPTURE_DRIFT")
	}
	for _, v := range drift {
		if v != "process" && v != "executable" {
			return evIssue("COLLECTOR_CLOCK_CAPTURE_DRIFT")
		}
	}
	if origin == "fixture" || u["source"] != nil {
		want := "platform-not-linux"
		if origin == "fixture" {
			want = "fixture-has-no-production-clock-identity"
		}
		if len(u) != 1 || u["source"] != want {
			return evIssue("COLLECTOR_CLOCK_NONPRODUCTION_SOURCE")
		}
		for _, k := range strings.Fields(fields) {
			if c[k] != nil {
				return evIssue("COLLECTOR_CLOCK_NONPRODUCTION_IDENTITY")
			}
		}
		if len(drift) != 0 || c["availability"] != "unknown" {
			return evIssue("COLLECTOR_CLOCK_NONPRODUCTION_IDENTITY")
		}
		return nil
	}
	if !withinInt(c["pid"], 1, 4194304) {
		return evIssue("COLLECTOR_CLOCK_PID")
	}
	if c["statRaw"] == nil || c["startTimeTicks"] == nil {
		if c["statRaw"] != nil || c["startTimeTicks"] != nil || u["stat"] == nil {
			return evIssue("COLLECTOR_CLOCK_STAT_MISSING")
		}
	} else {
		if u["stat"] != nil {
			return evIssue("COLLECTOR_CLOCK_STAT_MISSING")
		}
		raw := asText(c["statRaw"])
		i := strings.LastIndex(raw, ") ")
		if len(raw) > 4096 || !strings.HasPrefix(raw, evString(c["pid"])+" (") || i < 3 {
			return evIssue("COLLECTOR_CLOCK_RAW_STAT")
		}
		stat := strings.Fields(raw[i+2:])
		if len(stat) < 20 || len(stat[0]) != 1 || !strings.Contains("RSDTtWIPK", stat[0]) || c["startTimeTicks"] != stat[19] {
			return evIssue("COLLECTOR_CLOCK_RAW_STAT")
		}
		if !matchesString(nodeDecimal, c["startTimeTicks"]) {
			return evIssue("COLLECTOR_CLOCK_INTEGER")
		}
		if u["statAfter"] != nil && !slices.Contains(drift, any("process")) {
			return evIssue("COLLECTOR_CLOCK_CAPTURE_DRIFT")
		}
	}
	for _, k := range []string{"bootId", "timeNamespace", "timeForChildrenNamespace"} {
		if c[k] == nil {
			if u[k] == nil {
				return evIssue("COLLECTOR_CLOCK_IDENTITY_MISSING")
			}
			continue
		}
		re := evTimeNamespace
		if k == "bootId" {
			re = uuidBoot
		}
		if u[k] != nil || !matchesString(re, c[k]) {
			return evIssue("COLLECTOR_CLOCK_HOST_IDENTITY")
		}
	}
	if c["timeOffsetsRaw"] == nil || c["timeOffsets"] == nil {
		if c["timeOffsetsRaw"] != nil || c["timeOffsets"] != nil || u["timeOffsets"] == nil {
			return evIssue("COLLECTOR_CLOCK_OFFSETS_MISSING")
		}
	} else {
		if u["timeOffsets"] != nil {
			return evIssue("COLLECTOR_CLOCK_OFFSETS_MISSING")
		}
		offsets, err := evOffsets(c["timeOffsetsRaw"], "COLLECTOR_CLOCK_OFFSETS_RAW")
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(c["timeOffsets"], offsets) {
			return evIssue("COLLECTOR_CLOCK_OFFSETS_REBUILD")
		}
	}
	py := asObject(c["python"])
	if !evOnly(py, "reportedExecutable version implementation") {
		return evIssue("COLLECTOR_CLOCK_PYTHON_FIELDS")
	}
	v := asText(py["version"])
	if !evClockText(py["reportedExecutable"], 4096) || !strings.HasPrefix(asText(py["reportedExecutable"]), "/") || v == "" || len(v) > 4096 || strings.ContainsRune(v, 0) || !matchesString(evPythonImpl, py["implementation"]) {
		return evIssue("COLLECTOR_CLOCK_PYTHON")
	}
	if (c["clock"] == nil) != (u["clock"] != nil) {
		return evIssue("COLLECTOR_CLOCK_INFO_MISSING")
	}
	if c["clock"] != nil {
		clock := asObject(c["clock"])
		if !evOnly(clock, "api implementation monotonic adjustable resolutionSeconds") {
			return evIssue("COLLECTOR_CLOCK_INFO_FIELDS")
		}
		if !collectorClockInfo(clock) || clock["api"] != "time.monotonic_ns" || !evBool(clock["monotonic"]) {
			return evIssue("COLLECTOR_CLOCK_INFO")
		}
	}
	if err := checkCollectorExecutable(asObject(c["executable"]), digest, u["executable"] != nil); err != nil {
		return err
	}
	if slices.Contains(drift, any("executable")) != (u["executable"] == "clock-executable-changed-during-read") {
		return evIssue("COLLECTOR_CLOCK_CAPTURE_DRIFT")
	}
	if (c["availability"] == "observed") != (len(u)+len(drift) == 0) {
		return evIssue("COLLECTOR_CLOCK_CAPTURE_AVAILABILITY")
	}
	return nil
}

func collectorChanges(a, b evidenceObject) []string {
	changed := map[string]bool{}
	for _, c := range []evidenceObject{a, b} {
		for _, v := range asList(c["captureDrift"]) {
			changed[asText(v)] = true
		}
	}
	for _, k := range strings.Fields("sourceOrigin pid startTimeTicks bootId timeNamespace timeForChildrenNamespace timeOffsets python clock") {
		if a[k] != nil && !reflect.DeepEqual(a[k], b[k]) {
			changed[k] = true
		}
	}
	old, next := asObject(a["executable"]), asObject(b["executable"])
	if old["metadata"] != nil && (old["sourcePath"] != next["sourcePath"] || !reflect.DeepEqual(old["metadata"], next["metadata"])) {
		changed["executable.metadata"] = true
	}
	return append([]string{}, slices.Sorted(maps.Keys(changed))...)
}

// Compare only the observations and host provenance the execution supplied.
// Clock consistency alone never turns into an accepted host association.
func collectorClock(summary evidenceObject, raw viewObject, boot, component, python string) (json.RawMessage, error) {
	return replayCollectorClock(summary, raw, boot, component, python, true)
}
func replayCollectorClock(summary evidenceObject, raw viewObject, boot, component, python string, requirePython bool) (json.RawMessage, error) {
	runtime := []string{"hostBootId", "componentSha256", "pythonExecutable", "pythonVersion"}
	remaining := []string{"host-reference-clock-binding", "predeclared-clock-quality-thresholds"}
	const prefix = "status rawValidated sourceOrigin"
	const suffix = "verified hostAssociation performanceAccepted runtimeSource pendingGates"
	origin := asText(summary["sourceOrigin"])
	if !evHas(summary, "clockIdentity") {
		source := evRecord("status bindings pendingGates", "unavailable", evidenceObject{}, runtime)
		return evRecord(prefix+" reason "+suffix+" identity window changedFields", "unavailable", false, origin, "legacy-no-collector-clock-identity", false, "unverified", false, source, append(runtime, remaining...), nil, nil, []string{}), nil
	}
	c := asObject(summary["clockIdentity"])
	if !evOnly(c, "schemaVersion kind sourceOrigin availability verified hostAssociation before after changedFields executableHashMaxBytes executableHashMaxNs") {
		return nil, evIssue("COLLECTOR_CLOCK_FIELDS")
	}
	if !evidenceFields(c, evidenceObject{"schemaVersion": 1.0, "kind": "http-collector-clock-identity", "sourceOrigin": origin, "verified": false, "hostAssociation": "unverified", "executableHashMaxBytes": float64(256 << 20), "executableHashMaxNs": "2000000000"}) || origin != "fixture" && origin != "linux-procfs" {
		return nil, evIssue("COLLECTOR_CLOCK_KIND")
	}
	if !evidenceFields(summary, evidenceObject{"schemaVersion": 1.0, "kind": "http-resource-summary"}) || !withinInt(summary["collectorPid"], 1, 4194304) || !evSHA(summary["componentSha256"]) || !evClockText(summary["pythonExecutable"], 4096) || !strings.HasPrefix(asText(summary["pythonExecutable"]), "/") || !evClockText(summary["pythonVersion"], 64) || (summary["status"] != "completed" && summary["status"] != "partial") {
		return nil, evIssue("COLLECTOR_CLOCK_SUMMARY")
	}
	clock := asObject(summary["clock"])
	if !evOnly(clock, "implementation resolutionSeconds adjustable") || !collectorClockInfo(clock) {
		return nil, evIssue("COLLECTOR_CLOCK_SUMMARY_CLOCK")
	}
	a, b := asObject(c["before"]), asObject(c["after"])
	if err := collectorCapture(a, origin, true); err != nil {
		return nil, err
	}
	if err := collectorCapture(b, origin, false); err != nil {
		return nil, err
	}
	changes := collectorChanges(a, b)
	if !evSame(changes, c["changedFields"]) {
		return nil, evIssue("COLLECTOR_CLOCK_CHANGED_FIELDS_REBUILD")
	}
	observed := a["availability"] == "observed" && b["availability"] == "observed" && len(changes) == 0
	status, availability := "unknown", "unknown"
	if observed {
		status, availability = "raw-consistent", "observed"
	}
	if c["availability"] != availability {
		return nil, evIssue("COLLECTOR_CLOCK_AVAILABILITY_REBUILD")
	}
	if len(changes) != 0 && (summary["status"] != "partial" || summary["identityContinuous"] != false) {
		return nil, evIssue("COLLECTOR_CLOCK_DRIFT_TERMINAL")
	}
	if a["pid"] != nil && a["pid"] != summary["collectorPid"] {
		return nil, evIssue("COLLECTOR_CLOCK_SUMMARY_PID")
	}
	if a["bootId"] != nil && a["bootId"] != evAt(summary, "host.bootId") {
		return nil, evIssue("COLLECTOR_CLOCK_SUMMARY_BOOT")
	}
	if a["python"] != nil {
		v := strings.Fields(evText(a, "python.version"))
		if evAt(a, "python.reportedExecutable") != summary["pythonExecutable"] || len(v) == 0 || v[0] != summary["pythonVersion"] {
			return nil, evIssue("COLLECTOR_CLOCK_SUMMARY_PYTHON")
		}
	}
	if a["clock"] != nil && !evidenceFields(asObject(a["clock"]), clock) {
		return nil, evIssue("COLLECTOR_CLOCK_SUMMARY_CLOCK")
	}
	times, err := resourceTimes(a["finishedMonotonicNs"], summary["startedMonotonicNs"], b["startedMonotonicNs"], b["finishedMonotonicNs"], summary["finishedMonotonicNs"])
	if err != nil {
		return nil, evIssue("COLLECTOR_CLOCK_INTEGER")
	}
	for i := 1; i < len(times); i++ {
		if times[i-1].Cmp(times[i]) > 0 {
			return nil, evIssue("COLLECTOR_CLOCK_COLLECTION_WINDOW")
		}
	}
	if !withinInt(summary["samples"], 1, 100000) {
		return nil, evIssue("COLLECTOR_CLOCK_SAMPLE_COUNT")
	}
	first, last := summary["firstSampleStartedMonotonicNs"], summary["lastSampleFinishedMonotonicNs"]
	bounds, err := resourceTimes(first, last)
	if err != nil || bounds[0].Cmp(times[1]) < 0 || bounds[0].Cmp(bounds[1]) > 0 || bounds[1].Cmp(times[2]) > 0 {
		return nil, evIssue("COLLECTOR_CLOCK_SAMPLE_WINDOW")
	}
	if wire, err := jsJSON(c); err != nil || len(wire) > 65536 {
		return nil, evIssue("COLLECTOR_CLOCK_BYTE_BUDGET")
	}
	if !evSHA(component) || (requirePython || python != "") && !evSHA(python) || !uuidBoot.MatchString(boot) {
		return nil, evIssue("COLLECTOR_CLOCK_EXPECTATIONS")
	}
	bindings := newGraphState()
	var pending []string
	for i, item := range []struct {
		actual         any
		expected, code string
	}{{a["bootId"], boot, "BOOT"}, {summary["componentSha256"], component, "COMPONENT"}, {evAt(a, "executable.sha256"), python, "PYTHON_EXECUTABLE"}, {nil, "", ""}} {
		state := "matched"
		if item.expected == "" {
			state = "unverified"
		} else if item.actual == nil {
			state = "unavailable"
		} else if item.actual != item.expected {
			return nil, evIssue("COLLECTOR_CLOCK_" + item.code + "_BINDING")
		}
		if state != "matched" {
			pending = append(pending, runtime[i])
		}
		bindings.set(runtime[i], state)
	}
	if !observed {
		pending = append(pending, "collector-clock-observations-unavailable")
	}
	runtimeStatus := "unverified"
	if origin == "fixture" || !observed {
		runtimeStatus = "unavailable"
	}
	source := evRecord("status bindings pendingGates", runtimeStatus, bindings.wire(), pending)
	var identity any
	if a["pid"] != nil {
		id := newGraphState()
		raw.child("clockIdentity").child("before").copyTo(id, "pid startTimeTicks bootId timeNamespace timeForChildrenNamespace timeOffsets python clock")
		id.set("executableSha256", evAt(a, "executable.sha256"))
		identity = id.wire()
	}
	window := evRecord("beforeStartNs beforeFinishNs collectionStartNs collectionFinishNs firstSampleStartNs lastSampleFinishNs afterStartNs afterFinishNs", a["startedMonotonicNs"], a["finishedMonotonicNs"], summary["startedMonotonicNs"], summary["finishedMonotonicNs"], first, last, b["startedMonotonicNs"], b["finishedMonotonicNs"])
	return evRecord(prefix+" "+suffix+" changedFields identity window", status, true, origin, false, "unverified", false, source, append(pending, remaining...), changes, identity, window), nil
}
