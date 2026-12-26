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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestRawInventoryVersionsAndPartialFiles(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("{}\n")
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	fact := func(name string) map[string]any {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return map[string]any{"path": name, "bytes": len(data), "sha256": sum}
	}
	files := []map[string]any{fact("profile.json"), fact("target-evidence.json"), fact("implementation.json")}
	unfinished := []map[string]any{fact("traces/r0001.ndjson")}
	m := map[string]any{"kind": "http-raw-evidence", "files": files}
	read := func() rawInventoryReply {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, '\n')
		if err := os.WriteFile(filepath.Join(root, "raw.lock.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		result := readRawHTTPInventory(context.Background(), root)
		if !result.Handled {
			t.Fatal("unhandled", m)
		}
		if result.Problem == "" && (string(result.Manifest) != string(raw) || result.SHA256 != fmt.Sprintf("%x", sha256.Sum256(raw))) {
			t.Fatal("manifest bytes or digest changed")
		}
		return result
	}
	for _, v := range []int{1, 2, 3} {
		m["schemaVersion"] = v
		if v > 1 {
			m["execution"] = map[string]any{"state": "partial", "reason": "cancelled", "plannedRuns": 2}
			m["partialFiles"] = unfinished
		}
		if r := read(); r.Problem != "" {
			t.Fatal(r.Problem)
		}
	}
	unfinished[0]["sha256"] = "altered"
	if r := read(); r.Problem != "Evidence hash mismatch: traces/r0001.ndjson" {
		t.Fatal(r)
	}
	unfinished[0]["bytes"] = "3"
	if r := read(); r.Problem != "Evidence file size mismatch" {
		t.Fatal(r)
	}
	m["partialFiles"] = files[:1]
	if r := read(); r.Problem != "Duplicate evidence path" {
		t.Fatal(r)
	}
	m["execution"] = map[string]any{"state": "complete", "reason": nil, "plannedRuns": 2}
	if r := read(); r.Problem != "Invalid unfinished evidence inventory" {
		t.Fatal(r)
	}
}

func TestRawEvidenceContainedDirectoriesAndSymlinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "contained")
	if err = os.Mkdir(inside, 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("ok")
	for _, dir := range []string{inside, t.TempDir()} {
		if err = os.WriteFile(filepath.Join(dir, "r0001.json"), content, 0600); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(root, "runs")
		if err = os.Symlink(dir, alias); err != nil {
			t.Skip("symbolic links unavailable:", err)
		}
		fact := map[string]any{"bytes": float64(len(content)), "sha256": fmt.Sprintf("%x", sha256.Sum256(content))}
		verify := func(name string) string {
			s, err := checkRawHTTPFile(context.Background(), root, name, fact, make([]byte, 4096))
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		expected := "Evidence must be a contained regular file"
		if dir == inside {
			expected = ""
		}
		if got := verify("runs/r0001.json"); got != expected {
			t.Fatal(dir, got)
		}
		if err = os.Symlink(filepath.Join(dir, "r0001.json"), filepath.Join(dir, "r0002.json")); err != nil {
			t.Fatal(err)
		}
		if got := verify("runs/r0002.json"); got != "Evidence must be a contained regular file" {
			t.Fatal(got)
		}
		if err = os.Remove(alias); err != nil {
			t.Fatal(err)
		}
	}
}
