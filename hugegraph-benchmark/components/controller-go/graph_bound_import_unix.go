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
	"os/signal"
	"path/filepath"
	"syscall"
)

// The embedded caller supplies its own fetch transport. Only decline before
// schema preparation or Loader dispatch. A later compatibility request is
// restricted to the one job (or its existing acknowledgement).
func graphBoundImportCommand() int {
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	connected, disconnect := context.WithCancelCause(signals)
	defer disconnect(nil)
	work, abort := context.WithCancel(connected)
	defer abort()
	read := readWorkFrames(connected, func(error) { disconnect(ownerDisconnected) }, json.NewDecoder(os.Stdin), abort)
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	var req struct {
		Source             graphImportSource
		Directory, LeaseID string
		OwnerPID           int
		Minimum            json.Number
		State              json.RawMessage
	}
	if err := read(&req); err != nil {
		return 1
	}
	if !filepath.IsAbs(req.Directory) || req.LeaseID == "" || req.OwnerPID <= 0 {
		return writeSDKResult(out, nil, errors.New("Missing bound graph import lease"))
	}
	b, err := bindGraphWrites(req.Source, req.State, req.Directory, req.LeaseID, req.OwnerPID, req.Minimum)
	if err != nil {
		return writeSDKResult(out, json.RawMessage(`{"handled":false}`), nil)
	}
	fact := func(step, dest any) error {
		_, err := exchangeWorkflowFact(out.Encode, read, step, dest)
		return err
	}
	var ack struct{}
	if b.schema.Stage == "new" {
		if err := fact(map[string]string{"action": "schema-ready"}, &ack); err != nil {
			return writeSDKResult(out, nil, err)
		}
	}
	result, err := b.execute(work, func(op schemaRequest) ([]byte, error) {
		var reply []byte
		err := fact(map[string]any{"action": "schema-request", "request": op}, &reply)
		return reply, err
	}, func(name string, body json.RawMessage) error {
		if name == "snapshot.json" {
			if err := fact(map[string]any{"action": "snapshot", "body": body}, &ack); err != nil {
				return err
			}
		}
		return writeLeasedImport(req.Directory, req.LeaseID, req.OwnerPID, name, body)
	}, func(i int) (json.RawMessage, error) {
		// SDK callers may rotate credentials or environment variables while
		// the import is running. Only that dispatch needs their new environment.
		var runtime struct{ Inherited bool }
		if err := fact(map[string]string{"action": "loader-environment"}, &runtime); err != nil {
			return nil, err
		}
		if !runtime.Inherited {
			var receipt json.RawMessage
			err := fact(map[string]any{"action": "resolve-shard", "index": i, "job": b.jobs[i].job}, &receipt)
			return receipt, err
		}
		reply, err := b.load(work, i)
		if err != nil {
			return nil, err
		}
		if reply.Ack != nil {
			return jsJSON(reply.Ack)
		}
		if reply.Fault != nil {
			return nil, reply.Fault
		}
		if reply.File == nil && !reply.Aborted && reply.Compatibility != "job" && reply.Compatibility != "ack" {
			return nil, errors.New("Missing graph shard acknowledgement")
		}
		var receipt json.RawMessage
		err = fact(map[string]any{"action": "resolve-shard", "index": i, "job": b.jobs[i].job, "reply": reply}, &receipt)
		return receipt, err
	})
	var path *os.PathError
	if errors.As(err, &path) {
		err = fact(map[string]any{"action": "file-error", "fault": artifactIO(path.Op, path.Path, path.Err)}, &ack)
		if err == nil {
			err = errors.New("Missing graph file diagnostic")
		}
	}
	if err != nil {
		return writeSDKResult(out, nil, err)
	}
	raw, err := jsJSON(result)
	return writeSDKResult(out, raw, err)
}
