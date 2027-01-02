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
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var jvmParsedMembers = []string{"capture.json", "events.ndjson", "launch.json", "manifest.json", "plan.json", "plan.lock.json", "server.log", "spec.json", "summary.json", "windows.ndjson"}

func jvmUnavailable(enabled bool, reason string) json.RawMessage {
	return evRecord("schemaVersion kind enabled status evidenceIntegrity parserRecomputed identity gc jit issues pendingGates clockAlignment phaseAttribution performanceAccepted",
		1, "http-jvm-evidence-verification", enabled, "unavailable", "unavailable", false, nil, nil, nil, []string{reason}, []string{reason, "jvm-to-host-clock", "phase-attribution", "observer-overhead-calibration"}, "unverified", "unavailable", false)
}

func (j *jvmStudy) verify() (json.RawMessage, error) {
	if !evHas(asObject(j.expected["settings"]), "jvmObservation") {
		return jvmUnavailable(false, "jvm-observation-not-enabled"), nil
	}
	result, err := j.validate()
	if errors.Is(err, os.ErrNotExist) {
		return jvmUnavailable(true, "missing-jvm-evidence"), nil
	}
	return result, err
}
func (j *jvmStudy) validate() (json.RawMessage, error) {
	for _, dir := range []*evidenceRoot{&j.root, &j.parsed, &j.source} {
		path, err := filepath.EvalSymlinks(dir.root)
		if err != nil {
			return nil, err
		}
		dir.root = path
	}
	if err := j.plan(); err != nil {
		return nil, err
	}
	if err := j.launchRecords(); err != nil {
		return nil, err
	}
	if err := j.process(); err != nil {
		return nil, err
	}
	if err := j.serverLog(); err != nil {
		return nil, err
	}
	if err := j.inventory(); err != nil {
		return nil, err
	}
	summary, err := j.replay()
	if err != nil {
		return nil, err
	}
	return j.result(summary)
}

