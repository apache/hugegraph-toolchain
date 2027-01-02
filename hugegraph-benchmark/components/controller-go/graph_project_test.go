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
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestGraphProjectPartialAndDisconnectedStage(t *testing.T) {
	for _, name := range []string{"partial", "stage-disconnected", "finish-disconnected", "wrong-finish", "no-snapshot"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			var requests, replies bytes.Buffer
			in := json.NewEncoder(&requests)
			send := func(v any) {
				t.Helper()
				if err := in.Encode(v); err != nil {
					t.Fatal(err)
				}
			}
			send(graphProjectPlan{Out: dir, Dataset: dir, ScaleFactor: 1, Preset: "both", Prepared: true, Identity: json.RawMessage(`{"kind":"fixture"}`)})
			importReceipt := json.RawMessage(`{"snapshot":"快照.json","coverage":{"minimum":0.95}}`)
			measureReceipt := json.RawMessage(`{"status":"partial","incomplete":["shortest"],"performanceAccepted":false}`)
			if name == "no-snapshot" {
				send(struct{}{})
			} else {
				send(importReceipt)
				send(struct{}{}) // profile prepared
				if name != "stage-disconnected" {
					send(measureReceipt)
				}
				if name == "partial" {
					send(map[string]string{"status": "partial"})
				}
				if name == "wrong-finish" {
					send(map[string]string{"status": "completed"})
				}
			}
			path := filepath.Join(dir, "project-result.json")
			previous := []byte("previous result\n")
			if err := os.WriteFile(path, previous, 0600); err != nil {
				t.Fatal(err)
			}
			err := graphProjectSchedule(&requests, &replies)
			disconnected := name == "stage-disconnected" || name == "finish-disconnected"
			if disconnected && !errors.Is(err, io.EOF) || !disconnected && err != nil {
				t.Fatal(err)
			}
			var actions []string
			var result json.RawMessage
			for d := json.NewDecoder(&replies); ; {
				var step struct {
					Action, Preset, Status string
					Result                 json.RawMessage
				}
				if err := d.Decode(&step); errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				if step.Action == "measure" && step.Preset != "quick" || step.Action == "finish" && step.Status != "partial" {
					t.Fatalf("unexpected stage: %+v", step)
				}
				actions = append(actions, step.Action)
				result = step.Result
			}
			expected := []string{"import-by-acknowledgements", "prepare-graph-profile", "measure"}
			want := previous
			switch name {
			case "no-snapshot":
				expected = []string{"import-by-acknowledgements", "error"}
			case "finish-disconnected":
				expected = append(expected, "finish")
			case "wrong-finish":
				expected = append(expected, "finish", "error")
			case "partial":
				expected = append(expected, "finish", "done")
				graphPath, _ := jsJSON(filepath.Join(dir, "graph.json"))
				want = []byte(`{"status":"partial","scaleFactor":1,"graphProfile":` + string(graphPath) + `,"imported":` + string(importReceipt) + `,"reports":[` + string(measureReceipt) + `],"performanceAccepted":false}` + "\n")
				if !bytes.Equal(result, want[:len(want)-1]) {
					t.Fatalf("returned receipt differs: %s", result)
				}
			}
			if !reflect.DeepEqual(expected, actions) {
				t.Fatalf("unexpected stages %v", actions)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("project result %q: %v", got, err)
			}
		})
	}
}

func TestGraphProjectRejectsChangedBindingBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	bound := graphProjectPlan{Out: dir, Dataset: dir, Preset: "quick", BudgetMs: 2000, ScaleFactor: 1, Prepared: true}
	changed := bound
	changed.Preset = "both"
	changed.Identity = json.RawMessage(`{"kind":"fixture"}`)
	var request, response bytes.Buffer
	if err := json.NewEncoder(&request).Encode(changed); err != nil {
		t.Fatal(err)
	}
	err := exchangeGraphProject(json.NewDecoder(&request), json.NewEncoder(&response), &graphProjectResponse{inputs: &graphProjectInputs{Plan: bound}})
	if err != nil {
		t.Fatal(err)
	}
	var step struct{ Action, Message string }
	if err := json.Unmarshal(response.Bytes(), &step); err != nil || step.Action != "error" || step.Message != "Graph project plan changed before execution" {
		t.Fatalf("unexpected response: %s", response.Bytes())
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("workspace changed before agreement: %v (%v)", entries, err)
	}
}

