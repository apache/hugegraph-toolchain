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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJVMStudyOptionalUnavailableAndBounded(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := evidenceRoot{context.Background(), base}
	j := jvmStudy{root: r, source: r, parsed: r}
	for _, enabled := range []bool{false, true} {
		if enabled {
			j.expected = evidenceObject{"settings": evidenceObject{"jvmObservation": evidenceObject{}}}
		}
		report, err := j.verify()
		if err != nil || !evidenceFields(evDecode(report), evidenceObject{"enabled": enabled, "status": "unavailable", "performanceAccepted": false, "parserRecomputed": false}) {
			t.Fatal(err, string(report))
		}
	}
	if err := os.WriteFile(filepath.Join(base, "plan.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.jvmBytes("plan.json", 1); evCode(err, "") != "JVM_MEMBER_BUDGET" {
		t.Fatal(err)
	}
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(other, "link")); err != nil {
		t.Fatal(err)
	}
	escaped := evidenceRoot{r.ctx, other}
	if _, err := escaped.jvmBytes("link/plan.json", 16); evCode(err, "") != "JVM_MEMBER_CONTAINMENT" {
		t.Fatal(err)
	}
}

func TestJVMStudyRejectsReplacedLibrariesAndMalformedClockEvidence(t *testing.T) {
	file := evidenceObject{"deviceMajor": 8.0, "deviceMinor": 16.0, "inode": "1000"}
	const row = "7f1234-7fa234 r-xp 000000 08:10 1000 /opt/jdk/lib/server/libjvm.so"
	if n, err := checkLoadedJVM([]byte(row), file); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for _, change := range []string{row + " (deleted)", strings.Replace(row, "1000", "1001", 1), strings.Replace(row, "08:10", "08:11", 1), strings.Replace(row, "r-xp", "r--p", 1)} {
		if _, err := checkLoadedJVM([]byte(change), file); err == nil {
			t.Fatal(change)
		}
	}
	if _, err := evOffsets("monotonic 0 1\nboottime 0 1000000000", "clock"); err == nil {
		t.Fatal("nanosecond overflow")
	}
	if _, err := jvmTimes(1.0); evCode(err, "") != "JVM_INTEGER_PRECISION" {
		t.Fatal(err)
	}
}
func TestJVMReplayParserEnforcesOutputAndTimeout(t *testing.T) {
	root := t.TempDir()
	fake := filepath.Join(root, "observer")
	t.Setenv("HGBENCH_PYTHON", fake)
	for _, tc := range []struct {
		script, code string
		timeout      time.Duration
	}{
		// Allow for launching a newly written executable on a loaded host.
		// Only the sleep case is meant to exhaust the deadline.
		{"exit 2", "", 5 * time.Second},
		{"while true; do printf '%3000s' x; done", "JVM_PARSER_OUTPUT_BUDGET", 5 * time.Second},
		{"exec /bin/sleep 10", "JVM_PARSER_TIMEOUT", 100 * time.Millisecond},
	} {
		if err := os.WriteFile(fake, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		err := replayJVMParser(context.Background(), root, tc.timeout)
		if evCode(err, "") != tc.code || (err == nil) != (tc.code == "") {
			t.Fatalf("%s: %v", tc.code, err)
		}
	}
}
