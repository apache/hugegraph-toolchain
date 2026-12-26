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
	"reflect"
	"slices"
	"strconv"
	"strings"
)

func initialJVMClock(value evidenceObject) (evidenceObject, error) {
	if value == nil {
		return nil, nil
	}
	if value["domain"] != "linux-clock-monotonic" || value["alignment"] != "unverified" {
		return nil, evIssue("JVM_INITIAL_CLOCK_KIND")
	}
	for _, k := range []string{"namespace", "timeForChildren", "offsets"} {
		x := asObject(value[k])
		if !evOnly(x, "available value reason") {
			return nil, evIssue("JVM_INITIAL_CLOCK_FIELDS")
		}
		if !evBool(x["available"]) {
			return nil, evIssue("JVM_INITIAL_CLOCK_AVAILABLE")
		}
		if x["available"] == false {
			return nil, nil
		}
		if x["reason"] != nil {
			return nil, evIssue("JVM_INITIAL_CLOCK_REASON")
		}
	}
	a, b := evAt(value, "namespace.value"), evAt(value, "timeForChildren.value")
	if !matchesString(evTimeNamespace, a) || !matchesString(evTimeNamespace, b) {
		return nil, evIssue("JVM_INITIAL_CLOCK_NAMESPACE")
	}
	offsets, err := evOffsets(evAt(value, "offsets.value"), "JVM_CLOCK_OFFSETS")
	if err != nil {
		return nil, err
	}
	return evidenceObject{"timeNamespace": a, "timeForChildrenNamespace": b, "timeOffsets": offsets}, nil
}
func sameJVMDomain(point, domain evidenceObject) bool {
	offsets, err := evOffsets(point["timeOffsetsRaw"], "JVM_CLOCK_OFFSETS")
	return err == nil && evidenceFields(domain, evidenceObject{"bootId": point["bootId"], "timeNamespace": point["timeNamespace"], "timeForChildrenNamespace": point["timeForChildrenNamespace"], "timeOffsets": offsets})
}

func validateJVMPoint(point, reference, domain, java evidenceObject) error {
	if point["captureComponentSha256"] != reference["captureComponentSha256"] {
		return evIssue("JVM_CLOCK_CAPTURE_COMPONENT_BINDING")
	}
	if !sameJVMDomain(asObject(point["jvm"]), domain) {
		return evIssue("JVM_CLOCK_DOMAIN_CHANGED")
	}
	if !sameJVMDomain(asObject(point["capture"]), domain) {
		return evIssue("JVM_CAPTURE_CLOCK_DOMAIN")
	}
	meta := asObject(evAt(point, "jvm.executable.metadata"))
	if !evidenceFields(meta, evidenceObject{"deviceMajor": java["deviceMajor"], "deviceMinor": java["deviceMinor"], "inode": java["inode"], "bytes": evString(java["bytes"])}) {
		return evIssue("JVM_CLOCK_JAVA_METADATA")
	}
	if !evidenceFields(asObject(evAt(point, "capture.clock")), evidenceObject{"implementation": "clock_gettime(CLOCK_MONOTONIC)", "monotonic": true, "adjustable": false}) {
		return evIssue("JVM_CLOCK_MONOTONIC_IMPLEMENTATION")
	}
	for _, field := range [][2]string{{"jvm.executable.metadata", "JVM_CLOCK_JAVA_METADATA_CHANGED"}, {"capture.executable.metadata", "JVM_CLOCK_PYTHON_METADATA_CHANGED"}, {"capture.python", "JVM_CLOCK_PYTHON_CHANGED"}} {
		if !reflect.DeepEqual(evAt(point, field[0]), evAt(reference, field[0])) {
			return evIssue(field[1])
		}
	}
	return nil
}

