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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var httpEvidencePath = regexp.MustCompile(`^(?:` +
	`profile\.json|target-evidence\.json|implementation\.json|executor\.json|` +
	`(?:preflight|postcheck)/(?:result\.json|p\d{4}\.(?:ndjson|json|request\.json))|` +
	`benchmark/(?:bundle\.lock\.json|catalog\.json|answers\.json|protocol\.json|scoring-policy\.json|calibration-plan\.json|release\.json|spec\.md|reference\.mjs)|` +
	`target/\d+\.json|(?:requests|runs)/r\d{4}\.json|` +
	`(?:runs/r\d{4}\.json|(?:preflight|postcheck)/p\d{4}\.json)\.identity/(?:ready|finished)(?:-release)?\.json|` +
	`traces/r\d{4}\.ndjson)$`)

type rawFileFact struct {
	SHA256 string
	Bytes  int64
}

type rawInventoryReply struct {
	members    map[string]rawFileFact
	unfinished map[string]rawFileFact
	execution  string
	Handled    bool            `json:"handled"`
	Manifest   json.RawMessage `json:"manifest,omitempty"`
	SHA256     string          `json:"sha256,omitempty"`
	TraceBytes *int64          `json:"traceBytes,omitempty"`
	Problem    string          `json:"problem,omitempty"`
	File       *artifactFault  `json:"file,omitempty"`
}

func rawProblem(message string) rawInventoryReply {
	return rawInventoryReply{Handled: true, Problem: message}
}

// Old inventories allow a contained directory alias, but the leaf itself must
// be regular. Hash the opened descriptor and check its identity and size again
// before accepting it. On OS errors the SDK preserves native Node diagnostics.
func checkRawHTTPFile(ctx context.Context, root, name string, fact map[string]any, buf []byte) (string, error) {
	return streamRawHTTPFile(ctx, root, name, fact, buf, nil)
}

func streamRawHTTPFile(ctx context.Context, root, name string, fact map[string]any, buf []byte, dst io.Writer) (string, error) {
	path := filepath.Join(root, filepath.FromSlash(name))
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	const contained = "Evidence must be a contained regular file"
	const size = "Evidence file size mismatch"
	if !info.Mode().IsRegular() {
		return contained, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
		return contained, nil
	}
	if fact["bytes"] != float64(info.Size()) || info.Size() < 0 || info.Size() > 1<<30 {
		return size, nil
	}
	file, err := openEvidenceInput(resolved)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return contained, nil
	}
	h := sha256.New()
	var target io.Writer = h
	if dst != nil {
		target = io.MultiWriter(h, dst)
	}
	n, err := io.CopyBuffer(target, io.LimitReader(cancellableFileReader{ctx, file}, info.Size()+1), buf)
	if err != nil {
		return "", err
	}
	end, err := file.Stat()
	if err != nil {
		return "", err
	}
	if n != info.Size() || end.Size() != n {
		return size, nil
	}
	if hex.EncodeToString(h.Sum(nil)) != fact["sha256"] || !end.ModTime().Equal(opened.ModTime()) {
		return "Evidence hash mismatch: " + name, nil
	}
	return "", nil
}

func readRawHTTPInventory(ctx context.Context, root string) rawInventoryReply {
	raw, ok := readProtocolMetadata(filepath.Join(root, "raw.lock.json"), 8<<20)
	if !ok {
		return rawInventoryReply{}
	}
	return verifyRawHTTPInventory(ctx, root, raw)
}

func verifyRawHTTPInventory(ctx context.Context, root string, raw json.RawMessage) rawInventoryReply {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return rawInventoryReply{}
	}
	if !withinInt(m["schemaVersion"], 1, 3) || m["kind"] != "http-raw-evidence" {
		return rawProblem("Unsupported evidence manifest")
	}
	files, ok := m["files"].([]any)
	if !ok || len(files) > 20000 {
		return rawProblem("Invalid evidence file inventory")
	}
	var traceBytes int64
	completeFiles := len(files)
	execution := ""
	if v, exists := m["execution"]; exists {
		exec, ok := v.(map[string]any)
		if !ok {
			return rawInventoryReply{}
		}
		partial := exec["state"] == "partial"
		reason, hasReason := exec["reason"]
		_, reasonText := reason.(string)
		validReason := partial && reasonText || exec["state"] == "complete" && hasReason && reason == nil
		if !validReason || !withinInt(exec["plannedRuns"], 1, maxJSSafeInteger) {
			return rawProblem("Invalid execution completeness")
		}
		execution = exec["state"].(string)
		unfinished, ok := m["partialFiles"].([]any)
		if !ok || len(unfinished) > 3 || (!partial && len(unfinished) != 0) {
			return rawProblem("Invalid unfinished evidence inventory")
		}
		files = append(files, unfinished...)
	} else if _, exists := m["partialFiles"]; exists {
		return rawProblem("Undeclared unfinished evidence")
	}
	seen := map[string]bool{}
	members := map[string]rawFileFact{}
	unfinished := map[string]rawFileFact{}
	buf := make([]byte, 128<<10)
	for i, v := range files {
		fact, _ := v.(map[string]any)
		name, ok := fact["path"].(string)
		if !ok {
			return rawInventoryReply{}
		}
		if !httpEvidencePath.MatchString(name) {
			return rawProblem("Unexpected evidence path")
		}
		if seen[name] {
			return rawProblem("Duplicate evidence path")
		}
		seen[name] = true
		problem, err := checkRawHTTPFile(ctx, root, name, fact, buf)
		if err != nil {
			var pathError *os.PathError
			if errors.As(err, &pathError) && pathError.Op == "lstat" && pathError.Path == filepath.Join(root, filepath.FromSlash(name)) {
				return rawInventoryReply{Handled: true, File: artifactIO("lstat", pathError.Path, pathError.Err)}
			}
			return rawInventoryReply{}
		}
		if problem != "" {
			return rawProblem(problem)
		}
		if strings.HasSuffix(name, ".ndjson") {
			traceBytes += int64(fact["bytes"].(float64))
		}
		f := rawFileFact{fact["sha256"].(string), int64(fact["bytes"].(float64))}
		if i < completeFiles {
			members[name] = f
		} else {
			unfinished[name] = f
		}
	}
	for _, name := range []string{"profile.json", "target-evidence.json", "implementation.json"} {
		if !seen[name] {
			return rawProblem("Missing locked file: " + name)
		}
	}
	return rawInventoryReply{Handled: true, Manifest: raw, SHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), members: members, unfinished: unfinished, execution: execution, TraceBytes: &traceBytes}
}

func rawHTTPInventoryCommand(directory string) int {
	in := json.NewDecoder(os.Stdin)
	var start struct{}
	if in.Decode(&start) != nil {
		return 6
	}
	ctx, stop := whileConnected(in)
	defer stop()
	result := rawInventoryReply{}
	abs, err := filepath.Abs(directory)
	if err == nil {
		if root, e := filepath.EvalSymlinks(abs); e == nil {
			result = readRawHTTPInventory(ctx, root)
		}
	}
	if ctx.Err() != nil {
		return 1
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(result); err != nil {
		return 6
	}
	return 0
}
