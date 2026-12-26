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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func fromDir(dir, name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(dir, name)
}
func absoluteReal(dir, name string) (string, error) {
	abs, err := filepath.Abs(fromDir(dir, name))
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
func resolveProgram(cwd, name string) (string, error) {
	if name == "$NODE" {
		n := os.Getenv("HGBENCH_NODE")
		if n == "" {
			n = "node"
		}
		if !strings.Contains(n, "/") {
			var err error
			n, err = exec.LookPath(n)
			if err != nil {
				return "", err
			}
		}
		return absoluteReal("", n)
	}
	paths := []string{fromDir(cwd, name)}
	if !strings.Contains(name, "/") {
		paths = nil
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if dir != "" {
				paths = append(paths, filepath.Join(dir, name))
			}
		}
	}
	for _, path := range paths {
		if syscall.Access(path, 1) == nil {
			return absoluteReal("", path)
		}
	}
	return "", exec.ErrNotFound
}

type taskDocument struct {
	SchemaVersion int              `json:"schemaVersion"`
	Kind          string           `json:"kind"`
	Plan          json.RawMessage  `json:"plan"`
	Files         []map[string]any `json:"files"`
	Digest        string           `json:"digest"`
}

func taskPlanWire(plan map[string]any) json.RawMessage {
	return orderedObjectJSON(plan, "schemaVersion kind name command cwd trackedFiles effect timeoutMs terminateGraceMs maxLogBytes")
}

func freezePlan(raw []byte, base string) (*taskDocument, bool) {
	return freezePlanContext(context.Background(), raw, base)
}

func freezePlanContext(ctx context.Context, raw []byte, base string) (*taskDocument, bool) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, false
	}
	p, command, tracked, ok := validPlan(value)
	if !ok {
		return nil, false
	}
	cwd, err := absoluteReal(base, p["cwd"].(string))
	if err != nil {
		return nil, false
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return nil, false
	}
	program, err := resolveProgram(cwd, command[0])
	if err != nil {
		return nil, false
	}
	command[0] = program
	p["command"] = command
	if unpairedJSONSurrogate(raw) && !preserveTaskCommand(raw, p, program) {
		return nil, false
	}
	seen := map[string]bool{program: true}
	paths := []string{program}
	for i, t := range tracked {
		real, err := absoluteReal(cwd, t)
		if err != nil {
			return nil, false
		}
		tracked[i] = real
		if !seen[real] {
			paths = append(paths, real)
			seen[real] = true
		}
	}
	sortJSPaths(paths)
	files := make([]map[string]any, 0, len(paths))
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, false
		}
		sum, _, err := fileDigestContext(ctx, path)
		if err != nil {
			return nil, false
		}
		files = append(files, map[string]any{"path": path, "sha256": sum})
	}
	p["cwd"], p["trackedFiles"] = cwd, tracked
	content := map[string]any{"schemaVersion": 1, "kind": "frozen-component-task", "plan": p, "files": files}
	body, err := jsJSON(content)
	if err != nil {
		return nil, false
	}
	sum := sha256.Sum256(body)
	wire := taskPlanWire(p)
	return &taskDocument{1, "frozen-component-task", wire, files, hex.EncodeToString(sum[:])}, true
}

func freezeHTTPSnapshot(ctx context.Context, task json.RawMessage, base string) (json.RawMessage, error) {
	doc, ok := freezePlanContext(ctx, task, base)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return jsJSON(doc)
}

func taskPlanCommand(filename, out string, dry, pretty bool, contracts map[string]json.RawMessage) (int, bool) {
	if filename == "" {
		return 0, false
	}
	path, err := filepath.Abs(filename)
	if err != nil {
		return 0, false
	}
	raw, err := publicPlanFile(filename)
	if err != nil {
		return publicPlanReadError(err)
	}
	frozen, ok := freezePlan(raw, filepath.Dir(path))
	if !ok {
		return publicPlanReadError(schemaDiagnostic(filename, raw, contracts, "task-plan"))
	}
	var outputPath *string
	if out != "" && !dry {
		path, err := filepath.Abs(out)
		if err != nil {
			return 0, false
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return 0, false
		}
		raw, err := jsJSON(frozen)
		if err != nil {
			return 0, false
		}
		var formatted bytes.Buffer
		if err = json.Indent(&formatted, raw, "", "  "); err != nil {
			return 0, false
		}
		formatted.WriteByte('\n')
		if err = syncBytes(path, formatted.Bytes()); err != nil {
			return commandError("INTERNAL_ERROR", err.Error(), 6), true
		}
		outputPath = &path
	}
	return output("task.plan", map[string]any{"executed": false, "frozen": frozen, "outputPath": outputPath}, pretty), true
}

// The workflow adapters use the same native plan implementation as the CLI.
// Unsupported inputs retain the original JS schema diagnostics.
func taskProtocol(action, base string) error {
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, limit+1))
	if err != nil {
		return err
	}
	reply := map[string]any{"handled": false}
	if len(raw) <= limit {
		if action == "__freeze" {
			value, ok := freezePlan(raw, base)
			if ok {
				reply = map[string]any{"handled": true, "data": value}
			}
		} else {
			_, ok, err := parseFrozen(context.Background(), raw, true)
			if ok {
				reply["handled"] = true
				if file, ok := err.(presetFileError); ok {
					reply["file"] = file.fault
				} else if diagnostic, ok := err.(*taskDiagnostic); ok {
					reply["error"] = diagnostic
				} else if problem, ok := err.(*processError); ok {
					reply["error"] = problem
				} else if err != nil {
					return err
				}
			}
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(reply)
}
