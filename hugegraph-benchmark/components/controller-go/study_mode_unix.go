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
	"math"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	dumpJNI    = regexp.MustCompile(`(?m)^JNI global refs:`)
	dumpThread = regexp.MustCompile(`^"[^"\r\n]*"\s+.*\btid=0x[0-9a-fA-F]+\s+.*\bnid=`)
	dumpFrame  = regexp.MustCompile(`^\s+at (?:[A-Za-z0-9_.@-]+/)?(?:[A-Za-z0-9_.@-]*/)?([A-Za-z0-9_.$]+)\.([A-Za-z0-9_$<>]+)\([^\r\n]*\)\s*$`)
	modeNonce  = regexp.MustCompile(`^hgbench-mode-[a-f0-9]{32}$`)
)

func evString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	wire, _ := jsJSON(v)
	return string(wire)
}
func evStrings(o evidenceObject, fields string) bool {
	for _, k := range strings.Fields(fields) {
		if _, ok := o[k].(string); !ok {
			return false
		}
	}
	return true
}
func evListField(list any, key string) []any {
	items := asList(list)
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = asObject(item)[key]
	}
	return out
}
func evFileSHA(files any, path string) string { return asText(evFind(files, "path", path)["sha256"]) }
func evFileMatches(meta any, raw []byte) bool {
	return evidenceFields(asObject(meta), evidenceObject{"bytes": float64(len(raw)), "sha256": evidenceSHA(raw)})
}

