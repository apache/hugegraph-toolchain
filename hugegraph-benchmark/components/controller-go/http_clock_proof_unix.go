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
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// Verify only the bytes from clockProofFiles. Never treat a stored verdict as
// evidence of a live process, and never let this check approve performance.
const hostClockContract = "linux-go-monotonic-host-bracket-v1"

var uuidBoot = regexp.MustCompile(`^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
var probePython = regexp.MustCompile(`^3\.[0-9]+\.[0-9]+$`)
var hostNamespace = regexp.MustCompile(`^(pid|mnt|time|cgroup):\[[0-9]+\]$`)

func equalTimeOffsets(raw any) error {
	s, ok := raw.(string)
	if !ok || len(s) > 256 {
		return clockFault("missing time namespace offsets")
	}
	rows := strings.Split(strings.TrimSpace(s), "\n")
	if len(rows) != 2 || strings.Join(strings.Fields(rows[0]), " ") != "monotonic 0 0" || strings.Join(strings.Fields(rows[1]), " ") != "boottime 0 0" {
		return clockFault("nonzero or malformed time namespace offsets")
	}
	return nil
}

func verifyHostPID(host, process evidenceObject, pid any) error {
	ids := asList(host["namespacePids"])
	if !withinInt(host["hostPid"], 1, maxJSSafeInteger) || len(ids) == 0 || ids[0] != host["hostPid"] || !withinInt(pid, 1, maxJSSafeInteger) || ids[len(ids)-1] != pid {
		return clockFault("host/container PID mapping missing")
	}
	if !matchesString(clockTicks, host["startTicks"]) || host["startTicks"] != process["startTicks"] {
		return clockFault("process start differs")
	}
	if !matchesString(uuidBoot, host["bootId"]) || host["bootId"] != process["bootId"] {
		return clockFault("boot identity differs")
	}
	for _, ns := range []string{"pid", "mnt", "time", "time_for_children", "cgroup"} {
		key := ns + "Namespace"
		label, _, _ := strings.Cut(ns, "_")
		v := asText(host[key])
		if !hostNamespace.MatchString(v) || !strings.HasPrefix(v, label+":") {
			return clockFault("host namespace missing")
		}
		if process[key] != v {
			return clockFault("container/host namespace differs")
		}
	}
	if err := equalTimeOffsets(host["timeOffsets"]); err != nil {
		return err
	}
	return equalTimeOffsets(process["timeOffsets"])
}

func includesString(a any, values ...string) bool {
	for _, v := range asList(a) {
		for _, match := range values {
			if v == match {
				return true
			}
		}
	}
	return false
}

func verifyClockContainer(p, info evidenceObject, live bool) error {
	if info["Id"] != p["containerId"] || info["Image"] != p["imageId"] {
		return clockFault("container/image identity differs")
	}
	h, c, state := evidenceChild(info, "HostConfig"), evidenceChild(info, "Config"), evidenceChild(info, "State")
	if evidenceChild(c, "Labels")["org.apache.hugegraph.hgbench.goClock"] != p["owner"] {
		return clockFault("container ownership differs")
	}
	if !evidenceFields(h, evidenceObject{"ReadonlyRootfs": true, "NetworkMode": "none", "NanoCpus": 2000000000.0, "Memory": 268435456.0, "MemorySwap": 268435456.0, "PidsLimit": 64.0}) || evidenceChild(h, "LogConfig")["Type"] != "none" || h["Init"] == true {
		return clockFault("container limits differ")
	}
	if c["User"] != "1000:1000" || c["OpenStdin"] != true || c["Tty"] != false || info["Path"] != "/hgbench-http-go" {
		return clockFault("container process differs")
	}
	if !reflect.DeepEqual(info["Args"], []any{"clock-probe"}) {
		return clockFault("container command differs")
	}
	caps, ok := h["CapAdd"].([]any)
	if !includesString(h["CapDrop"], "ALL") || h["CapAdd"] != nil && (!ok || len(caps) != 0) || h["Privileged"] != false || !includesString(h["SecurityOpt"], "no-new-privileges", "no-new-privileges:true") {
		return clockFault("container isolation differs")
	}
	mounts := asList(info["Mounts"])
	if len(mounts) != 1 || !evidenceFields(asObject(mounts[0]), evidenceObject{"Type": "bind", "Destination": "/hgbench-http-go", "RW": false}) {
		return clockFault("binary mount differs")
	}
	for _, expected := range []string{"GODEBUG=", "GOGC=100", "GOMEMLIMIT=off", "GOMAXPROCS=2"} {
		key, _, _ := strings.Cut(expected, "=")
		matches := 0
		for _, v := range asList(c["Env"]) {
			if strings.HasPrefix(asText(v), key+"=") {
				if v != expected {
					return clockFault("Go runtime environment differs")
				}
				matches++
			}
		}
		if matches != 1 {
			return clockFault("Go runtime environment differs")
		}
	}
	var pid any = 0.0
	if live {
		pid = evidenceChild(p, "processBefore")["hostPid"]
	}
	if state["Running"] != live || state["Pid"] != pid {
		return clockFault("container lifecycle differs")
	}
	if !live && (state["ExitCode"] != 0.0 || state["OOMKilled"] != false) {
		return clockFault("probe container failed")
	}
	return nil
}

func clockFrame(raw any) (evidenceObject, error) {
	s := asText(raw)
	if len(s) > 65536 || !strings.HasSuffix(s, "\n") || strings.Count(s, "\n") != 1 {
		return nil, clockFault("invalid exchange framing")
	}
	var v evidenceObject
	if json.Unmarshal([]byte(s), &v) != nil {
		return nil, clockFault("invalid exchange framing")
	}
	return v, nil
}

func clockNs(v any) (uint64, error) {
	if !matchesString(monotonicNS, v) {
		return 0, clockFault("invalid integer clock")
	}
	return strconv.ParseUint(asText(v), 10, 64)
}

type hostBracket struct {
	goClockBracket
	prior            uint64
	maxRTT, maxWidth uint64
}

func (b *hostBracket) boundary(row evidenceObject) (uint64, uint64, error) {
	if !(evidenceNumber(row, "sinceOriginMs") >= 0) || jsTruthy(row["error"]) {
		return 0, 0, clockFault("invalid Go boundary")
	}
	before, err := clockNs(row["beforeNs"])
	if err != nil {
		return 0, 0, err
	}
	after, err := clockNs(row["afterNs"])
	if err != nil {
		return 0, 0, err
	}
	if before < b.prior || after < before || after-before > 1000000 {
		return 0, 0, clockFault("boundary ordering/width differs")
	}
	b.prior = after
	// The host protocol orders the raw intervals. Intersect the translated
	// origin bounds with the exact integer arithmetic used for run evidence.
	b.previous = 0
	if b.observe(row) != "" {
		return 0, 0, clockFault("Go elapsed/raw monotonic mismatch")
	}
	return before, after, nil
}

func verifyClockExchanges(p, c evidenceObject) (hostBracket, error) {
	var hostEnd uint64
	var b hostBracket
	b.linux = true
	items := asList(p["exchanges"])
	if len(items) != 5 {
		return b, clockFault("exchange count differs")
	}
	origin := evidenceChild(c, "origin")
	if origin["sinceOriginMs"] != 0.0 {
		return b, clockFault("clock origin differs")
	}
	if _, _, err := b.boundary(origin); err != nil {
		return b, err
	}
	seen := map[string]bool{}
	for i, v := range items {
		e := asObject(v)
		r, err := clockFrame(e["requestRaw"])
		if err != nil {
			return b, err
		}
		s, err := clockFrame(e["responseRaw"])
		if err != nil {
			return b, err
		}
		request, response := "sample", "http-go-clock-sample"
		if i == 4 {
			request, response = "finish", "http-go-clock-finished"
		}
		nonce := asText(r["nonce"])
		if r["schemaVersion"] != 1.0 || r["sequence"] != float64(i) || r["kind"] != request || !processNonce.MatchString(nonce) || seen[nonce] {
			return b, clockFault("request nonce/sequence differs")
		}
		seen[nonce] = true
		if s["schemaVersion"] != 1.0 || s["sequence"] != float64(i) || s["kind"] != response || s["engine"] != "go-http-v1" || s["nonce"] != nonce {
			return b, clockFault("response nonce/sequence differs")
		}
		start, err := clockNs(e["hostBeforeNs"])
		if err != nil {
			return b, err
		}
		end, err := clockNs(e["hostAfterNs"])
		if err != nil {
			return b, err
		}
		lo, hi, err := b.boundary(evidenceChild(s, "boundary"))
		if err != nil {
			return b, err
		}
		if start < hostEnd || start > lo || hi > end || end-start > 100000000 {
			return b, clockFault("independent host exchange bracket differs")
		}
		hostEnd = end
		b.maxRTT = max(b.maxRTT, end-start)
		b.maxWidth = max(b.maxWidth, hi-lo)
		if i == 4 && !reflect.DeepEqual(s["processIdentityAfter"], c["process"]) {
			return b, clockFault("Go process identity changed")
		}
	}
	return b, nil
}

func clockSpec(spec evidenceObject) evidenceObject {
	return evidenceObject{"sha256": spec["sha256"], "sourceSha256": spec["sourceSha256"], "goVersion": spec["goVersion"], "goos": spec["goos"], "goarch": spec["goarch"]}
}

func verifyHostProof(input map[string]any, expected evidenceObject) (evidenceObject, error) {
	var p evidenceObject
	raw, _ := input["proofBytes"].([]byte)
	if json.Unmarshal(raw, &p) != nil || p["sourceSha256"] != input["source"] || input["producer"] != input["source"] {
		return nil, clockFault("producer implementation differs")
	}
	if !evidenceFields(p, evidenceObject{"schemaVersion": 1.0, "kind": "http-go-host-clock-proof", "contract": hostClockContract, "error": nil, "performanceAccepted": false}) {
		return nil, clockFault("proof protocol/failure differs")
	}
	id, ok := strings.CutPrefix(asText(p["imageId"]), "sha256:")
	if !ok || !digestPattern.MatchString(id) || !matchesString(digestPattern, p["binarySha256"]) || !matchesString(processNonce, p["owner"]) || !matchesString(digestPattern, p["containerId"]) {
		return nil, clockFault("proof identity malformed")
	}
	ready, err := clockFrame(p["readyRaw"])
	if err != nil {
		return nil, err
	}
	if !evidenceFields(ready, evidenceObject{"schemaVersion": 1.0, "kind": "http-go-clock-ready", "engine": "go-http-v1"}) {
		return nil, clockFault("ready protocol differs")
	}
	c, binary := evidenceChild(ready, "clock"), evidenceChild(ready, "binary")
	spec := evidenceObject{"sha256": p["binarySha256"], "sourceSha256": binary["sourceSha256"], "goVersion": "go1.27.3", "goos": "linux", "goarch": binary["goarch"]}
	match := spec
	if expected != nil {
		match = clockSpec(expected)
	}
	if issue := validateObservedGoBinary(binary, match); issue != "" {
		return nil, errors.New("Error: HTTP_GO: " + issue)
	}
	if !reflect.DeepEqual(spec, match) {
		return nil, clockFault("expected executor differs")
	}
	if !evidenceFields(c, evidenceObject{"contract": "go-monotonic-bracket-v1", "goos": "linux", "goVersion": binary["goVersion"], "goarch": binary["goarch"], "pid": 1.0, "externalCorrelationAccepted": false}) {
		return nil, clockFault("Go clock identity differs")
	}
	before, process, host := evidenceChild(p, "processBefore"), evidenceChild(c, "process"), evidenceChild(p, "host")
	if err = verifyHostPID(before, process, c["pid"]); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(before, p["processAfter"]) {
		return nil, clockFault("live process changed during exchanges")
	}
	if before["executableSha256"] != p["binarySha256"] {
		return nil, clockFault("live executable SHA differs")
	}
	if host["bootId"] != process["bootId"] || host["timeNamespace"] != process["timeNamespace"] {
		return nil, clockFault("host clock domain differs")
	}
	if err = equalTimeOffsets(host["timeOffsets"]); err != nil {
		return nil, err
	}
	clock := evidenceChild(host, "clock")
	resolution := evidenceNumber(clock, "resolution")
	if !matchesString(digestPattern, host["executableSha256"]) || !matchesString(probePython, host["pythonVersion"]) || !evidenceFields(clock, evidenceObject{
		"implementation": "clock_gettime(CLOCK_MONOTONIC)", "monotonic": true, "adjustable": false, "sampleFunction": "time.clock_gettime_ns(time.CLOCK_MONOTONIC)",
	}) || !(resolution > 0 && resolution <= .001) {
		return nil, clockFault("host monotonic clock metadata differs")
	}
	for _, key := range []string{"containerBefore", "containerAfterExchanges", "containerTerminal"} {
		if err = verifyClockContainer(p, evidenceChild(p, key), key != "containerTerminal"); err != nil {
			return nil, err
		}
	}
	if p["exitCode"] != 0.0 || p["trailingOutputBytes"] != 0.0 || !evidenceFields(evidenceChild(p, "cleanup"), evidenceObject{"removed": true, "absent": true}) {
		return nil, clockFault("probe exit/cleanup incomplete")
	}
	b, err := verifyClockExchanges(p, c)
	if err != nil {
		return nil, err
	}
	digest, err := comparisonDigest(raw)
	if err != nil {
		return nil, err
	}
	return evidenceObject{
		"schemaVersion": 1, "kind": "http-go-host-clock-verification", "contract": hostClockContract, "binary": spec,
		"imageId": p["imageId"], "hostBootId": host["bootId"], "timeNamespace": host["timeNamespace"],
		"originIntervalNs": map[string]string{"lower": b.lower.String(), "upper": b.upper.String()},
		"maxRoundTripNs":   fmt.Sprint(b.maxRTT), "maxBoundaryWidthNs": fmt.Sprint(b.maxWidth),
		"scope":                                 "Probe process and its frozen clock implementation only; each measurement process still needs live host identity evidence",
		"measurementProcessAssociationAccepted": false, "performanceAccepted": false,
		"hostSnapshotSourceSha256": p["sourceSha256"], "hostPythonExecutableSha256": host["executableSha256"],
		"rawLockSha256": input["lockSha256"], "proofDigest": digest,
	}, nil
}
