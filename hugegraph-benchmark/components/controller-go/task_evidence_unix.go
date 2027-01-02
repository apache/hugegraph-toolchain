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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"unicode/utf8"
)

func openEvidenceInput(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
func boundedFile(path string, limit int64) ([]byte, error) {
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("invalid bounded file: %s", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("file grew beyond limit: %s", path)
	}
	return raw, err
}
func eventPage(dir, id string, after, limit int) (map[string]any, error) {
	if after < 0 || limit < 1 || limit > 1000 {
		return nil, invalidConfig("INVALID_CURSOR", "after-cursor must be nonnegative; limit must be 1..1000")
	}
	path := filepath.Join(dir, "events.ndjson")
	raw, err := boundedFile(path, 1<<20)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if st, e := os.Stat(path); e == nil && st.Size() > 1<<20 {
			return nil, &configProblem{Code: "EVENT_LIMIT", Message: "Lifecycle event log exceeds 1 MiB", ExitCode: 6}
		}
		return nil, errProtocolCompatibility
	}
	if !utf8.Valid(raw) {
		raw = []byte(graphUTF8(string(raw)))
	}
	page := []json.RawMessage{}
	total := 0
	identityInvalid := false
	for _, line := range bytes.Split(raw[:bytes.LastIndexByte(raw, '\n')+1], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(line, &fields) != nil || len(fields) != 6 || unpairedJSONSurrogate(line) {
			return nil, errProtocolCompatibility
		}
		task, _ := fields["taskId"].(string)
		at, _ := fields["at"].(string)
		_, hasType := fields["type"].(string)
		data, hasData := fields["data"]
		if _, validAt := taskTimestamp(at); !validAt || fields["schemaVersion"] != 1.0 || !taskName.MatchString(task) ||
			!withinInt(fields["sequence"], 1, maxSafeCLIInteger) || !hasType || !hasData {
			return nil, errProtocolCompatibility
		}
		total++
		if task != id || fields["sequence"] != float64(total) {
			identityInvalid = true
		}
		if total <= after || len(page) == limit {
			continue
		}
		// The event payload may carry user-defined keys. Preserve their order and
		// use the original schema reader for the special JS object prototype key.
		if data != nil {
			var original map[string]json.RawMessage
			if json.Unmarshal(line, &original) != nil {
				return nil, errProtocolCompatibility
			}
			payload, err := reportInputJSON(original["data"])
			if err != nil || bytes.Contains(payload, []byte(`"__proto__"`)) {
				return nil, errProtocolCompatibility
			}
			fields["data"] = payload
		}
		page = append(page, orderedObjectJSON(fields, "schemaVersion taskId sequence at type data"))
	}
	if identityInvalid {
		return nil, &configProblem{Code: "EVENT_IDENTITY_INVALID", Message: "Lifecycle event identity/sequence is invalid", ExitCode: 6}
	}
	if after > total {
		return nil, invalidConfig("INVALID_CURSOR", "Cursor is ahead of this task")
	}
	end := after + len(page)
	return map[string]any{"events": page, "nextCursor": end, "hasMore": end < total}, nil
}
func taskLog(dir, stream string) (map[string]any, bool) {
	if stream != "stdout" && stream != "stderr" {
		return nil, false
	}
	path := filepath.Join(dir, stream+".log")
	f, err := openEvidenceInput(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{"path": path, "text": "", "pending": true}, true
	}
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	length := min(info.Size(), 16384)
	offset := info.Size() - length
	raw := make([]byte, length)
	n, err := f.ReadAt(raw, offset)
	if err != nil && err != io.EOF {
		return nil, false
	}
	return map[string]any{"path": path, "offset": offset, "totalBytes": info.Size(), "truncated": offset > 0, "text": graphUTF8(string(raw[:n]))}, true
}
func sealedArtifacts(dir, id string) (map[string]any, error) {
	raw, err := publicJSONFile(filepath.Join(dir, "evidence.json"), 8<<20)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if unpairedJSONSurrogate(raw) || json.Unmarshal(raw, &m) != nil || len(m) != 3 || m["schemaVersion"] != float64(1) {
		return nil, errProtocolCompatibility
	}
	task, ok := m["taskId"].(string)
	list, listOK := m["files"].([]any)
	if !ok || !listOK || len(list) > 32 {
		return nil, errProtocolCompatibility
	}
	files := make([]protocolArtifact, 0, len(list))
	ordered := make([]json.RawMessage, 0, len(list))
	seen := map[string]bool{}
	for _, item := range list {
		f, ok := objectFields(item, []string{"path", "bytes", "sha256"}, nil)
		path, hasPath := f["path"].(string)
		sum, _ := f["sha256"].(string)
		if !ok || !hasPath || !digestPattern.MatchString(sum) || !withinInt(f["bytes"], 0, maxSafeCLIInteger) {
			return nil, errProtocolCompatibility
		}
		files = append(files, protocolArtifact{Path: path, SHA256: sum, Bytes: strconv.FormatInt(int64(f["bytes"].(float64)), 10)})
		ordered = append(ordered, orderedObjectJSON(f, "path bytes sha256"))
		seen[path] = true
	}
	if task != id {
		return nil, &configProblem{Code: "TASK_EVIDENCE_IDENTITY", Message: "Evidence belongs to another task", ExitCode: 6}
	}
	for _, name := range []string{"plan.json", "controller.json", "submission.json", "events.ndjson", "outcome.json"} {
		if !seen[name] {
			return nil, &configProblem{Code: "TASK_EVIDENCE_INCOMPLETE", Message: "Missing lifecycle evidence: " + name, ExitCode: 6}
		}
	}
	if err := checkArtifactPaths(files); err != nil {
		return nil, invalidConfig("SF100_PROTOCOL_INVALID", err.Error())
	}
	if fault := verifyArtifactSet(context.Background(), dir, files); fault != nil {
		if fault.Code != "" {
			return nil, errProtocolCompatibility
		}
		return nil, invalidConfig("SF100_PROTOCOL_INVALID", fault.Message)
	}
	m["files"] = ordered
	m["integrityVerified"] = true
	m["benchmarkValid"] = false
	return m, nil
}

func evidenceCommand(cmd string, state map[string]any, id string, opts map[string]string, pretty bool) (int, bool) {
	dir := state["evidenceDir"].(string)
	var value map[string]any
	var fields string
	var err error
	switch cmd {
	case "events":
		limit, after := 100, 0
		for name, ptr := range map[string]*int{"--limit": &limit, "--after-cursor": &after} {
			if v, present := opts[name]; present {
				n, valid := cliInteger(v, false, 0, maxSafeCLIInteger)
				if !valid {
					return 0, false
				}
				*ptr = int(n)
			}
		}
		value, err = eventPage(dir, id, after, limit)
		fields = "events nextCursor hasMore"
	case "logs":
		stream, has := opts["--stream"]
		if !has {
			stream = "stdout"
		}
		var ok bool
		value, ok = taskLog(dir, stream)
		if !ok {
			return 0, false
		}
		fields = "path offset totalBytes truncated text pending"
	case "artifacts":
		if state["terminal"] != true || state["interrupted"] == true {
			return writeCommandError("TASK_EVIDENCE_NOT_SEALED", "Task has no authoritative sealed completion; inspect partial logs", 4, state["terminal"] != true), true
		}
		value, err = sealedArtifacts(dir, id)
		fields = "schemaVersion taskId files integrityVerified benchmarkValid"
	}
	if err != nil {
		return taskReadFailure(err)
	}
	return output("task."+cmd, orderedObjectJSON(value, fields), pretty), true
}
