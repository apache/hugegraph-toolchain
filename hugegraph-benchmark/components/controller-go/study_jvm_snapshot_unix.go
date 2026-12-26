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
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

func jvmText(v any, cap int) bool {
	s := asText(v)
	return s != "" && len(s) <= cap && !strings.ContainsRune(s, 0)
}

func jvmClockFile(f evidenceObject, source string, digest bool) error {
	if !evOnly(f, "sourcePath path metadata sha256 digestRead") {
		return evIssue("JVM_CLOCK_EXECUTABLE_FIELDS")
	}
	if f["sourcePath"] != source || f["digestRead"] != digest || !jvmText(f["path"], 4096) || !strings.HasPrefix(asText(f["path"]), "/") || strings.HasSuffix(asText(f["path"]), " (deleted)") {
		return evIssue("JVM_CLOCK_EXECUTABLE_SOURCE")
	}
	m := asObject(f["metadata"])
	if !evOnly(m, "bytes deviceMajor deviceMinor inode mtimeNs ctimeNs") {
		return evIssue("JVM_CLOCK_EXECUTABLE_METADATA")
	}
	ints, err := jvmTimes(m["bytes"], m["inode"], m["mtimeNs"], m["ctimeNs"])
	if err != nil {
		return err
	}
	if ints[0].Sign() <= 0 || ints[0].Cmp(big.NewInt(256<<20)) > 0 || ints[1].Sign() <= 0 || !withinInt(m["deviceMajor"], 0, 0xffffffff) || !withinInt(m["deviceMinor"], 0, 0xffffffff) {
		return evIssue("JVM_CLOCK_EXECUTABLE_METADATA")
	}
	if digest && !evSHA(f["sha256"]) || !digest && f["sha256"] != nil {
		return evIssue("JVM_CLOCK_EXECUTABLE_DIGEST")
	}
	return nil
}

func jvmClockProcess(p evidenceObject, capture, digest bool) error {
	keys := "pid statRaw statAfterRaw startTimeTicks startTimeTicksAfter bootId timeNamespace timeForChildrenNamespace timeOffsetsRaw executable"
	if capture {
		keys += " python clock"
	}
	if !evOnly(p, keys) {
		return evIssue("JVM_CLOCK_PROCESS_FIELDS")
	}
	if !withinInt(p["pid"], 1, 4194304) || !matchesString(uuidBoot, p["bootId"]) || !matchesString(evTimeNamespace, p["timeNamespace"]) || !matchesString(evTimeNamespace, p["timeForChildrenNamespace"]) {
		return evIssue("JVM_CLOCK_PROCESS_IDENTITY")
	}
	for _, pair := range [][2]string{{"statRaw", "startTimeTicks"}, {"statAfterRaw", "startTimeTicksAfter"}} {
		raw := asText(p[pair[0]])
		if !jvmText(raw, 4096) {
			return evIssue("JVM_CLOCK_STAT_RAW")
		}
		if err := jvmProcessStat(raw, p["pid"], p[pair[1]]); err != nil {
			return err
		}
		fields := strings.Fields(raw[strings.LastIndex(raw, ")")+1:])
		if len(fields[0]) != 1 || !strings.Contains("RSDTtWIPK", fields[0]) {
			return evIssue("JVM_CLOCK_STAT_RAW")
		}
	}
	if _, err := evOffsets(p["timeOffsetsRaw"], "JVM_CLOCK_OFFSETS"); err != nil {
		return err
	}
	source := "/proc/" + evString(p["pid"]) + "/exe"
	if capture {
		source = "/proc/self/exe"
	}
	if err := jvmClockFile(asObject(p["executable"]), source, digest); err != nil {
		return err
	}
	if !capture {
		return nil
	}
	py, c := asObject(p["python"]), asObject(p["clock"])
	if !evOnly(py, "reportedExecutable version implementation") {
		return evIssue("JVM_CLOCK_PYTHON_FIELDS")
	}
	if !jvmText(py["reportedExecutable"], 4096) || !strings.HasPrefix(asText(py["reportedExecutable"]), "/") || !jvmText(py["version"], 4096) || !matchesString(evPythonImpl, py["implementation"]) {
		return evIssue("JVM_CLOCK_PYTHON")
	}
	if !evOnly(c, "api implementation monotonic adjustable resolutionSeconds") {
		return evIssue("JVM_CLOCK_INFO_FIELDS")
	}
	if c["api"] != "time.monotonic_ns" || !jvmText(c["implementation"], 256) || !evBool(c["monotonic"]) || !evBool(c["adjustable"]) || !(evidenceNumber(c, "resolutionSeconds") > 0) {
		return evIssue("JVM_CLOCK_INFO")
	}
	return nil
}

