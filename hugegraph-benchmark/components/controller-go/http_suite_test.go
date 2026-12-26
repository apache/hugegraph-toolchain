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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMaterializedSuiteRecomputesAnswersAfterReseal(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(filepath.Join("..", "..", "benchmarks", "http-serving-v0.1"))); err != nil {
		t.Fatal(err)
	}
	read := func(name string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		return obj
	}
	write := func(name string, obj any) []byte {
		t.Helper()
		raw, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	answers := read("answers.json")
	rows := answers["cases"].([]any)
	rows[0].(map[string]any)["resultRows"] = 2
	raw := write("answers.json", answers)
	if _, err := materializeHTTPSuite(root); err == nil || err.Error() != "HTTP suite file mismatch: answers.json" {
		t.Fatalf("unsealed answers: %v", err)
	}
	lock := read("bundle.lock.json")
	for _, v := range lock["files"].([]any) {
		member := v.(map[string]any)
		if member["path"] == "answers.json" {
			member["bytes"] = len(raw)
			member["sha256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
	}
	write("bundle.lock.json", lock)
	if _, err := materializeHTTPSuite(root); err == nil || err.Error() != "HTTP suite answer/identity mismatch" {
		t.Fatalf("resealed answers: %v", err)
	}
}
