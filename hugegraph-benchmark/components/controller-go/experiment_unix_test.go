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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExperimentWorkerIdentity(t *testing.T) {
	root := t.TempDir()
	id, _ := experimentKey("identity")
	dir := filepath.Join(root, "experiments", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	state := map[string]any{"schemaVersion": 1, "experimentId": id, "planDigest": strings.Repeat("b", 64),
		"createdAt": stamp, "updatedAt": stamp, "state": "running", "phase": "execute", "completedRuns": 0, "totalRuns": 1}
	if err := syncJSON(filepath.Join(dir, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	start, err := processStart(os.Getpid())
	if err != nil || start == "" {
		t.Fatalf("missing process identity: %v", err)
	}
	for _, tc := range []struct {
		start string
		alive bool
	}{{"", true}, {start, true}, {"previous process", false}} {
		owner := map[string]any{"pid": os.Getpid()}
		if tc.start != "" {
			owner["start"] = tc.start
		}
		if err := syncJSON(filepath.Join(dir, "worker.json"), owner); err != nil {
			t.Fatal(err)
		}
		got, ok := experimentSnapshot(root, id)
		if !ok || got["workerAlive"] != tc.alive || got["interrupted"] != !tc.alive {
			t.Fatalf("owner %v: %v", owner, got)
		}
	}
}
