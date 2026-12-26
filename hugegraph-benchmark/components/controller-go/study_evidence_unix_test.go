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
)

func TestStudyExecutionLockRejectsExtraAndTamperedMembers(t *testing.T) {
	root := evidenceRoot{context.Background(), t.TempDir()}
	body := []byte("{}\n")
	files := []presetFile{lockedFile("execution.json", body)}
	lock := evRecord("schemaVersion kind planDigest files contentDigest", 1, "http-comparison-execution-lock", "test", files, evHash(files))
	plan := evidenceObject{"planDigest": "test", "budgets": evidenceObject{"maxTotalEvidenceBytes": float64(1 << 20)}}
	write := func(name string, content []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root.root, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(code string) {
		t.Helper()
		_, err := root.executionLock(plan)
		if (err == nil) != (code == "") || evCode(err, "") != code {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
	write("execution.json", body)
	write("execution.lock.json", lock)
	check("")
	write("execution.json", []byte("[]\n"))
	check("EXECUTION_FILE_DIGEST")
	write("execution.json", body)
	if err := os.Symlink("execution.json", filepath.Join(root.root, "extra")); err != nil {
		t.Fatal(err)
	}
	check("EVIDENCE_SYMLINK")
	if err := os.Remove(filepath.Join(root.root, "extra")); err != nil {
		t.Fatal(err)
	}
	write("extra", body)
	check("EXECUTION_INVENTORY")
}

func TestStudyModeRequiresExecutorAndCallerOnOneThread(t *testing.T) {
	const stack = `Full thread dump OpenJDK
"worker" #1 tid=0x01 nid=0x10
    at org.apache.hugegraph.api.gremlin.ForwardGremlinRestExecutor.post(Test.java:1)
    at org.apache.hugegraph.api.gremlin.GremlinAPI.post(Test.java:2)
JNI global refs: 40
`
	if _, err := parseModeStack([]byte(stack), "forward"); err != nil {
		t.Fatal(err)
	}
	for input, code := range map[string]string{stack + stack: "MODE_STACK_AMBIGUOUS", strings.Replace(stack, "Forward", "Embedded", 1): "MODE_STACK_MISMATCH", strings.Replace(stack, "Executor.post", "Executor.execute", 1): "MODE_STACK_CALL_ORDER", strings.Replace(stack, "JNI global", "partial", 1): "MODE_STACK_INCOMPLETE"} {
		if _, err := parseModeStack([]byte(input), "forward"); evCode(err, "") != code {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
}

func TestStudyResourcePrecisionChangeAndReset(t *testing.T) {
	a := evidenceObject{"cpu": "18446744073709551614", "lost": "1"}
	b := evidenceObject{"cpu": "18446744073709551615", "new": "1"}
	d, err := deltaCounters(a, b)
	if err != nil || !evSame(d, evidenceObject{"cpu": "1", "lost": nil, "new": nil}) {
		t.Fatal(d, err)
	}
	if _, err = deltaCounters(b, a); evCode(err, "") != "RESOURCE_COUNTER_RESET" {
		t.Fatal(err)
	}
	if _, err = resourceCounter("18446744073709551616"); evCode(err, "") != "RESOURCE_COUNTER_RANGE" {
		t.Fatal(err)
	}
	if _, err = resourceCounter(4.0); evCode(err, "") != "RESOURCE_INTEGER_PRECISION" {
		t.Fatal(err)
	}
	if _, err = evSpan("9007199254740993", "9007199254740992", 10, "reverse"); evCode(err, "") != "reverse" {
		t.Fatal(err)
	}
	if _, err = evNs(9007199254740992.0); evCode(err, "") != "UNSAFE_MONOTONIC_TIMESTAMP" {
		t.Fatal(err)
	}
}

func TestStudySingleObservationPreservesLowCountWithoutInference(t *testing.T) {
	key := evidenceObject{"caseId": "c", "loadId": "l", "repeat": 0.0}
	item := evidenceObject{"caseId": "c", "loadId": "l", "repeat": 0.0, "minimumObservations": 4.0, "kind": "goodput", "role": "descriptive", "valuePath": "rate", "id": "g"}
	plan := evidenceObject{"schemaVersion": 3.0, "comparison": "single-observation", "metricBindings": []any{item}}
	key["durationMs"], key["rate"], key["id"] = 500.0, 6.0, "run"
	report := &studyRaw{runs: []any{key}, stage: rawStageResult{observations: map[string]runAccounting{"run": {3, 540}}}}
	m, err := bindStudyMetrics(plan, report)
	if err != nil || m.unknown != 1 || string(m.inference.wire()) != "{}" || m.minimumMs != 540 {
		t.Fatal(m, err)
	}
	out := evDecode(m.quality)
	q := asObject(asList(out["metrics"])[0])
	if !evidenceNull(q, "value") || q["observedValue"] != 6.0 || q["observations"] != 3.0 || out["status"] != "unknown" {
		t.Fatal(q)
	}
	key["rate"] = 8.0
	if _, err := bindStudyMetrics(plan, report); evCode(err, "") != "HTTP_GOODPUT_ACCOUNTING" {
		t.Fatal(err)
	}
}
