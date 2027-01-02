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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func stringList(v any, maxLen int) ([]string, bool) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 || len(list) > maxLen {
		return nil, false
	}
	ss := make([]string, len(list))
	for i, x := range list {
		s, ok := x.(string)
		if !ok || s == "" {
			return nil, false
		}
		ss[i] = s
	}
	return ss, true
}

type frozenFile struct {
	path, sum string
	// Distinct UTF-16 paths may resolve to the same UTF-8 filename.
	key string
}

func frozenFiles(v any) ([]frozenFile, bool) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 || len(list) > 256 {
		return nil, false
	}
	files := make([]frozenFile, 0, len(list))
	for _, x := range list {
		f, ok := objectFields(x, []string{"path", "sha256"}, nil)
		path, hasPath := f["path"].(string)
		sum, _ := f["sha256"].(string)
		if !ok || !digestPattern.MatchString(sum) || !hasPath {
			return nil, false
		}
		files = append(files, frozenFile{path: path, sum: sum, key: path})
	}
	return files, true
}

func validPlan(v any) (map[string]any, []string, []string, bool) {
	p, ok := objectFields(v, []string{"schemaVersion", "kind", "name", "cwd", "command", "trackedFiles", "effect", "timeoutMs"}, []string{"terminateGraceMs", "maxLogBytes"})
	cmd, cmdOK := stringList(p["command"], 128)
	tracked, trackedOK := stringList(p["trackedFiles"], 128)
	name, _ := p["name"].(string)
	cwd, _ := p["cwd"].(string)
	effect, _ := p["effect"].(string)
	if !ok || p["schemaVersion"] != float64(1) || p["kind"] != "component-task" || !taskName.MatchString(name) || cwd == "" || !cmdOK || !trackedOK || (effect != "read-only" && effect != "filesystem" && effect != "database") {
		return nil, nil, nil, false
	}
	if _, ok := p["terminateGraceMs"]; !ok {
		p["terminateGraceMs"] = float64(2000)
	}
	if _, ok := p["maxLogBytes"]; !ok {
		p["maxLogBytes"] = float64(1 << 20)
	}
	return p, cmd, tracked, withinInt(p["timeoutMs"], 100, 7*24*60*60*1000) && withinInt(p["terminateGraceMs"], 100, 30000) && withinInt(p["maxLogBytes"], 1024, 64<<20)
}

// Keep JS argv on the evidence wire. exec receives its UTF-8 representation
// from the validated string slice. Only argv[0] is replaced at freeze time.
func preserveTaskCommand(raw json.RawMessage, plan map[string]any, program string) bool {
	var fields struct{ Command json.RawMessage }
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	wire, err := reportInputJSON(fields.Command)
	var argv []json.RawMessage
	if err != nil || json.Unmarshal(wire, &argv) != nil || len(argv) == 0 {
		return false
	}
	argv[0], _ = jsJSON(program)
	plan["command"] = argv
	return true
}

// Use the original string tokens for the signed content and file identities.
// The decoded strings are still used for filesystem calls.
func preserveFrozenPaths(raw []byte, plan map[string]any, files []frozenFile) ([]string, []map[string]any, error) {
	wire, err := reportInputJSON(raw)
	if err != nil {
		return nil, nil, err
	}
	var original struct {
		Plan struct {
			Cwd                   json.RawMessage
			Command, TrackedFiles []json.RawMessage
		}
		Files []struct{ Path json.RawMessage }
	}
	if err := json.Unmarshal(wire, &original); err != nil {
		return nil, nil, err
	}
	p := original.Plan
	if len(p.Command) == 0 || len(original.Files) != len(files) {
		return nil, nil, errProtocolCompatibility
	}
	plan["cwd"], plan["command"], plan["trackedFiles"] = p.Cwd, p.Command, p.TrackedFiles
	required := []string{string(p.Command[0])}
	for _, path := range p.TrackedFiles {
		required = append(required, string(path))
	}
	signed := make([]map[string]any, len(files))
	for i, file := range original.Files {
		files[i].key = string(file.Path)
		signed[i] = map[string]any{"path": file.Path, "sha256": files[i].sum}
	}
	return required, signed, nil
}

