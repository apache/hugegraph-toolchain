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
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"reflect"
	"regexp"
	"strings"
)

func jvmTimes(values ...any) ([]*big.Int, error) {
	times, err := resourceTimes(values...)
	if err != nil {
		return nil, evIssue("JVM_INTEGER_PRECISION")
	}
	return times, nil
}

func jvmBase64(v any, cap int) ([]byte, error) {
	s, ok := v.(string)
	if !ok || len(s) > base64.StdEncoding.EncodedLen(cap) {
		return nil, evIssue("JVM_RAW_BASE64")
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(b) > cap || base64.StdEncoding.EncodeToString(b) != s {
		return nil, evIssue("JVM_RAW_BASE64")
	}
	return b, nil
}

func jvmArgv(plan evidenceObject, arg string) []string {
	jvm := asObject(evAt(plan, "settings.jvm"))
	cp := []string{}
	for _, file := range asList(plan["classpath"]) {
		cp = append(cp, "/opt/hugegraph/"+asText(file))
	}
	return []string{"/opt/jdk/bin/java", "-Xms" + evString(jvm["heapMinBytes"]), "-Xmx" + evString(jvm["heapMaxBytes"]),
		"-XX:MaxDirectMemorySize=" + evString(jvm["maxDirectMemoryBytes"]), "-XX:ActiveProcessorCount=" + evString(jvm["activeProcessorCount"]),
		"@/opt/hugegraph/bin/jvm-module.options", "-Djava.io.tmpdir=/tmp", "-Dlog4j.configurationFile=/control/conf/log4j2.xml", arg,
		"-Djava.security.properties=/control/conf/java-security.properties", "-cp", strings.Join(cp, ":"),
		"org.apache.hugegraph.bootstrap.HugeGraphServerBootstrap", "true", "/control/conf/gremlin-server.yaml", "/control/conf/rest-server.properties"}
}
func verifyJDKFile(file, expected evidenceObject) error {
	if expected["type"] != "file" || !evSHA(file["sha256"]) || !evidenceFields(file, evidenceObject{"sha256": expected["sha256"], "bytes": expected["bytes"]}) || !evInt(file["bytes"], 1) || !withinInt(file["deviceMajor"], 0, 0xffffffff) || !withinInt(file["deviceMinor"], 0, 0xffffffff) {
		return evIssue("JVM_JDK_MEMBER_IDENTITY")
	}
	n, err := jvmTimes(file["inode"])
	if err != nil {
		return err
	}
	if n[0].Sign() <= 0 {
		return evIssue("JVM_JDK_MEMBER_IDENTITY")
	}
	return nil
}

var libjvmMapping = regexp.MustCompile(`^([0-9a-f]+)-([0-9a-f]+)\s+([r-][w-][x-][ps])\s+([0-9a-f]+)\s+([0-9a-f]+):([0-9a-f]+)\s+([0-9]+)\s+(.+)$`)
var libjvmFile = regexp.MustCompile(`(?:^|/)libjvm\.so(?: \(deleted\))?$`)

func checkLoadedJVM(raw []byte, file evidenceObject) (int, error) {
	mappings, executable := 0, false
	for _, line := range strings.Split(strings.TrimRight(string(raw), " \t\r\n"), "\n") {
		if !libjvmFile.MatchString(line) {
			continue
		}
		match := libjvmMapping.FindStringSubmatch(line)
		if match == nil {
			return 0, evIssue("JVM_LOADED_LIBJVM_MAP")
		}
		hex := func(i int) *big.Int { n, _ := new(big.Int).SetString(match[i], 16); return n }
		inode, _ := new(big.Int).SetString(match[7], 10)
		if hex(1).Cmp(hex(2)) >= 0 || match[8] != "/opt/jdk/lib/server/libjvm.so" || hex(5).String() != evString(file["deviceMajor"]) || hex(6).String() != evString(file["deviceMinor"]) || inode.String() != asText(file["inode"]) {
			return 0, evIssue("JVM_LOADED_LIBJVM_MAP")
		}
		mappings++
		executable = executable || strings.Contains(match[3], "x")
	}
	if !executable {
		return 0, evIssue("JVM_LOADED_LIBJVM_MISSING")
	}
	return mappings, nil
}

func jvmProcessStat(raw string, pid, start any) error {
	end := strings.LastIndex(raw, ")")
	if !strings.HasPrefix(raw, evString(pid)+" (") || end < 0 {
		return evIssue("JVM_PROCESS_STAT")
	}
	tail := strings.Fields(raw[end+1:])
	if len(tail) < 20 || tail[0] == "Z" || tail[0] == "X" || tail[0] == "x" || tail[19] != start {
		return evIssue("JVM_PROCESS_STAT")
	}
	if !matchesString(nodeDecimal, start) {
		return evIssue("JVM_INTEGER_PRECISION")
	}
	return nil
}

type jvmStudy struct {
	runtime, launch, env, expected, capture, spec evidenceObject
	envSHA, parserSHA, launchSHA                  string
	launchWire                                    viewObject

	root, parsed, source evidenceRoot
	frozen               studyFiles
	input                map[string]presetFile
	identity             json.RawMessage
	pending              []string
}

func (j *jvmStudy) process() error {
	p, declared := asObject(j.runtime["process"]), asObject(j.launch["process"])
	if !evidenceFields(j.runtime, evidenceObject{"schemaVersion": 1.0, "kind": "http-jvm-observation-runtime", "planSha256": j.launch["planSha256"], "environmentPlanSha256": j.envSHA, "attemptId": j.env["attemptId"]}) {
		return evIssue("JVM_RUNTIME_BINDING")
	}
	if !evidenceFields(p, evidenceObject{"pid": declared["pid"], "startTimeTicksBefore": declared["startTimeTicks"], "startTimeTicksAfter": declared["startTimeTicks"], "hostBootId": declared["hostBootId"], "executablePath": "/opt/jdk/bin/java"}) {
		return evIssue("JVM_PROCESS_IDENTITY")
	}
	t, err := jvmTimes(j.runtime["observedBeforeMonotonicNs"], j.runtime["observedAfterMonotonicNs"])
	if err != nil {
		return err
	}
	if t[0].Cmp(t[1]) > 0 {
		return evIssue("JVM_RUNTIME_TIME")
	}
	cmd, err := jvmBase64(p["cmdlineBase64"], 131072)
	if err != nil {
		return err
	}
	if !bytes.HasSuffix(cmd, []byte{0}) {
		return evIssue("JVM_CMDLINE_TERMINATION")
	}
	if !evSame(strings.Split(string(cmd[:len(cmd)-1]), "\x00"), j.launch["argv"]) {
		return evIssue("JVM_ACTUAL_ARGV")
	}
	files := evAt(j.env, "sources.javaHome.files")
	for _, f := range [][2]string{{"java", "bin/java"}, {"libjvm", "lib/server/libjvm.so"}} {
		if err := verifyJDKFile(asObject(p[f[0]]), evFind(files, "path", f[1])); err != nil {
			return err
		}
	}
	if evAt(p, "java.sha256") != evAt(j.launch, "jdk.javaSha256") || evAt(p, "libjvm.sha256") != evAt(j.launch, "jdk.libjvmSha256") {
		return evIssue("JVM_LOADED_JDK_BINDING")
	}
	data, err := jvmBase64(p["mapsBase64"], 1<<20)
	if err != nil {
		return err
	}
	mappings, err := checkLoadedJVM(data, asObject(p["libjvm"]))
	if err != nil {
		return err
	}
	raw, external, boot := "unknown", "unknown", "unknown"
	if evHas(p, "statBeforeBase64") || evHas(p, "statAfterBase64") {
		for _, k := range []string{"statBeforeBase64", "statAfterBase64"} {
			stat, err := jvmBase64(p[k], 65536)
			if err != nil {
				return err
			}
			if err = jvmProcessStat(string(stat), p["pid"], declared["startTimeTicks"]); err != nil {
				return err
			}
		}
		raw = "passed"
	}
	if supplied := asObject(j.expected["processIdentity"]); supplied != nil {
		host := supplied["bootId"]
		if host == nil {
			host = supplied["hostBootId"]
		}
		if !reflect.DeepEqual(supplied["pid"], p["pid"]) || evString(supplied["startTimeTicks"]) != declared["startTimeTicks"] ||
			!reflect.DeepEqual(host, p["hostBootId"]) || evHas(supplied, "javaExecutableSha256") && supplied["javaExecutableSha256"] != evAt(p, "java.sha256") {
			return evIssue("JVM_EXTERNAL_PROCESS_IDENTITY")
		}
		external = "passed"
	}
	if host, ok := j.expected["hostBootId"]; ok {
		if !reflect.DeepEqual(host, p["hostBootId"]) {
			return evIssue("JVM_HOST_BOOT_IDENTITY")
		}
		boot = "passed"
	}
	j.pending = []string{"jvm-to-host-clock", "phase-attribution", "observer-overhead-calibration"}
	for _, r := range [][2]string{{"rawProcessIdentity", raw}, {"externalProcessIdentity", external}, {"hostBoot", boot}} {
		if r[1] == "unknown" {
			j.pending = append(j.pending, r[0])
		}
	}
	j.identity = evRecord("actualArgv loadedLibjvm rawProcessIdentity externalProcessIdentity hostBoot mappings process", "passed", "passed", raw, external, boot, mappings, j.launchWire["process"])
	return nil
}