func TestProjectDoesNotRestartBudgetForAnotherWorkload(t *testing.T) {
	for _, stage := range []string{"prepare-dataset", "import-by-acknowledgements", "measure"} {
		t.Run(stage, func(t *testing.T) {
			var steps bytes.Buffer
			ack := bytes.NewBufferString(`{}`)
			w := projectWire(json.NewDecoder(ack), json.NewEncoder(&steps))
			w.deadline = time.Now().Add(2 * time.Second)
			if err := w.ask(stage, "quick", nil, &struct{}{}); err != nil {
				t.Fatal(err)
			}
			var first struct {
				Action   string
				BudgetMs int64
			}
			if err := json.Unmarshal(steps.Bytes(), &first); err != nil || first.Action != stage || first.BudgetMs <= 0 || first.BudgetMs > 2000 {
				t.Fatalf("invalid child budget: %s", steps.Bytes())
			}
			steps.Reset()
			ack = bytes.NewBufferString(`{"$failure":{"code":"INTERNAL_ERROR","message":"TimeoutError: The operation was aborted due to timeout","exitCode":6}}`)
			w = projectWire(json.NewDecoder(ack), json.NewEncoder(&steps))
			w.deadline = time.Now().Add(-time.Millisecond)
			err := w.ask(stage, "quick", nil, &struct{}{})
			var f *workflowFault
			if !errors.As(err, &f) || !f.fromAdapter || steps.String() != "{\"action\":\"project-expired\"}\n" {
				t.Fatalf("dispatched expired stage: %s (%v)", steps.Bytes(), err)
			}
		})
	}
}

func TestProjectChecksDatasetScaleBeforeImport(t *testing.T) {
	dataset := t.TempDir()
	manifest := `{"schemaVersion":1,"kind":"graph-dataset","prepared":"prepared/prepare-manifest.json","reference":"reference.json","scaleFactor":100,"vertices":1,"edges":1,"artifacts":{}}`
	if err := os.WriteFile(filepath.Join(dataset, "dataset.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	p := graphProjectPlan{Dataset: dataset, ScaleFactor: 10}
	// A canonical header needs no adapter request, target query or shard read.
	var steps bytes.Buffer
	w := projectWire(json.NewDecoder(bytes.NewReader(nil)), json.NewEncoder(&steps))
	var f *workflowFault
	if err := p.checkDataset(w); !errors.As(err, &f) || f.Code != "GRAPH_SCALE" {
		t.Fatal(err)
	}
	p.ScaleFactor = 100
	if err := p.checkDataset(w); err != nil || steps.Len() != 0 {
		t.Fatalf("unexpected metadata fetch %s (%v)", steps.Bytes(), err)
	}
}

func TestReusedProjectReportPreservesParsedState(t *testing.T) {
	raw := json.RawMessage(`{"z":-0,"reportHtml":"old","012":"other","9":2,"a":[1.00,1e400,9007199254740993,"\u7532",{"last":false,"3":1,"1":0,"last":true}],"2":3,"z":4,"reused":false,"reportJson":"old"}`)
	dir := t.TempDir()
	got, ok := reusedProjectReport(raw, dir)
	htmlName, _ := jsJSON(filepath.Join(dir, "report", "report.html"))
	jsonName, _ := jsJSON(filepath.Join(dir, "report", "report.json"))
	want := `{"2":3,"9":2,"z":4,"reportHtml":` + string(htmlName) + `,"012":"other","a":[1,null,9007199254740992,"甲",{"1":0,"3":1,"last":true}],"reused":true,"reportJson":` + string(jsonName) + `}`
	if !ok || string(got) != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if _, ok := reusedProjectReport(json.RawMessage(`{"a":"\ud800"}`), dir); ok {
		t.Fatal("lost a UTF-16 code unit")
	}
}