var jvmMissingKey = regexp.MustCompile(`^(source|component|(?:capture|jvm)\.(?:statRaw|statAfterRaw|startTimeTicks|startTimeTicksAfter|bootId|timeNamespace|timeForChildrenNamespace|timeOffsetsRaw|executable|clock))$`)

func jvmSnapshot(point evidenceObject, origin string, digest bool) (bool, error) {
	if !evOnly(point, "sourceOrigin captureComponentSha256 startedMonotonicNs finishedMonotonicNs capture jvm unavailable") {
		return false, evIssue("JVM_CLOCK_SNAPSHOT_FIELDS")
	}
	times, err := jvmTimes(point["startedMonotonicNs"], point["finishedMonotonicNs"])
	if err != nil {
		return false, err
	}
	if point["sourceOrigin"] != origin || times[0].Cmp(times[1]) > 0 {
		return false, evIssue("JVM_CLOCK_SNAPSHOT_WINDOW")
	}
	missing := asObject(point["unavailable"])
	if missing == nil || len(missing) > 21 {
		return false, evIssue("JVM_CLOCK_UNAVAILABLE")
	}
	for k, v := range missing {
		if !jvmMissingKey.MatchString(k) || !jvmText(v, 128) {
			return false, evIssue("JVM_CLOCK_UNAVAILABLE")
		}
	}
	for _, role := range []string{"capture", "jvm"} {
		if point[role] != nil && asObject(point[role]) == nil {
			return false, evIssue("JVM_CLOCK_PARTIAL_PROCESS")
		}
	}
	if origin == "fixture" || missing["source"] != nil {
		reason := "platform-not-linux"
		if origin == "fixture" {
			reason = "fixture-has-no-production-clock-identity"
		}
		if point["capture"] != nil || point["jvm"] != nil || point["captureComponentSha256"] != nil || len(missing) != 1 || missing["source"] != reason {
			return false, evIssue("JVM_CLOCK_NONPRODUCTION_SOURCE")
		}
	}
	if len(missing) > 0 {
		return false, nil
	}
	if !evSHA(point["captureComponentSha256"]) {
		return false, evIssue("JVM_CLOCK_CAPTURE_COMPONENT")
	}
	if err := jvmClockProcess(asObject(point["capture"]), true, digest); err != nil {
		return false, err
	}
	if err := jvmClockProcess(asObject(point["jvm"]), false, false); err != nil {
		return false, err
	}
	return true, nil
}

func jvmChanges(a, b evidenceObject) []string {
	out := map[string]bool{}
	if a["captureComponentSha256"] != nil && !reflect.DeepEqual(a["captureComponentSha256"], b["captureComponentSha256"]) {
		out["captureComponentSha256"] = true
	}
	for _, role := range []string{"capture", "jvm"} {
		first, last := asObject(a[role]), asObject(b[role])
		if first == nil || last == nil {
			continue
		}
		for _, k := range strings.Fields("pid startTimeTicks bootId timeNamespace timeForChildrenNamespace timeOffsetsRaw python clock") {
			if first[k] != nil && !reflect.DeepEqual(first[k], last[k]) {
				out[role+"."+k] = true
			}
		}
		for _, s := range []evidenceObject{first, last} {
			if !reflect.DeepEqual(s["startTimeTicks"], s["startTimeTicksAfter"]) && (!evHas(s, "startTimeTicks") || s["startTimeTicks"] != nil) {
				out[role+".process"] = true
			}
		}
		if first["executable"] != nil && last["executable"] != nil {
			for _, field := range []string{"executable.sourcePath", "executable.path", "executable.metadata"} {
				if !reflect.DeepEqual(evAt(first, field), evAt(last, field)) {
					out[role+"."+field] = true
				}
			}
		}
	}
	return append([]string{}, slices.Sorted(maps.Keys(out))...)
}

