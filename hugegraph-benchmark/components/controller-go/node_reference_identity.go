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

import (
	"fmt"
	"math/big"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

func sanityFields(o map[string]any, names string, code directClockFault) error {
	if o == nil {
		return errProtocolCompatibility
	}
	keys := strings.Fields(names)
	if len(o) != len(keys) {
		return code
	}
	for _, k := range keys {
		if _, ok := o[k]; !ok {
			return code
		}
	}
	return nil
}
func sanityUint(value any) (*big.Int, error) {
	n, err := nodeNanos(value)
	if err != nil {
		return nil, directClockFault("SR_INTEGER_PRECISION")
	}
	return n, nil
}
func sanitySpec(s map[string]any) error {
	if err := sanityFields(s, "schemaVersion kind sourceOrigin startupMs exchangeMs finishMs wallMs maxFrameBytes maxRawBytes maxStderrBytes", "SR_SPEC_FIELDS"); err != nil {
		return err
	}
	if !evidenceFields(s, map[string]any{"schemaVersion": 1.0, "kind": "http-runner-sanity-spec"}) {
		return directClockFault("SR_SPEC_KIND")
	}
	if s["sourceOrigin"] != "fixture" && s["sourceOrigin"] != "linux-procfs" {
		return directClockFault("SR_SOURCE_ORIGIN")
	}
	for _, b := range []struct {
		k      string
		lo, hi float64
	}{{"startupMs", 100, 10000}, {"exchangeMs", 100, 10000}, {"finishMs", 50, 2000}, {"wallMs", 1000, 600000}, {"maxFrameBytes", 4096, 16384}, {"maxRawBytes", 16384, 262144}, {"maxStderrBytes", 0, 4096}} {
		if !withinInt(s[b.k], b.lo, b.hi) {
			return directClockFault("SR_SPEC_BUDGET")
		}
	}
	if evidenceNumber(s, "startupMs")+2*evidenceNumber(s, "exchangeMs")+evidenceNumber(s, "finishMs") > evidenceNumber(s, "wallMs") || 4*evidenceNumber(s, "maxFrameBytes") > evidenceNumber(s, "maxRawBytes") {
		return directClockFault("SR_SPEC_BUDGET")
	}
	return nil
}

func sanityBinding(b map[string]any) error {
	if err := sanityFields(b, "sessionId runIdentity profileDigest", "SR_BINDING_FIELDS"); err != nil {
		return err
	}
	if !matchesString(processNonce, b["sessionId"]) || !matchesString(digestPattern, b["profileDigest"]) {
		return directClockFault("SR_BINDING")
	}
	run := evidenceChild(b, "runIdentity")
	if err := sanityFields(run, "id caseId loadId repeat probePhase", "SR_BINDING"); err != nil {
		return err
	}
	for _, k := range []string{"id", "caseId", "loadId"} {
		if !matchesString(referenceParameterID, run[k]) {
			return directClockFault("SR_BINDING")
		}
	}
	phase := run["probePhase"]
	if !withinInt(run["repeat"], 0, 20) || (phase != nil && phase != "preflight" && phase != "postcheck") {
		return directClockFault("SR_BINDING")
	}
	return nil
}

var sanityNamespace = regexp.MustCompile(`^time:\[[0-9]{1,20}\]$`)

func sanityIdentity(i map[string]any, origin string) error {
	if i == nil {
		return errProtocolCompatibility
	}
	if i["sourceOrigin"] != origin || !withinInt(i["pid"], 1, 4194304) {
		return directClockFault("SR_PROCESS_IDENTITY")
	}
	if origin == "fixture" {
		for _, k := range []string{"bootId", "startTimeTicks", "timeNamespace", "timeForChildrenNamespace", "timeOffsets"} {
			if !evidenceNull(i, k) {
				return directClockFault("SR_FIXTURE_IDENTITY")
			}
		}
		return nil
	}
	if i["platform"] != "linux" || !matchesString(nodeBootID, i["bootId"]) {
		return directClockFault("SR_BOOT_IDENTITY")
	}
	if _, err := sanityUint(i["startTimeTicks"]); err != nil {
		return err
	}
	for _, k := range []string{"timeNamespace", "timeForChildrenNamespace"} {
		if !matchesString(sanityNamespace, i[k]) {
			return directClockFault("SR_TIME_NAMESPACE")
		}
	}
	raw, ok := i["timeOffsets"].(string)
	if !ok {
		return errProtocolCompatibility
	}
	if !validNodeTimeOffsets(raw) {
		return directClockFault("SR_TIME_OFFSETS")
	}
	if value, exists := i["statRaw"]; exists {
		raw, ok := value.(string)
		if !ok {
			return errProtocolCompatibility
		}
		if !validNodeStat(raw, int(evidenceNumber(i, "pid")), i["startTimeTicks"]) {
			return directClockFault("SR_RAW_PROCESS_IDENTITY")
		}
	}
	return nil
}
func validNodeTimeOffsets(raw string) bool {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != 2 {
		return false
	}
	for i, k := range []string{"monotonic", "boottime"} {
		v := strings.Fields(lines[i])
		if len(v) != 3 || v[0] != k || !nodeOffsetSec.MatchString(v[1]) || !nodeOffsetNano.MatchString(v[2]) {
			return false
		}
	}
	return true
}
func validNodeStat(raw string, pid int, ticks any) bool {
	i := min(len(raw), strings.LastIndex(raw, ")")+2)
	tail := strings.Fields(raw[i:])
	return strings.HasPrefix(raw, fmt.Sprintf("%d (", pid)) && len(tail) >= 20 && tail[0] != "Z" && tail[0] != "X" && tail[0] != "x" && tail[19] == ticks
}

func sanityAbsolute(value any) bool {
	path, ok := value.(string)
	return ok && (filepath.IsAbs(path) || runtime.GOOS == "windows" && strings.HasPrefix(path, "/"))
}
func sanityFile(file map[string]any, digest bool) error {
	if file == nil {
		return errProtocolCompatibility
	}
	m := evidenceChild(file, "metadata")
	if !sanityAbsolute(file["path"]) || m == nil || digest && !matchesString(digestPattern, file["sha256"]) {
		return directClockFault("SR_SOURCE_IDENTITY")
	}
	for _, k := range []string{"bytes", "device", "inode", "mtimeNs", "ctimeNs"} {
		if _, err := sanityUint(m[k]); err != nil {
			return err
		}
	}
	n, _ := sanityUint(m["bytes"])
	if n.Sign() <= 0 || !n.IsInt64() || n.Int64() > 256<<20 {
		return directClockFault("SR_SOURCE_IDENTITY")
	}
	return nil
}

var sanityNodeVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:[-+][\w.-]+)?$`)
var sanityUV = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][\w.-]+)?$`)
var sanityPython = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func sanityNodeIdentity(i map[string]any, origin string, component any) error {
	if err := sanityIdentity(i, origin); err != nil {
		return err
	}
	if err := sanityFields(i, "sourceOrigin platform pid processToken bootId startTimeTicks timeNamespace timeForChildrenNamespace timeOffsets runtime", "SR_NODE_IDENTITY_FIELDS"); err != nil {
		return err
	}
	if !referenceText(i["platform"], 0, 32) || !matchesString(processNonce, i["processToken"]) {
		return directClockFault("SR_NODE_PROCESS_TOKEN")
	}
	r := evidenceChild(i, "runtime")
	if r == nil {
		return directClockFault("SR_NODE_RUNTIME")
	}
	if err := sanityFields(r, "name version uv executable executableSha256 componentSha256", "SR_NODE_RUNTIME_FIELDS"); err != nil {
		return err
	}
	if r["name"] != "node" || !matchesString(sanityNodeVersion, r["version"]) || !matchesString(sanityUV, r["uv"]) || !sanityAbsolute(r["executable"]) || !referenceText(r["executable"], 1, 4096) || !matchesString(digestPattern, r["executableSha256"]) || !matchesString(digestPattern, r["componentSha256"]) {
		return directClockFault("SR_NODE_RUNTIME")
	}
	if r["componentSha256"] != component {
		return directClockFault("SR_ANCHOR_SOURCE_BINDING")
	}
	return nil
}
func sanityReferenceIdentity(i map[string]any, origin string) error {
	if err := sanityIdentity(i, origin); err != nil {
		return err
	}
	if err := sanityFields(i, "sourceOrigin platform pid parentPid bootId startTimeTicks timeNamespace timeForChildrenNamespace timeOffsets statRaw python clock", "SR_REFERENCE_IDENTITY_FIELDS"); err != nil {
		return err
	}
	if !withinInt(i["parentPid"], 1, 4194304) || !referenceText(i["platform"], 0, 32) {
		return directClockFault("SR_REFERENCE_PARENT")
	}
	py, c := evidenceChild(i, "python"), evidenceChild(i, "clock")
	if py == nil || c == nil {
		return directClockFault("SR_REFERENCE_RUNTIME")
	}
	if err := sanityFields(py, "version executable implementation", "SR_REFERENCE_RUNTIME_FIELDS"); err != nil {
		return err
	}
	if !referenceText(py["version"], 1, 4096) || !sanityAbsolute(py["executable"]) || !matchesString(sanityPython, py["implementation"]) {
		return directClockFault("SR_REFERENCE_RUNTIME")
	}
	if err := sanityFields(c, "api implementation monotonic adjustable resolutionSeconds", "SR_REFERENCE_CLOCK_FIELDS"); err != nil {
		return err
	}
	_, mono := c["monotonic"].(bool)
	_, adj := c["adjustable"].(bool)
	if c["api"] != "time.monotonic_ns" || !referenceText(c["implementation"], 1, 256) || !mono || !adj || !(evidenceNumber(c, "resolutionSeconds") > 0) {
		return directClockFault("SR_REFERENCE_CLOCK")
	}
	if origin == "fixture" {
		if !evidenceNull(i, "statRaw") {
			return directClockFault("SR_REFERENCE_STAT")
		}
	} else if raw, ok := i["statRaw"].(string); !ok || len(raw) > 4096 {
		return directClockFault("SR_REFERENCE_STAT")
	}
	return nil
}
