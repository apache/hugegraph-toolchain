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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMeasuredChildReceivesRegisteredArgumentsAndOnlyItsDeclaredEnvironment(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"requests", "runs", "traces"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	program := filepath.Join(dir, "fixture engine")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$7"
printf '%s\n' "$PATH" "$LANG" "$LC_ALL" "$GOMAXPROCS" "$GOGC" "$GOMEMLIMIT" "$GODEBUG" "$HGBENCH_TEST_ALLOWED" "${HGBENCH_TEST_UNRELATED-unset}" >> "$7"
printf 'A\000B\377'
`
	if err := os.WriteFile(program, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HGBENCH_TEST_ALLOWED", "declared-value")
	t.Setenv("HGBENCH_TEST_UNRELATED", "private-value")
	var p measurementProfile
	p.SchemaVersion = 2
	p.Executor.Engine = "go-http-v1"
	p.Executor.Binary.Path = program
	p.Executor.Gomaxprocs = 2
	p.Executor.HostIdentityGate = true
	p.AuthorizationEnv = "HGBENCH_TEST_ALLOWED"
	var frames bytes.Buffer
	e := measurementExecution{Directory: dir}
	if fault := e.runChild(context.Background(), p, "r0001", json.NewEncoder(&frames)); fault != nil {
		t.Fatal(fault)
	}
	output := filepath.Join(dir, "runs", "r0001.json")
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "--request", filepath.Join(dir, "requests", "r0001.json"), "--trace", filepath.Join(dir, "traces", "r0001.ndjson"), "--output", output, "--identity-gate", output + ".identity", "/usr/bin:/bin", "C", "C", "2", "100", "off", "", "declared-value", "unset"}
	if !reflect.DeepEqual(strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"), want) {
		t.Fatalf("child invocation differed: %q", got)
	}
	var frame struct {
		Bytes []byte `json:"$stdout"`
	}
	if err = json.NewDecoder(&frames).Decode(&frame); err != nil || !bytes.Equal(frame.Bytes, []byte{'A', 0, 'B', 255}) {
		t.Fatalf("stdout %v error %v", frame.Bytes, err)
	}
}

func TestMeasuredChildPreservesExitAndSignalDiagnostics(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "fixture")
	for _, tc := range []struct{ source, want string }{{"exit 17", "runner exited 17 (null)"}, {"kill -TERM $$", "runner exited null (SIGTERM)"}} {
		if err := os.WriteFile(program, []byte("#!/bin/sh\n"+tc.source+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		e := measurementExecution{Directory: dir, Component: dir, Node: program}
		var frames bytes.Buffer
		fault := e.runChild(context.Background(), measurementProfile{}, "r0001", json.NewEncoder(&frames))
		if fault == nil || fault.Message != tc.want {
			t.Fatalf("child failure: %#v", fault)
		}
	}
}
