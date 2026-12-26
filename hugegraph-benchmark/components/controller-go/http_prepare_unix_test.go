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
	"os"
	"path/filepath"
	"testing"
)

func TestHTTPSnapshotRejectsChangedBoundInputBeforeExport(t *testing.T) {
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	attachment := filepath.Join(real, "target.txt")
	if err = os.WriteFile(attachment, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	sha, _, err := fileDigest(attachment)
	if err != nil {
		t.Fatal(err)
	}
	task, err := jsJSON(taskPlanDocument{1, "component-task", "snapshot", []string{program}, real, []string{attachment}, "database", 60000, 1000, 1048576})
	if err != nil {
		t.Fatal(err)
	}
	spec := httpSnapshot{Profile: json.RawMessage("{}"), TargetEvidence: json.RawMessage("{}"), Task: task}
	if err = os.WriteFile(attachment, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = spec.freeze(context.Background(), real, map[string]string{attachment: sha})
	var fault *configProblem
	if !errors.As(err, &fault) || fault.Code != "HTTP_SNAPSHOT_CHANGED" {
		t.Fatalf("unbound attachment: %v", err)
	}
	for _, name := range []string{"task.json", "task.source.json", "README.txt"} {
		if _, err := os.Stat(filepath.Join(real, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was published", name)
		}
	}
}