// A method string elsewhere in the dump is insufficient. Require one thread
// containing the expected executor above its API caller and no competing arm.
func parseModeStack(raw []byte, expected string) (evidenceObject, error) {
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 || !bytes.Contains(raw, []byte("Full thread dump ")) || !dumpJNI.Match(raw) {
		return nil, evIssue("MODE_STACK_INCOMPLETE")
	}
	const prefix = "org.apache.hugegraph.api.gremlin."
	var matched evidenceObject
	var header string
	var frames []string
	flush := func() error {
		apis, posts, api, post := 0, 0, -1, -1
		modes := map[string]bool{}
		for i, f := range frames {
			if f == prefix+"GremlinAPI.post" {
				apis++
				api = i
			}
			for _, m := range []string{"Forward", "Embedded"} {
				cls := prefix + m + "GremlinRestExecutor."
				if f == cls+"post" || f == cls+"execute" {
					modes[strings.ToLower(m)] = true
					if f == cls+"post" {
						posts++
						post = i
					}
				}
			}
		}
		if apis == 0 && len(modes) == 0 {
			return nil
		}
		if apis != 1 || len(modes) != 1 || !modes[expected] || !dumpThread.MatchString(header) {
			return evIssue("MODE_STACK_MISMATCH")
		}
		if posts != 1 || post >= api {
			return evIssue("MODE_STACK_CALL_ORDER")
		}
		if matched != nil {
			return evIssue("MODE_STACK_AMBIGUOUS")
		}
		matched = evidenceObject{"threadHeader": header, "frames": frames}
		return nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "\"") || strings.HasPrefix(line, "JNI global refs:") || strings.HasPrefix(line, "Found ") {
			if err := flush(); err != nil {
				return nil, err
			}
			header, frames = "", nil
			if strings.HasPrefix(line, "\"") {
				header = line
			}
		} else if header != "" {
			if frame := dumpFrame.FindStringSubmatch(line); frame != nil {
				frames = append(frames, frame[1]+"."+frame[2])
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if matched == nil {
		return nil, evIssue("MODE_STACK_AMBIGUOUS")
	}
	return matched, nil
}

type modeEvidence struct {
	window           evWindow
	identity, result evidenceObject
}

func verifyModeCommand(dir evidenceRoot, stem, command, mode string, m modeEvidence, req evWindow, budget evidenceObject) error {
	rec, err := dir.object(stem + ".json")
	if err != nil {
		return err
	}
	pid := evString(m.identity["pid"])
	if !evSame(rec["argv"], []any{m.identity["jcmdExecutable"], pid, command}) {
		return evIssue("MODE_COMMAND_IDENTITY")
	}
	if !evidenceFields(rec, evidenceObject{"exitCode": 0.0, "errorCode": nil, "leaderReaped": true}) || (rec["groupCleanup"] != "already-absent" && rec["groupCleanup"] != "sigkill-sent") {
		return evIssue("MODE_COMMAND_FAILED")
	}
	w, err := evSpan(rec["startedMonotonicNs"], rec["finishedMonotonicNs"], evidenceNumber(budget, "command_timeout_seconds")*1000, "MODE_COMMAND_DEADLINE")
	if err != nil {
		return err
	}
	if w.start.Cmp(m.window.start) < 0 || w.end.Cmp(w.start) <= 0 || w.end.Cmp(m.window.end) > 0 {
		return evIssue("MODE_COMMAND_WINDOW")
	}
	var stdout []byte
	size := 0
	for _, stream := range []string{"stdout", "stderr"} {
		raw, err := dir.bytes(stem+"."+stream+".txt", 1<<20)
		if err != nil {
			return err
		}
		if !evFileMatches(rec[stream], raw) || !(float64(len(raw)) <= evidenceNumber(budget, "max_command_bytes")) {
			return evIssue("MODE_COMMAND_BYTES")
		}
		if stream == "stdout" {
			stdout = raw
		}
		size += len(raw)
	}
	if !reflect.DeepEqual(rec["maxBytes"], budget["max_command_bytes"]) || float64(size) > evidenceNumber(budget, "max_command_bytes") {
		return evIssue("MODE_COMMAND_COMBINED_BUDGET")
	}
	if command == "Thread.print" {
		if w.start.Cmp(req.start) < 0 || w.end.Cmp(req.end) > 0 {
			return evIssue("MODE_CAPTURE_OUTSIDE_REQUEST")
		}
		stack, err := parseModeStack(stdout, mode)
		if err != nil {
			return err
		}
		if !evSame(stack, m.result["threadEvidence"]) {
			return evIssue("MODE_STACK_SUMMARY")
		}
	} else if !bytes.Contains(stdout, []byte("JDK 17.")) || !regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(pid)+`:\s*$`).Match(stdout) {
		return evIssue("MODE_JAVA_VERSION")
	}
	return nil
}
func (dir evidenceRoot) modeProbe(env, ready, container evidenceObject, expected, boot string) (modeEvidence, error) {
	var m modeEvidence
	result, err := dir.object("result.json")
	if err != nil {
		return m, err
	}
	req, err := dir.object("request.json")
	if err != nil {
		return m, err
	}
	if !evidenceFields(result, evidenceObject{"schemaVersion": 1.0, "kind": "hugegraph-http-mode-probe", "status": "passed", "modeVerified": true, "expectedMode": expected, "observedMode": expected, "componentSha256": evFileSHA(env["controlFiles"], "hugegraph-mode-probe.py")}) || jsTruthy(result["errorCode"]) || !evidenceFields(req, evidenceObject{"expectedMode": expected, "method": "POST", "endpoint": env["endpoint"]}) {
		return m, evIssue("MODE_PROBE_IDENTITY")
	}
	if !reflect.DeepEqual(result["identityBefore"], result["identityAfter"]) {
		return m, evIssue("MODE_PROCESS_CHANGED")
	}
	id := asObject(result["identityBefore"])
	m.identity, m.result = id, result
	if !evidenceFields(id, evidenceObject{"pid": evAt(ready, "java.pid"), "bootId": boot, "effectiveUid": evAt(env, "owner.uid"), "effectiveGid": evAt(env, "owner.gid"), "javaExecutable": ready["javaExecutable"], "jcmdExecutable": ready["jcmdExecutable"]}) ||
		evString(id["startTimeTicks"]) != evString(evAt(ready, "java.startTimeTicks")) || !evStrings(asObject(id["namespaces"]), "pid net mnt user") || !evSHA(id["cgroupSha256"]) || len(asList(id["listenerSocketInodes"])) == 0 {
		return m, evIssue("MODE_PROCESS_IDENTITY")
	}
	if !reflect.DeepEqual(id["hostname"], evAt(container, "Config.Hostname")) {
		return m, evIssue("MODE_CONTAINER_IDENTITY")
	}
	for _, file := range []string{"java", "jcmd"} {
		if id[file+"ExecutableSha256"] != evFileSHA(evAt(env, "sources.javaHome.files"), "bin/"+file) {
			return m, evIssue("MODE_JDK_IDENTITY")
		}
	}
	b := asObject(req["budgets"])
	m.window, err = evSpan(result["startedMonotonicNs"], result["finishedMonotonicNs"], evidenceNumber(b, "total_timeout_seconds")*1000, "MODE_TOTAL_DEADLINE")
	if err != nil {
		return m, err
	}
	seconds, _ := m.window.duration().Float64()
	if !(math.Abs(evidenceNumber(result, "elapsedSeconds")-seconds/1e9) < 1e-6) {
		return m, evIssue("MODE_TIME_ACCOUNTING")
	}
	body := asObject(req["body"])
	if !evOnly(body, "bindings gremlin language") || !evOnly(asObject(body["bindings"]), "nonce") || body["language"] != "gremlin-groovy" || body["gremlin"] != "Thread.sleep("+evString(b["sleep_ms"])+"); nonce" || !matchesString(modeNonce, evAt(body, "bindings.nonce")) {
		return m, evIssue("MODE_SENTINEL_REQUEST")
	}
	wire := orderedObjectJSON(body, "gremlin bindings language")
	if req["bodyBytes"] != float64(len(wire)) || req["bodySha256"] != evidenceSHA(wire) {
		return m, evIssue("MODE_SENTINEL_REQUEST")
	}
	r := asObject(result["request"])
	if !evidenceFields(r, evidenceObject{"errorCode": nil, "httpStatus": 200.0, "contentTypeAccepted": true, "contentEncodingAccepted": true, "timerStarted": true, "workerStarted": true}) || jsTruthy(r["cancelRequested"]) || !withinInt(r["bodyBytes"], 1, evidenceNumber(b, "max_response_bytes")) || !withinInt(r["wireBytes"], 1, evidenceNumber(b, "max_wire_response_bytes")) || !evSHA(r["bodySha256"]) || !evSHA(r["wireSha256"]) {
		return m, evIssue("MODE_SENTINEL_COMPLETION")
	}
	window, err := evSpan(r["sentMonotonicNs"], r["completeMonotonicNs"], evidenceNumber(b, "request_timeout_seconds")*1000, "MODE_REQUEST_DEADLINE")
	if err != nil {
		return m, err
	}
	start, err := evNs(r["startedMonotonicNs"])
	if err != nil {
		return m, err
	}
	end, err := evNs(r["finishedMonotonicNs"])
	if err != nil {
		return m, err
	}
	if start.Cmp(m.window.start) < 0 || start.Cmp(window.start) > 0 || end.Cmp(window.end) < 0 || end.Cmp(m.window.end) > 0 {
		return m, evIssue("MODE_REQUEST_WINDOW")
	}
	if err = verifyModeCommand(dir, "attach", "VM.version", expected, m, window, b); err != nil {
		return m, err
	}
	return m, verifyModeCommand(dir, "thread-dump", "Thread.print", expected, m, window, b)
}
