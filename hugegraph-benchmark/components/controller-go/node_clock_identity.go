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
	"reflect"
	"regexp"
	"strings"
)

var (
	nodeBootID      = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
	nodeNamespace   = regexp.MustCompile(`^([a-z_]+):\[[0-9]+\]$`)
	nodeOffsetSec   = regexp.MustCompile(`^-?[0-9]{1,12}$`)
	nodeOffsetNano  = regexp.MustCompile(`^[0-9]{1,9}$`)
	nodeStatusPID   = regexp.MustCompile(`(?m)^Pid:\s+([0-9]+)$`)
	nodeStatusChain = regexp.MustCompile(`(?m)^NSpid:\s+([0-9\t ]+)$`)
	nodeVersion     = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+`)
)

func nodeSnapshot(s map[string]any) error {
	const identity = directClockFault("DIRECT_CLOCK_PROCESS_IDENTITY")
	pid := evidenceNumber(s, "pid")
	reasons, ok := s["reasons"].([]any)
	if !withinInt(pid, 1, 4194304) || !matchesString(processNonce, s["processToken"]) || (s["availability"] != "available" && s["availability"] != "unavailable") || !ok {
		return identity
	}
	nonLinux := false
	for _, reason := range reasons {
		if !referenceText(reason, 0, 128) {
			return identity
		}
		nonLinux = nonLinux || reason == "platform-not-linux"
	}
	ns := evidenceChild(s, "namespaces")
	if s["platform"] != "linux" {
		const platform = directClockFault("DIRECT_CLOCK_PLATFORM_IDENTITY")
		if s["availability"] != "unavailable" || !nonLinux {
			return platform
		}
		for _, key := range []string{"bootId", "startTimeTicks", "statRaw", "statusRaw", "timeOffsets"} {
			if !evidenceNull(s, key) {
				return platform
			}
		}
		if ns == nil {
			return errProtocolCompatibility
		}
		for _, v := range ns {
			if v != nil {
				return platform
			}
		}
		return nil
	}
	if !evidenceNull(s, "statRaw") {
		raw, ok := s["statRaw"].(string)
		if !ok {
			return errProtocolCompatibility
		}
		if len(raw) > 16384 || !validNodeStat(raw, int(pid), s["startTimeTicks"]) {
			return directClockFault("DIRECT_CLOCK_PROC_STAT")
		}
		if _, err := nodeClockInteger(s["startTimeTicks"], "startTimeTicks", "/proc/self/stat"); err != nil {
			return err
		}
	}
	if !evidenceNull(s, "statusRaw") {
		raw, ok := s["statusRaw"].(string)
		if !ok {
			return errProtocolCompatibility
		}
		if len(raw) > 16384 {
			return directClockFault("DIRECT_CLOCK_PROC_BUDGET")
		}
		match := nodeStatusPID.FindStringSubmatch(raw)
		if len(match) != 2 || strings.TrimLeft(match[1], "0") != fmt.Sprint(int(pid)) {
			return directClockFault("DIRECT_CLOCK_PROC_STATUS")
		}
		if chain := nodeStatusChain.FindStringSubmatch(raw); chain != nil {
			parts := strings.Fields(chain[1])
			if len(parts) == 0 {
				_, err := nodeClockInteger("", "NSpid", "/proc/self/status")
				return err
			}
			valid := true
			for _, v := range parts {
				n, err := nodeClockInteger(v, "NSpid", "/proc/self/status")
				if err != nil {
					return err
				}
				valid = valid && n.Sign() > 0 && n.IsInt64() && n.Int64() <= 4194304
			}
			if !valid || parts[len(parts)-1] != fmt.Sprint(int(pid)) {
				return directClockFault("DIRECT_CLOCK_PROC_STATUS")
			}
		}
	}
	if !evidenceNull(s, "bootId") && !matchesString(nodeBootID, s["bootId"]) {
		return directClockFault("DIRECT_CLOCK_BOOT_IDENTITY")
	}
	if ns == nil {
		return errProtocolCompatibility
	}
	for key, v := range ns {
		if v == nil {
			continue
		}
		if key == "time_for_children" {
			key = "time"
		}
		if strings.Trim(key, "abcdefghijklmnopqrstuvwxyz_") != "" {
			return errProtocolCompatibility
		}
		value, ok := v.(string)
		if !ok {
			return errProtocolCompatibility
		}
		m := nodeNamespace.FindStringSubmatch(value)
		if len(m) != 2 || m[1] != key {
			return directClockFault("DIRECT_CLOCK_NAMESPACE")
		}
	}
	if !evidenceNull(s, "timeOffsets") {
		raw, ok := s["timeOffsets"].(string)
		if !ok {
			return errProtocolCompatibility
		}
		if len(raw) > 256 || !validNodeTimeOffsets(raw) {
			return directClockFault("DIRECT_CLOCK_TIME_OFFSETS")
		}
	}
	if s["availability"] == "available" {
		if len(reasons) > 0 {
			return identity
		}
		for _, k := range []string{"statRaw", "statusRaw", "bootId", "startTimeTicks", "timeOffsets"} {
			if evidenceNull(s, k) {
				return identity
			}
		}
		for _, v := range ns {
			if v == nil {
				return identity
			}
		}
	} else if len(reasons) == 0 {
		return identity
	}
	return nil
}

func nodeClockRuntime(r map[string]any) error {
	const invalid = directClockFault("DIRECT_CLOCK_RUNTIME_IDENTITY")
	if !matchesString(nodeVersion, r["node"]) || !referenceText(r["uv"], 0, 64) || !matchesString(digestPattern, r["execArgvSha256"]) {
		return invalid
	}
	env := evidenceChild(r, "injectionEnvironmentPresent")
	if env == nil {
		return errProtocolCompatibility
	}
	if len(env) != 4 {
		return invalid
	}
	for _, k := range []string{"LD_PRELOAD", "LD_AUDIT", "LD_LIBRARY_PATH", "NODE_OPTIONS"} {
		if _, ok := env[k].(bool); !ok {
			return invalid
		}
	}
	if evidenceNull(r, "files") {
		if !referenceText(r["unavailable"], 0, 128) {
			return invalid
		}
		return nil
	}
	files := evidenceChild(r, "files")
	if !evidenceNull(r, "unavailable") || evidenceChild(files, "executable") == nil || evidenceChild(files, "component") == nil {
		return invalid
	}
	for _, kind := range []string{"executable", "component"} {
		f := evidenceChild(files, kind)
		path, ok := f["path"].(string)
		if !ok || !strings.HasPrefix(path, "/") || !referenceText(path, 1, 4096) || !withinInt(f["bytes"], 1, 256<<20) || !matchesString(digestPattern, f["sha256"]) {
			return invalid
		}
		for _, k := range []string{"device", "inode", "mtimeNs", "ctimeNs"} {
			if _, err := nodeClockInteger(f[k], "runtime.files."+kind+"."+k, "fs.fstat"); err != nil {
				return err
			}
		}
	}
	path, _ := evidenceChild(files, "executable")["reportedPath"].(string)
	if !strings.HasPrefix(path, "/") {
		return invalid
	}
	return nil
}

func nodeContractCandidate(r, identity map[string]any) any {
	if !evidenceFields(r, map[string]any{"node": "v22.14.0", "uv": "1.49.2", "platform": "linux", "arch": "x64", "nodeSharedLibuv": false}) || identity["availability"] != "available" {
		return nil
	}
	if !evidenceFields(evidenceChild(evidenceChild(r, "files"), "executable"), map[string]any{"sha256": "1abce2374a485bddae3c27b17a3e3143e2780232026e627c4fe74ddde3f380a1", "bytes": 120177224.0}) {
		return nil
	}
	for _, v := range evidenceChild(r, "injectionEnvironmentPresent") {
		if jsTruthy(v) {
			return nil
		}
	}
	return "linux-node22.14-cpython-monotonic-v1"
}

func sameClockField(a, b map[string]any, k string) bool {
	av, ap := a[k]
	bv, bp := b[k]
	return ap == bp && reflect.DeepEqual(av, bv)
}