func (dir evidenceRoot) jvmFile(name string, cap int64) (presetFile, error) {
	path := filepath.Join(dir.root, name)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return presetFile{}, err
	}
	if !strings.HasPrefix(real, dir.root+"/") {
		return presetFile{}, evIssue("JVM_MEMBER_CONTAINMENT")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return presetFile{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > cap {
		return presetFile{}, evIssue("JVM_MEMBER_BUDGET")
	}
	digest, err := dir.checkFile(name, info.Size())
	if err != nil {
		return presetFile{}, err
	}
	return presetFile{name, int(info.Size()), digest}, nil
}

func (dir evidenceRoot) jvmBytes(name string, cap int64) ([]byte, error) {
	path := filepath.Join(dir.root, name)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(real, dir.root+"/") {
		return nil, evIssue("JVM_MEMBER_CONTAINMENT")
	}
	data, err := dir.bytes(name, cap)
	switch evCode(err, "") {
	case "EVIDENCE_FILE_BUDGET":
		return nil, evIssue("JVM_MEMBER_BUDGET")
	case "EVIDENCE_CHANGED":
		return nil, evIssue("JVM_MEMBER_CHANGED")
	}
	return data, err
}
func (dir evidenceRoot) jvmDocument(name string, cap int64) (evidenceObject, []byte, error) {
	raw, err := dir.jvmBytes(name, cap)
	if err != nil {
		return nil, nil, err
	}
	obj := evDecode(raw)
	if !utf8.Valid(raw) || obj == nil {
		return nil, nil, errors.New("invalid JVM evidence JSON")
	}
	return obj, raw, nil
}

func (j *jvmStudy) copyLog(root string) error {
	src, err := openEvidenceInput(filepath.Join(j.root.root, "work/server.log"))
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.OpenFile(filepath.Join(root, "server.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cap := int64(evidenceNumber(j.spec, "maxRawBytes"))
	n, err := io.Copy(out, io.LimitReader(cancellableFileReader{j.root.ctx, src}, cap+1))
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if n > cap {
		return evIssue("JVM_REPLAY_INPUT_CHANGED")
	}
	return closeErr
}

func (j *jvmStudy) plan() error {
	env, raw, err := j.root.jvmDocument("plan.json", 16<<20)
	if err != nil {
		return err
	}
	lock, _, err := j.root.jvmDocument("plan.lock.json", 4<<20)
	if err != nil {
		return err
	}
	j.env, j.envSHA = env, evidenceSHA(raw)
	if !evidenceFields(env, evidenceObject{"schemaVersion": 1.0, "kind": "hugegraph-http-environment-plan"}) || !matchesString(studyID, env["attemptId"]) || !evidenceFields(lock, evidenceObject{"planSha256": j.envSHA, "attemptId": env["attemptId"]}) ||
		evHas(j.expected, "environmentPlanSha256") && j.expected["environmentPlanSha256"] != j.envSHA {
		return evIssue("JVM_ENVIRONMENT_PLAN")
	}
	actual, expect := maps.Clone(asObject(env["settings"])), maps.Clone(asObject(j.expected["settings"]))
	delete(actual, "mode")
	delete(expect, "mode")
	if !reflect.DeepEqual(actual, expect) {
		return evIssue("JVM_DECLARED_SETTINGS")
	}
	if evAt(env, "jvmObservation.planDirectory") != "jvm-observation" {
		return evIssue("JVM_OBSERVATION_PLAN")
	}
	j.frozen = studyFiles{}
	for _, name := range []string{"jvm-observation.py", "jvm-observation/spec.json", "jvm-observation/plan.json", "jvm-observation/plan.lock.json"} {
		data, err := j.root.jvmBytes(name, 1<<20)
		if err != nil {
			return err
		}
		var entry evidenceObject
		for _, f := range asList(env["controlFiles"]) {
			if evText(f, "path") == name {
				if entry != nil {
					return evIssue("JVM_CONTROL_INVENTORY")
				}
				entry = asObject(f)
			}
		}
		if entry == nil {
			return evIssue("JVM_CONTROL_INVENTORY")
		}
		if !evSame(lockedFile(name, data), entry) {
			return evIssue("JVM_CONTROL_DIGEST")
		}
		if name != "jvm-observation.py" {
			j.frozen["plan/"+filepath.Base(name)] = data
		} else {
			j.parserSHA = evidenceSHA(data)
		}
	}
	trusted, err := j.source.jvmBytes("jvm-observation.py", 1<<20)
	if err != nil {
		return err
	}
	if evidenceSHA(trusted) != j.parserSHA {
		return evIssue("JVM_PARSER_IMPLEMENTATION")
	}
	j.frozen["parser.py"] = trusted
	obs := evDecode(j.frozen["plan/plan.json"])
	j.spec = evDecode(j.frozen["plan/spec.json"])
	if !evidenceFields(obs, evidenceObject{"componentSha256": j.parserSHA, "clockAlignment": "unverified", "performanceAccepted": false}) || evAt(env, "jvmObservation.planSha256") != evidenceSHA(j.frozen["plan/plan.json"]) {
		return evIssue("JVM_PARSER_PLAN_IDENTITY")
	}
	if !reflect.DeepEqual(j.spec, expect["jvmObservation"]) {
		return evIssue("JVM_SPEC_DIFFER")
	}
	if !withinInt(j.spec["maxRawBytes"], 4096, 256<<20) || !withinInt(evAt(j.spec, "parser.maxOutputBytes"), evidenceNumber(j.spec, "maxRawBytes")+2*(1<<20), 512<<20) || !withinInt(evAt(j.spec, "parser.timeoutMs"), 100, 300000) {
		return evIssue("JVM_PARSER_BUDGET")
	}
	return nil
}

func (j *jvmStudy) launchRecords() error {
	var err error
	j.launch, j.frozen["launch.json"], err = j.root.jvmDocument("work/jvm-launch.json", 256<<10)
	if err != nil {
		return err
	}
	j.launchWire = evView(j.frozen["launch.json"])
	j.launchSHA = evidenceSHA(j.frozen["launch.json"])
	j.capture, j.frozen["capture.json"], err = j.root.jvmDocument("work/jvm-capture.json", 65536)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(j.launch["jdk"], evAt(j.env, "jvmObservation.jdk")) {
		return evIssue("JVM_LAUNCH_JDK")
	}
	args := asList(evDecode(j.frozen["plan/plan.json"])["javaArguments"])
	if len(args) == 0 || !evSame(j.launch["argv"], jvmArgv(j.env, asText(args[0]))) {
		return evIssue("JVM_PLANNED_ARGV")
	}
	if j.launch["planSha256"] != evAt(j.env, "jvmObservation.planSha256") || j.capture["planSha256"] != j.launch["planSha256"] || j.capture["launchSha256"] != j.launchSHA {
		return evIssue("JVM_CAPTURE_BINDING")
	}
	j.runtime, _, err = j.root.jvmDocument("work/jvm-runtime.json", 4<<20)
	if err != nil {
		return err
	}
	if j.runtime["launchSha256"] != j.launchSHA {
		return evIssue("JVM_RUNTIME_LAUNCH")
	}
	return nil
}

func (j *jvmStudy) serverLog() error {
	c, _, err := j.root.jvmDocument("work/server-capture.json", 65536)
	if err != nil {
		return err
	}
	service, _, err := j.root.jvmDocument("work/service-result.json", 4<<20)
	if err != nil {
		return err
	}
	if c["kind"] != "hugegraph-http-pipe-capture" || c["stream"] != "stdout+stderr" {
		return evIssue("JVM_SERVER_CAPTURE_KIND")
	}
	for _, name := range strings.Fields("startedMonotonicNs finishedMonotonicNs readBytes retainedBytes discardedBytes eof capHit forcedKill error") {
		if !reflect.DeepEqual(j.capture[name], c[name]) || evHas(j.capture, name) != evHas(c, name) {
			return evIssue("JVM_SERVER_CAPTURE_DIFFER")
		}
	}
	if !evSame(j.capture["raw"], evidenceObject{"bytes": c["retainedBytes"], "sha256": c["sha256"]}) {
		return evIssue("JVM_SERVER_CAPTURE_DIFFER")
	}
	term := asObject(evFind(service["outcomes"], "phase", "server")["termination"])
	if !evidenceFields(service, evidenceObject{"attemptId": j.env["attemptId"], "planSha256": j.envSHA}) || term == nil || !evidenceFields(j.capture, evidenceObject{"cleanupComplete": term["cleanupComplete"], "forcedKill": term["killSent"]}) {
		return evIssue("JVM_TERMINATION_BINDING")
	}
	log, err := j.root.jvmFile("work/server.log", int64(evidenceNumber(j.spec, "maxRawBytes")))
	if err != nil {
		return err
	}
	if !evSame(j.capture["raw"], evidenceObject{"bytes": log.Bytes, "sha256": log.SHA256}) {
		return evIssue("JVM_RAW_CAPTURE_DIGEST")
	}
	ns, err := jvmTimes(j.capture["startedMonotonicNs"], j.runtime["observedBeforeMonotonicNs"], j.runtime["observedAfterMonotonicNs"], j.capture["finishedMonotonicNs"])
	if err != nil {
		return err
	}
	if ns[0].Cmp(ns[1]) > 0 || ns[2].Cmp(ns[3]) > 0 {
		return evIssue("JVM_RUNTIME_CAPTURE_WINDOW")
	}
	return nil
}

func (j *jvmStudy) inventory() error {
	files, err := os.ReadDir(j.parsed.root)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		if !f.Type().IsRegular() {
			return evIssue("JVM_PARSED_REGULAR_FILES")
		}
		names = append(names, f.Name())
	}
	if !slices.Equal(names, jvmParsedMembers) {
		return evIssue("JVM_PARSED_INVENTORY")
	}
	manifest, _, err := j.parsed.jvmDocument("manifest.json", 1<<20)
	if err != nil {
		return err
	}
	members := asList(manifest["files"])
	if !evidenceFields(manifest, evidenceObject{"schemaVersion": 1.0, "kind": "http-jvm-observation-evidence", "planSha256": j.launch["planSha256"], "componentSha256": j.parserSHA, "performanceAccepted": false}) || members == nil {
		return evIssue("JVM_MANIFEST_IDENTITY")
	}
	if len(members)+1 != len(names) {
		return evIssue("JVM_MANIFEST_INVENTORY")
	}
	var total int64
	j.input = map[string]presetFile{}
	cap := int64(evNumber(j.spec, "parser.maxOutputBytes"))
	for _, name := range names {
		f, err := j.parsed.jvmFile(name, cap)
		if err != nil {
			return err
		}
		total += int64(f.Bytes)
		if total > cap {
			return evIssue("JVM_PARSED_OUTPUT_BUDGET")
		}
		if name != "manifest.json" {
			entry := evFind(members, "path", name)
			if entry == nil {
				return evIssue("JVM_MANIFEST_INVENTORY")
			}
			if !evSame(f, entry) {
				return evIssue("JVM_MANIFEST_DIGEST")
			}
		}
		j.input[name] = f
	}
	return nil
}

func replayJVMParser(ctx context.Context, root string, timeout time.Duration) error {
	program := componentPython()
	args := []string{"-I", "-B", filepath.Join(root, "parser.py"), "parse"}
	for _, pair := range [][2]string{{"--plan", "plan"}, {"--raw", "server.log"}, {"--launch", "launch.json"}, {"--capture", "capture.json"}, {"--out", "parsed"}} {
		args = append(args, pair[0], filepath.Join(root, pair[1]))
	}
	proc := groupedHTTPComponent{family: "jvm", title: "JVM", operation: "JVM replay", limit: 65536}
	_, _, status, err := proc.run(ctx, program, args, timeout, time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var fault *workflowFault
		if errors.As(err, &fault) {
			switch fault.Code {
			case "HTTP_JVM_OUTPUT":
				return evIssue("JVM_PARSER_OUTPUT_BUDGET")
			case "HTTP_JVM_TIMEOUT":
				return evIssue("JVM_PARSER_TIMEOUT")
			case "HTTP_JVM_CANCELLED":
				return evIssue("JVM_PARSER_INTERRUPTED")
			}
		}
		if evCode(err, "") != "" {
			return err
		}
		return evIssue("JVM_PARSER_EXECUTION")
	}
	if status != 0 && status != 2 {
		return evIssue("JVM_PARSER_EXECUTION")
	}
	return nil
}

// Only a copy of the local, hash-checked observer is executed. All of its inputs
// are private snapshots. Remove the directory after the process group exits.
func (j *jvmStudy) replay() (evidenceObject, error) {
	temp, err := os.MkdirTemp("", "hgbench-jvm-reverify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temp)
	root, err := filepath.EvalSymlinks(temp)
	if err != nil {
		return nil, err
	}
	tmp := evidenceRoot{j.root.ctx, root}
	if err = os.Mkdir(filepath.Join(root, "plan"), 0700); err != nil {
		return nil, err
	}
	for name, data := range j.frozen {
		if err = publishWorkflowBytes(tmp.ctx, filepath.Join(root, name), data); err != nil {
			return nil, err
		}
	}
	if err = j.copyLog(root); err != nil {
		return nil, err
	}
	log, err := tmp.jvmFile("server.log", int64(evidenceNumber(j.spec, "maxRawBytes")))
	if err != nil {
		return nil, err
	}
	if !evSame(j.capture["raw"], evidenceObject{"bytes": log.Bytes, "sha256": log.SHA256}) {
		return nil, evIssue("JVM_REPLAY_INPUT_CHANGED")
	}
	if err = replayJVMParser(tmp.ctx, root, time.Duration(evNumber(j.spec, "parser.timeoutMs")+5000)*time.Millisecond); err != nil {
		return nil, err
	}
	out := tmp.child("parsed")
	for _, name := range jvmParsedMembers {
		file, err := out.jvmFile(name, int64(evNumber(j.spec, "parser.maxOutputBytes")))
		if err != nil {
			return nil, err
		}
		if file != j.input[name] {
			return nil, evIssue("JVM_RECOMPUTED_MEMBER_DIFFER")
		}
	}
	summary, _, err := out.jvmDocument("summary.json", 1<<20)
	return summary, err
}
func (j *jvmStudy) result(summary evidenceObject) (json.RawMessage, error) {
	if !evidenceFields(summary, evidenceObject{"clockAlignment": "unverified", "phaseAttribution": "unavailable", "performanceAccepted": false, "warmupStable": nil, "compilationSuccesses": nil, "compilationCpuNs": nil}) {
		return nil, evIssue("JVM_ANALYSIS_BOUNDARY")
	}
	clock, err := j.clockIdentity()
	if err != nil {
		return nil, err
	}
	status := "partial"
	if summary["status"] == "completed" && len(j.pending) == 3 {
		status = "observed"
	}
	count := func(key string) any {
		if n := asObject(summary["counts"])[key]; n != nil {
			return n
		}
		return 0
	}
	gc := evRecord("pauseEnds reportedPauseNs", count("gc-pause-end"), summary["gcPauseReportedNs"])
	jit := evRecord("begin nativeWrappers notEntrant zombie repeatNoInstall unknown compilationSuccesses compilationCpuNs", count("jit-begin"), count("jit-native-wrapper"), count("jit-not-entrant"), count("jit-zombie"), count("jit-repeat-no-install"), count("unknown-jit"), nil, nil)
	return evRecord("schemaVersion kind enabled status evidenceIntegrity parserRecomputed parserSha256 identity clockIdentity captureComplete rawComplete observationStatus events gc jit issues pendingGates clockAlignment phaseAttribution performanceAccepted", 1, "http-jvm-evidence-verification", true, status, "passed", true, j.parserSHA, j.identity, clock, summary["captureComplete"], summary["rawComplete"], summary["status"], summary["events"], gc, jit, summary["issues"], j.pending, "unverified", "unavailable", false), nil
}
