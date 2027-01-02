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
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestRawSummaryKeepsEmptyGroupsAndPartialDenominator(t *testing.T) {
	input := json.RawMessage(`{"cases":["a","b"],"loads":["x","y"],"repeats":2,"rows":[{"caseId":"a","loadId":"x","correct":2,"p99":99},{"caseId":"a","loadId":"y","correct":1,"p99":3,"issues":["warmup:request-errors-or-wrong-answers"]},{"caseId":"b","loadId":"x","correct":0,"failed":3}]}`)
	s := summarizeRawHTTP(input, "partial")
	if !s.Handled || s.Correctness != "failed" || s.Accounting != "partial" || s.Verdict != "partial" || len(s.Repeats) != 4 {
		t.Fatal(s)
	}
	want := []missingHTTPRun{{"b", "y", 0}, {"a", "x", 1}, {"a", "y", 1}, {"b", "x", 1}, {"b", "y", 1}}
	if !reflect.DeepEqual(s.Missing, want) || s.Repeats[2].Range != nil || s.Repeats[3].Runs != 0 {
		t.Fatal(s)
	}
	for _, state := range []string{"complete", "partial", ""} {
		s := summarizeRawHTTP(json.RawMessage(`{"cases":["a"],"loads":["x"],"repeats":4,"rows":[{"caseId":"a","loadId":"x","correct":1,"p99":37},{"caseId":"a","loadId":"x","correct":1,"p99":5},{"caseId":"a","loadId":"x","correct":1,"p99":null}]}`), state)
		if !s.Handled || s.Repeats[0].Runs != 3 || *s.Repeats[0].Range != [2]float64{5, 37} {
			t.Fatal(s)
		}
		if (s.Correctness == "unknown") != (state == "partial") || (len(s.Missing) == 0) != (state == "") {
			t.Fatal(s)
		}
	}
}

func TestRawReaderUsesOnePinnedInventoryForMultipleRuns(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r, s := fixtureTrace(t)
	content, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var files []json.RawMessage
	for _, name := range []string{"profile.json", "target-evidence.json", "implementation.json", "traces/r0001.ndjson", "traces/r0002.ndjson"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
		// Include number spellings and ignored extension fields accepted by old JS locks.
		files = append(files, []byte(fmt.Sprintf(`{"path":%q,"bytes":%d.0,"sha256":"%x","BYTES":0}`, name, len(content), sha256.Sum256(content))))
	}
	manifest := map[string]any{"schemaVersion": 3, "kind": "http-raw-evidence", "files": files, "execution": map[string]any{"state": "partial", "reason": "cancelled", "plannedRuns": 3}, "partialFiles": []string{}, "Execution": map[string]any{"state": "complete"}}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "raw.lock.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	in, send := io.Pipe()
	out, take := io.Pipe()
	t.Cleanup(func() { send.Close(); in.Close(); out.Close(); take.Close() })
	done := make(chan int, 1)
	go func() { done <- rawHTTPAnalysisCommand(root, in, take); take.Close() }()
	dec, enc := json.NewDecoder(out), json.NewEncoder(send)
	ask := func(frame any, dest any) {
		t.Helper()
		if e := enc.Encode(frame); e != nil {
			t.Fatal(e)
		}
		if e := dec.Decode(dest); e != nil {
			t.Fatal(e)
		}
	}
	var inv rawInventoryReply
	ask(map[string]string{"action": "inventory"}, &inv)
	if !inv.Handled || len(inv.Manifest) == 0 || inv.Problem != "" {
		t.Fatal(inv)
	}
	// Neither a later manifest replacement nor caller-supplied digest overrides
	// can admit modified trace bytes into the current report.
	if err = os.WriteFile(filepath.Join(root, "raw.lock.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"r0001", "r0002"} {
		var reply struct {
			Handled bool
			Problem string
			Phases  map[string]struct{ Correct int }
		}
		ask(map[string]any{"action": "trace", "id": id, "settings": r.plan}, &reply)
		if !reply.Handled || reply.Problem != "" || reply.Phases["measurement"].Correct != 1 {
			t.Fatal(reply)
		}
	}
	s["bytes"] = float64(11)
	changed, _ := json.Marshal(s)
	if err = os.WriteFile(filepath.Join(root, "traces/r0002.ndjson"), changed, 0600); err != nil {
		t.Fatal(err)
	}
	r.plan.SHA256 = fmt.Sprintf("%x", sha256.Sum256(changed))
	var bad traceReply
	ask(map[string]any{"action": "trace", "id": "r0002", "settings": r.plan}, &bad)
	if bad.Problem != "Evidence hash mismatch: traces/r0002.ndjson" {
		t.Fatal(bad)
	}
	var summary analysisSummary
	ask(map[string]any{"action": "summary", "settings": map[string]any{"cases": []string{"a"}, "loads": []string{"x"}, "repeats": 3}}, &summary)
	if summary.Verdict != "partial" || summary.Correctness != "unknown" || len(summary.Missing) != 3 {
		t.Fatal(summary)
	}
	send.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reader retained after caller disconnected")
	}
}