func (j *jvmStudy) initialCapture(domain evidenceObject, points []evidenceObject, stats []string) (bool, error) {
	c := asObject(j.runtime["captureIdentity"])
	if err := jvmClockHeader(c, true); err != nil {
		return false, err
	}
	point, ref := asObject(c["snapshot"]), points[0]
	complete, err := jvmSnapshot(point, asText(c["sourceOrigin"]), true)
	if err != nil {
		return false, err
	}
	if !reflect.DeepEqual(c["captureComponentSha256"], point["captureComponentSha256"]) {
		return false, evIssue("JVM_CLOCK_CAPTURE_COMPONENT_BINDING")
	}
	if !complete || len(jvmChanges(point, point)) != 0 {
		return false, nil
	}
	for _, role := range []string{"capture", "jvm"} {
		if !sameJVMDomain(asObject(point[role]), domain) {
			return false, evIssue("JVM_INITIAL_CAPTURE_DOMAIN")
		}
		if !reflect.DeepEqual(evAt(point[role], "executable.metadata"), evAt(ref[role], "executable.metadata")) {
			return false, evIssue("JVM_INITIAL_CAPTURE_EXECUTABLE")
		}
	}
	process := asObject(j.launch["process"])
	if !evidenceFields(asObject(point["jvm"]), evidenceObject{"pid": process["pid"], "startTimeTicks": process["startTimeTicks"], "startTimeTicksAfter": process["startTimeTicks"]}) || evAt(point, "jvm.executable.path") != evAt(j.runtime, "process.executablePath") {
		return false, evIssue("JVM_INITIAL_CAPTURE_PROCESS")
	}
	for _, p := range append(points, point) {
		stats = append(stats, evText(p, "jvm.statRaw"), evText(p, "jvm.statAfterRaw"))
	}
	for _, stat := range stats {
		i := strings.LastIndex(stat, ") ")
		if i < 0 {
			return false, evIssue("JVM_INITIAL_CAPTURE_PARENT")
		}
		fields := strings.Fields(stat[i+2:])
		if len(fields) < 2 || fields[1] != strconv.Itoa(int(evNumber(point, "capture.pid"))) {
			return false, evIssue("JVM_INITIAL_CAPTURE_PARENT")
		}
	}
	for _, field := range [][2]string{{"capture.python", "JVM_INITIAL_CAPTURE_PYTHON"}, {"capture.clock", "JVM_INITIAL_CAPTURE_CLOCK"}, {"capture.executable.sha256", "JVM_INITIAL_CAPTURE_EXECUTABLE"}, {"captureComponentSha256", "JVM_CLOCK_CAPTURE_COMPONENT_BINDING"}} {
		if !reflect.DeepEqual(evAt(point, field[0]), evAt(ref, field[0])) {
			return false, evIssue(field[1])
		}
	}
	ns, err := jvmTimes(j.runtime["observedBeforeMonotonicNs"], evAt(j.runtime, "clock.observedBeforeMonotonicNs"), point["startedMonotonicNs"], point["finishedMonotonicNs"], evAt(j.runtime, "clock.observedAfterMonotonicNs"), j.runtime["observedAfterMonotonicNs"])
	if err != nil {
		return false, err
	}
	for i := 1; i < len(ns); i++ {
		if ns[i-1].Cmp(ns[i]) > 0 {
			return false, evIssue("JVM_INITIAL_CLOCK_READ_WINDOW")
		}
	}
	return true, nil
}

