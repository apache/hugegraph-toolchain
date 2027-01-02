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
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the real control pipe, task state and cancellation mailbox. The
// test writes the worker's terminal state only after seeing its cancellation.
func TestThroughputFollowDisconnectAndCancel(t *testing.T) {
	for _, mode := range []string{"abort", "deadline", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			id := "task-0123456789abcdef"
			task := filepath.Join(root, "tasks", id)
			if err := os.MkdirAll(task, 0700); err != nil {
				t.Fatal(err)
			}
			state := map[string]any{"taskId": id, "state": "running", "phase": "execute", "schemaVersion": 1, "planDigest": strings.Repeat("a", 64), "dispatched": true, "error": nil, "effect": "none", "processExitCode": nil, "createdAt": nowISO(), "updatedAt": nowISO()}
			save := func() {
				t.Helper()
				if err := syncJSON(filepath.Join(task, "state.json"), state); err != nil {
					t.Fatal(err)
				}
			}
			save()
			ir, iw := io.Pipe()
			or, ow := io.Pipe()
			defer ir.Close()
			defer iw.Close()
			defer or.Close()
			defer ow.Close()
			done := make(chan error, 1)
			go func() { err := throughputProgressProtocol("", ir, ow); ow.Close(); done <- err }()
			in, out := json.NewDecoder(or), json.NewEncoder(iw)
			send := func(v any) {
				t.Helper()
				if err := out.Encode(v); err != nil {
					t.Fatal(err)
				}
			}
			receive := func() progressReply {
				t.Helper()
				var reply progressReply
				if err := in.Decode(&reply); err != nil {
					t.Fatal(err)
				}
				if reply.Issue != nil || reply.File != nil {
					t.Fatalf("unexpected reply: %+v", reply)
				}
				return reply
			}
			directory := filepath.Join(root, "attempt")
			start := time.Now().UnixMilli()
			if mode == "deadline" {
				start -= 60000
			}
			send(map[string]any{"taskRoot": root, "directory": directory, "startedAtMs": start, "inputSha256": strings.Repeat("b", 64), "profile": map[string]any{}, "preview": map[string]any{"cases": []string{"a"}, "budgetMs": 60000, "cleanupReserveMs": 5000}})
			receive()
			send(map[string]any{"action": "stage-planned", "entry": map[string]string{"label": "explore-a", "status": "preparing"}})
			receive()
			send(map[string]string{"action": "stage-started", "label": "explore-a", "taskId": id, "rawDirectory": "raw-a"})
			receive()
			send(map[string]any{"action": "follow-child", "cancelled": mode != "deadline"})
			until := time.Now().Add(3 * time.Second)
			var cancel map[string]any
			for time.Now().Before(until) {
				bytes, err := os.ReadFile(filepath.Join(task, "cancel.json"))
				if err == nil {
					if err = json.Unmarshal(bytes, &cancel); err != nil {
						t.Fatal(err)
					}
					break
				}
				if !os.IsNotExist(err) {
					t.Fatal(err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if cancel["taskId"] != id {
				t.Fatal("missing cancellation for the acknowledged child")
			}
			if mode != "disconnect" {
				state["state"], state["phase"] = "cancelled", "finished"
				save()
				if got := receive().ChildState; got != "cancelled" {
					t.Fatalf("child state %q", got)
				}
			}
			iw.Close()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("closed owner pipe did not release the waiter")
			}
			receipt, err := os.ReadFile(filepath.Join(directory, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			var stage struct{ ActiveTask, Status string }
			if err = json.Unmarshal(receipt, &stage); err != nil || stage.ActiveTask != id || stage.Status != "running" {
				t.Fatalf("lost the last acknowledgement: %s", receipt)
			}
		})
	}
}

// Place the worker's last atomic write between the state and owner reads.
func TestTaskExitDuringSnapshot(t *testing.T) {
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	const id = "task-0123456789abcdef"
	scope := taskLookupScope{host, dir, id}
	worker := taskWorker{dir: dir, state: taskState{
		SchemaVersion: 1, TaskID: id, Digest: strings.Repeat("a", 64), Created: nowISO(),
		State: "running", Phase: "seal", Effect: "none", Dispatched: true,
	}}
	if err := worker.persist(); err != nil {
		t.Fatal(err)
	}
	state, updated, err := scope.readState(dir)
	if err != nil {
		t.Fatal(err)
	}
	worker.state.State, worker.state.Phase = "cancelled", "finished"
	if err := worker.persist(); err != nil {
		t.Fatal(err)
	}
	owner := map[string]any{"pid": os.Getpid(), "host": host, "start": "previous-process", "token": "00000000-0000-0000-0000-000000000000"}
	if err := syncJSON(filepath.Join(dir, "owner.json"), owner); err != nil {
		t.Fatal(err)
	}
	got, err := scope.observeState(dir, state, updated)
	if err != nil || got["state"] != "cancelled" || got["terminal"] != true || got["interrupted"] != false {
		t.Fatalf("snapshot after cancellation: %#v, %v", got, err)
	}
}