func jvmClockHeader(value evidenceObject, initial bool) error {
	keys := "schemaVersion kind sourceOrigin captureComponentSha256 verified hostAssociation executableHashMaxBytes executableHashMaxNs"
	kind, prefix := "http-jvm-mode-clock-identity", "JVM_CLOCK"
	if initial {
		keys += " snapshot"
		kind, prefix = "http-jvm-initial-clock-identity", "JVM_INITIAL_CAPTURE"
	} else {
		keys += " before after status changedFields"
	}
	if !evOnly(value, keys) {
		return evIssue(prefix + "_FIELDS")
	}
	if !evidenceFields(value, evidenceObject{"schemaVersion": 1.0, "kind": kind, "verified": false, "hostAssociation": "unverified", "executableHashMaxBytes": float64(256 << 20), "executableHashMaxNs": "2000000000"}) ||
		(value["sourceOrigin"] != "linux-procfs" && value["sourceOrigin"] != "fixture") || (!initial && value["status"] != "observed" && value["status"] != "unknown") {
		return evIssue(prefix + "_KIND")
	}
	if wire, err := jsJSON(value); err != nil || len(wire) > 65536 {
		return evIssue("JVM_CLOCK_RAW_BUDGET")
	}
	return nil
}

func (j *jvmStudy) modeClock(probe evidenceObject) (bool, error) {
	if !evidenceFields(probe, evidenceObject{"schemaVersion": 1.0, "kind": "hugegraph-http-mode-probe"}) || !evSHA(probe["componentSha256"]) {
		return false, evIssue("JVM_CLOCK_MODE_RECEIPT")
	}
	c := asObject(probe["clockIdentity"])
	if err := jvmClockHeader(c, false); err != nil {
		return false, err
	}
	a, b := asObject(c["before"]), asObject(c["after"])
	observed := c["sourceOrigin"] == "linux-procfs"
	for i, p := range []evidenceObject{a, b} {
		valid, err := jvmSnapshot(p, asText(c["sourceOrigin"]), i == 0)
		if err != nil {
			return false, err
		}
		observed = observed && valid
	}
	if !reflect.DeepEqual(c["captureComponentSha256"], a["captureComponentSha256"]) {
		return false, evIssue("JVM_CLOCK_CAPTURE_COMPONENT_BINDING")
	}
	changes := jvmChanges(a, b)
	if !evSame(changes, c["changedFields"]) {
		return false, evIssue("JVM_CLOCK_CHANGED_FIELDS_REBUILD")
	}
	observed = observed && len(changes) == 0
	if (c["status"] == "observed") != observed {
		return false, evIssue("JVM_CLOCK_STATUS_REBUILD")
	}
	if !evInt(probe["startedMonotonicNs"], 0) || !evInt(probe["finishedMonotonicNs"], 0) {
		return false, evIssue("JVM_CLOCK_MODE_WINDOW")
	}
	ts, err := jvmTimes(a["startedMonotonicNs"], a["finishedMonotonicNs"], b["startedMonotonicNs"], b["finishedMonotonicNs"])
	if err != nil {
		return false, err
	}
	if ts[0].Cmp(big.NewInt(int64(evidenceNumber(probe, "startedMonotonicNs")))) < 0 || ts[1].Cmp(ts[2]) > 0 || ts[3].Cmp(big.NewInt(int64(evidenceNumber(probe, "finishedMonotonicNs")))) > 0 {
		return false, evIssue("JVM_CLOCK_MODE_WINDOW")
	}
	if !observed {
		return false, nil
	}
	for i, point := range []evidenceObject{a, b} {
		identity := asObject(probe[[]string{"identityBefore", "identityAfter"}[i]])
		p := asObject(point["jvm"])
		if !evidenceFields(identity, evidenceObject{"pid": p["pid"], "startTimeTicks": p["startTimeTicks"], "bootId": p["bootId"], "javaExecutable": evAt(p, "executable.path"), "javaExecutableSha256": evAt(j.launch, "jdk.javaSha256")}) ||
			!evidenceFields(asObject(j.launch["process"]), evidenceObject{"pid": p["pid"], "startTimeTicks": p["startTimeTicks"], "hostBootId": p["bootId"]}) {
			return false, evIssue("JVM_CLOCK_MODE_PROCESS_BINDING")
		}
		if evAt(point, "capture.bootId") != p["bootId"] {
			return false, evIssue("JVM_CLOCK_CAPTURE_BOOT_BINDING")
		}
	}
	return true, nil
}