func (j *jvmStudy) clockIdentity() (json.RawMessage, error) {
	pending := []string{"initial-capture-runtime-source", "initial-clock-read-window", "independent-container-runtime-binding", "jdk-binary-to-fixed-source-mapping", "loaded-libjvm-window-identity", "host-collector-domain-binding", "phase-attribution", "observer-overhead-calibration"}
	bindings := newGraphState()
	result := func(reason string, domain any) (json.RawMessage, error) {
		status, host := "unknown", "unverified"
		if reason == "" {
			status, host = "raw-consistent", "candidate"
		} else {
			pending = append(pending, reason)
		}
		return evRecord("schemaVersion kind rawStatus hostDomain verified performanceAccepted domain bindings pendingGates", 1, "http-jvm-clock-identity-verification", status, host, false, false, domain, bindings.wire(), pending), nil
	}
	expected := asObject(j.expected["clockExpected"])
	pre, post := asObject(evAt(expected, "modeProbes.pre")), asObject(evAt(expected, "modeProbes.post"))
	if !jsTruthy(pre["clockIdentity"]) || !jsTruthy(post["clockIdentity"]) {
		return result("mode-clock-receipts-unavailable", nil)
	}
	p, declared, jdk := asObject(j.runtime["process"]), asObject(j.launch["process"]), asObject(j.launch["jdk"])
	if !matchesString(uuidBoot, declared["hostBootId"]) || !withinInt(declared["pid"], 1, 4194304) || !evSHA(jdk["javaSha256"]) || !evSHA(jdk["libjvmSha256"]) ||
		!evidenceFields(j.runtime, evidenceObject{"schemaVersion": 1.0, "kind": "http-jvm-observation-runtime"}) ||
		!evidenceFields(p, evidenceObject{"pid": declared["pid"], "startTimeTicksBefore": declared["startTimeTicks"], "startTimeTicksAfter": declared["startTimeTicks"], "hostBootId": declared["hostBootId"]}) ||
		evAt(p, "java.sha256") != jdk["javaSha256"] || evAt(p, "libjvm.sha256") != jdk["libjvmSha256"] {
		return nil, evIssue("JVM_CLOCK_INITIAL_PROCESS")
	}
	times, err := jvmTimes(j.runtime["observedBeforeMonotonicNs"], j.runtime["observedAfterMonotonicNs"])
	if err != nil {
		return nil, err
	}
	if times[0].Cmp(times[1]) > 0 {
		return nil, evIssue("JVM_CLOCK_RECEIPT_ORDER")
	}
	var stats []string
	for _, key := range []string{"statBeforeBase64", "statAfterBase64"} {
		raw, err := jvmBase64(p[key], 65536)
		if err != nil {
			return nil, err
		}
		if err = jvmProcessStat(string(raw), declared["pid"], declared["startTimeTicks"]); err != nil {
			return nil, err
		}
		stats = append(stats, string(raw))
	}
	complete := true
	points := make([]evidenceObject, 0, 4)
	for _, probe := range []evidenceObject{pre, post} {
		ok, err := j.modeClock(probe)
		if err != nil {
			return nil, err
		}
		complete = complete && ok
		points = append(points, asObject(evAt(probe, "clockIdentity.before")), asObject(evAt(probe, "clockIdentity.after")))
	}
	if !complete {
		return result("mode-clock-observations-unavailable", nil)
	}
	domain, err := initialJVMClock(asObject(evAt(j.runtime, "clock.jvm")))
	if err != nil {
		return nil, err
	}
	capture, err := initialJVMClock(asObject(evAt(j.runtime, "clock.capture")))
	if err != nil {
		return nil, err
	}
	if domain == nil || capture == nil {
		return result("initial-clock-observations-unavailable", nil)
	}
	if !reflect.DeepEqual(domain, capture) {
		return nil, evIssue("JVM_INITIAL_CAPTURE_DOMAIN")
	}
	domain["bootId"] = declared["hostBootId"]
	t, err := jvmTimes(points[0]["startedMonotonicNs"], points[1]["finishedMonotonicNs"], points[2]["startedMonotonicNs"])
	if err != nil {
		return nil, err
	}
	if times[1].Cmp(t[0]) > 0 || t[1].Cmp(t[2]) > 0 {
		return nil, evIssue("JVM_CLOCK_RECEIPT_ORDER")
	}
	for i, probe := range []evidenceObject{pre, post} {
		for _, pt := range points[2*i : 2*i+2] {
			if err := validateJVMPoint(pt, points[0], domain, asObject(p["java"])); err != nil {
				return nil, err
			}
		}
		a := points[2*i]
		if evAt(a, "capture.executable.sha256") != evAt(points[0], "capture.executable.sha256") {
			return nil, evIssue("JVM_CLOCK_PYTHON_BINARY_CHANGED")
		}
		for _, entry := range []struct {
			key    string
			actual any
		}{
			{"modeProbeComponentSha256", probe["componentSha256"]}, {"captureComponentSha256", a["captureComponentSha256"]},
			{"containerPythonExecutableSha256", evAt(a, "capture.executable.sha256")}, {"containerPythonVersion", evAt(a, "capture.python.version")}, {"containerPythonImplementation", evAt(a, "capture.python.implementation")},
		} {
			if v, ok := expected[entry.key]; !ok {
				if !slices.Contains(pending, entry.key) {
					pending = append(pending, entry.key)
				}
				bindings.set(entry.key, "unknown")
			} else {
				if asText(v) == "" || v != entry.actual {
					return nil, evIssue("JVM_CLOCK_EXTERNAL_SOURCE")
				}
				bindings.set(entry.key, "matched-expectation")
			}
		}
	}
	if evHas(expected, "jdkMonotonicSource") {
		source := asObject(expected["jdkMonotonicSource"])
		if !evOnly(source, "kind fixedSourceRevision sourceDigests javaExecutableSha256 libjvmSha256 clockApi") {
			return nil, evIssue("JVM_CLOCK_JDK_SOURCE_FIELDS")
		}
		digests := asList(source["sourceDigests"])
		if !evidenceFields(source, evidenceObject{"kind": "http-jdk-monotonic-source-expectation", "fixedSourceRevision": "30ef840c3736270330fc0a26849c2456406facfe", "clockApi": "CLOCK_MONOTONIC", "javaExecutableSha256": jdk["javaSha256"], "libjvmSha256": jdk["libjvmSha256"]}) ||
			len(digests) == 0 || len(digests) > 8 || slices.ContainsFunc(digests, func(v any) bool { return !evSHA(v) }) {
			return nil, evIssue("JVM_CLOCK_JDK_SOURCE_EXPECTATION")
		}
		bindings.set("jdkMonotonicSource", "matched-expectation")
	} else {
		pending = append(pending, "jdk-monotonic-source-expectation")
	}
	if evHas(j.runtime, "captureIdentity") {
		ok, err := j.initialCapture(domain, points, stats)
		if err != nil {
			return nil, err
		}
		if !ok {
			return result("initial-capture-observations-unavailable", nil)
		}
		bindings.set("initialCapture", "raw-consistent")
		bindings.set("initialClockWindow", "bounded")
		pending = slices.DeleteFunc(pending, func(k string) bool { return k == "initial-clock-read-window" })
	}
	offsets := asObject(domain["timeOffsets"])
	for _, name := range []string{"monotonic", "boottime"} {
		offsets[name] = orderedObjectJSON(asObject(offsets[name]), "seconds nanoseconds")
	}
	domain["timeOffsets"] = orderedObjectJSON(offsets, "monotonic boottime")
	return result("", orderedObjectJSON(domain, "bootId timeNamespace timeForChildrenNamespace timeOffsets"))
}
