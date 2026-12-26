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
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestImportCheckpointsRequireOriginalLease(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, ".import.lock")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := json.Marshal(importOwner{os.Getpid(), host})
	if err := os.WriteFile(marker, owner, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	token := importMarkerID(info)
	for _, tt := range []struct {
		token string
		pid   int
		allow bool
	}{{"stale", os.Getpid(), false}, {token, os.Getpid() + 1, false}, {token, os.Getpid(), true}} {
		err := writeLeasedImport(dir, tt.token, tt.pid, "state.json", json.RawMessage(`{"stage":"load"}`))
		if (err == nil) != tt.allow {
			t.Fatalf("allow=%v error=%v", tt.allow, err)
		}
		if !tt.allow {
			if _, err := os.Lstat(filepath.Join(dir, "state.json")); !os.IsNotExist(err) {
				t.Fatal("stale lease published a checkpoint")
			}
		}
	}
}

func TestGraphStateRetainsExtensionBytesAndOrder(t *testing.T) {
	const raw = `{"stage":"load","\ud800":{"nested":2},"current":0,"\ud801":"\udfff"}`
	s, err := readGraphState(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	s.set("stage", "completed")
	s.set("current", nil)
	s.set("snapshot", "/tmp/snapshot.json")
	if got := string(s.wire()); got != `{"stage":"completed","\ud800":{"nested":2},"current":null,"\ud801":"\udfff","snapshot":"/tmp/snapshot.json"}` {
		t.Fatal(got)
	}
}

func TestGraphBindingRejectsReplacedLeaseBeforePublication(t *testing.T) {
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	marker, _ := json.Marshal(importOwner{os.Getpid(), host})
	if err := os.WriteFile(filepath.Join(dir, ".import.lock"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	plan := graphImportBinding{Out: dir, LeaseID: "prior-marker", OwnerPID: os.Getpid(), Scale: 1,
		Target:  json.RawMessage(`{"origin":"http://localhost","host":"http://localhost","port":80,"graph":"test","graphSpace":"DEFAULT"}`),
		Minimum: json.RawMessage("0.95"), Tuning: json.RawMessage("{}"), AuthorizationEnv: json.RawMessage("null")}
	input, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := graphBindingSchedule(bytes.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	var step struct{ Action, Code string }
	if json.Unmarshal(output.Bytes(), &step) != nil || step.Action != "error" || step.Code != "GRAPH_IMPORT_LOCK" {
		t.Fatal(output.String())
	}
	for _, name := range []string{"component.json", "loader.json", "state.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("wrote %s after losing ownership", name)
		}
	}
}

func TestProjectResumesWithBoundFilesAndOnlyPublishesWithOriginalLease(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(file, []byte("旧 profile\n"), 0600); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, "windows.json")
	if err := os.WriteFile(settings, []byte("windows\n"), 0600); err != nil {
		t.Fatal(err)
	}
	digest, _, _ := fileDigest(file)
	windowDigest, _, _ := fileDigest(settings)
	pid := os.Getpid()
	lease, err := changeImportLock(dir, pid, true, "")
	if err != nil || !lease.Handled {
		t.Fatalf("lease: %v, %v", lease, err)
	}
	var ack, steps bytes.Buffer
	if err := json.NewEncoder(&ack).Encode(map[string]any{"existing": true, "ownerPID": pid, "leaseId": lease.ID}); err != nil {
		t.Fatal(err)
	}
	p := graphProjectPlan{Out: dir, Dataset: "dataset", Preset: "quick", Resume: true, Workspace: &graphProjectSources{
		Config: json.RawMessage(`{"kind":"fixture","label":"甲&乙"}`), Profile: file, Settings: settings, LoaderHome: "loader"}}
	w := projectWire(json.NewDecoder(&ack), json.NewEncoder(&steps))
	if err := p.open(w); err != nil {
		t.Fatal(err)
	}
	want := `{"config":{"kind":"fixture","label":"甲&乙"},"profile":"` + digest + `","settings":"` + windowDigest + `","dataset":"dataset","loaderHome":"loader","preset":"quick"}`
	if !p.Existing || string(p.Identity) != want || steps.String() != "{\"action\":\"workspace\",\"existing\":true}\n" {
		t.Fatalf("identity %s, steps %s", p.Identity, steps.String())
	}
	old := json.RawMessage(`{"previous":true}`)
	if err := p.publish("project-result.json", old); err != nil {
		t.Fatal(err)
	}
	if _, err := changeImportLock(dir, pid, false, lease.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := changeImportLock(dir, pid, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.checkLease(); err == nil {
		t.Fatal("lost owner admitted another stage")
	}
	if err := p.publish("project-result.json", json.RawMessage(`{}`)); err == nil {
		t.Fatal("lost owner published")
	}
	saved, err := os.ReadFile(filepath.Join(dir, "project-result.json"))
	if err != nil || string(saved) != string(old)+"\n" {
		t.Fatalf("lost prior result: %s (%v)", saved, err)
	}
}