func parseFrozen(ctx context.Context, raw []byte, checkFiles bool) (frozenCommand, bool, error) {
	var zero frozenCommand
	if err := ctx.Err(); err != nil {
		return zero, true, err
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return zero, false, nil
	}
	input, ok := objectFields(value, []string{"schemaVersion", "kind", "plan", "files", "digest"}, nil)
	digest, _ := input["digest"].(string)
	if !ok || input["schemaVersion"] != float64(1) || input["kind"] != "frozen-component-task" || !digestPattern.MatchString(digest) {
		return zero, false, nil
	}
	p, cmd, tracked, ok := validPlan(input["plan"])
	files, fileOK := frozenFiles(input["files"])
	if !ok || !fileOK {
		return zero, false, nil
	}
	cwd := p["cwd"].(string)
	paths := append([]string{cmd[0]}, tracked...)
	if unpairedJSONSurrogate(raw) {
		var err error
		var signed []map[string]any
		paths, signed, err = preserveFrozenPaths(raw, p, files)
		if err != nil {
			return zero, false, nil
		}
		input["files"] = signed
	}
	delete(input, "digest")
	content, err := jsJSON(input)
	if err != nil {
		return zero, true, err
	}
	sum := sha256.Sum256(content)
	if hex.EncodeToString(sum[:]) != digest {
		return zero, true, &processError{"PLAN_DIGEST_MISMATCH", "Frozen task changed"}
	}
	plan, err := jsJSON(p)
	if err != nil {
		return zero, true, err
	}
	frozen := frozenCommand{digest, plan, p["effect"].(string)}
	if !checkFiles {
		return frozen, true, nil
	}
	if !filepath.IsAbs(cwd) || !filepath.IsAbs(cmd[0]) {
		return zero, true, &processError{"TASK_IDENTITY_INVALID", "Frozen task paths must be absolute"}
	}
	required := make(map[string]bool, len(paths))
	for _, path := range paths {
		required[path] = true
	}
	for _, f := range files {
		if !filepath.IsAbs(f.path) {
			return zero, true, &processError{"TASK_IDENTITY_INVALID", "Frozen task paths must be absolute"}
		}
		if !required[f.key] {
			return zero, true, &processError{"TASK_IDENTITY_INVALID", "Frozen file coverage differs from command/tracked files"}
		}
		delete(required, f.key)
	}
	if len(required) != 0 {
		return zero, true, &processError{"TASK_IDENTITY_INVALID", "Frozen file coverage differs from command/tracked files"}
	}
	for _, f := range files {
		info, err := os.Lstat(f.path)
		if err != nil {
			fault := publicFilesystemError("lstat", f.path, err)
			if fault == errProtocolCompatibility {
				return zero, false, nil
			}
			return zero, true, fault
		}
		if info.Mode().IsRegular() {
			got, _, err := fileDigestContext(ctx, f.path)
			if ctx.Err() != nil {
				return zero, true, ctx.Err()
			}
			if err != nil {
				var file *os.PathError
				if errors.As(err, &file) {
					fault := publicFilesystemError(file.Op, f.path, err)
					if fault == errProtocolCompatibility {
						return zero, false, nil
					}
					return zero, true, fault
				}
				return zero, false, nil
			}
			if got == f.sum {
				continue
			}
		}
		if f.key != f.path && unpairedJSONSurrogate([]byte(f.key)) {
			return zero, true, &taskDiagnostic{"COMPONENT_CHANGED", prefixJSONString("Tracked file changed: ", json.RawMessage(f.key))}
		}
		return zero, true, &processError{"COMPONENT_CHANGED", fmt.Sprintf("Tracked file changed: %s", f.path)}
	}
	return frozen, true, nil
}
