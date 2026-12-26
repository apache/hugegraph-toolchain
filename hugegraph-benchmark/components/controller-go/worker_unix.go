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
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

type taskState struct {
	SchemaVersion int             `json:"schemaVersion"`
	TaskID        string          `json:"taskId"`
	Digest        string          `json:"planDigest"`
	State         string          `json:"state"`
	Phase         string          `json:"phase"`
	Created       string          `json:"createdAt"`
	Updated       string          `json:"updatedAt"`
	Dispatched    bool            `json:"dispatched"`
	Effect        string          `json:"effect"`
	Exit          *int            `json:"processExitCode"`
	Error         *taskDiagnostic `json:"error"`
}

// Direct workers can observe reparenting without another system process.
// A compatibility launcher binds the long-lived owner's start identity too.
type foregroundTaskOwner struct {
	PID   int    `json:"pid"`
	Start string `json:"start,omitempty"`
}
type taskLaunch struct {
	Token      string               `json:"token"`
	Foreground *foregroundTaskOwner `json:"foreground,omitempty"`
}
type taskWorker struct {
	foreground     *foregroundTaskOwner
	nextOwnerCheck time.Time
	dir            string
	state          taskState
	sequence       int
}

func (e *processError) Error() string { return e.Message }
func nowISO() string                  { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func readBoundedJSON(path string, limit int64, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return fmt.Errorf("invalid metadata file %s", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("metadata exceeds limit: %s", path)
	}
	return json.Unmarshal(raw, dst)
}
func (w *taskWorker) persist() error {
	w.state.Updated = nowISO()
	return syncJSON(filepath.Join(w.dir, "state.json"), &w.state)
}
func (w *taskWorker) event(kind string, data any) error {
	f, err := os.OpenFile(filepath.Join(w.dir, "events.ndjson"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	w.sequence++
	err = json.NewEncoder(f).Encode(map[string]any{"schemaVersion": 1, "taskId": w.state.TaskID, "sequence": w.sequence, "at": nowISO(), "type": kind, "data": data})
	if err != nil {
		return err
	}
	return f.Sync()
}

type frozenCommand struct {
	Digest string          `json:"digest"`
	Plan   json.RawMessage `json:"plan"`
	Effect string          `json:"effect"`
}

func (w *taskWorker) preflight(ctx context.Context, dist string) (frozenCommand, error) {
	var files []struct{ Path, SHA256 string }
	var frozen frozenCommand
	if err := readBoundedJSON(filepath.Join(w.dir, "controller.json"), 8<<20, &files); err != nil {
		return frozen, err
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return frozen, err
		}
		sum, _, err := fileDigestContext(ctx, f.Path)
		if err != nil {
			return frozen, err
		}
		if sum != f.SHA256 {
			return frozen, &processError{"CONTROLLER_CHANGED", "Controller changed after submission"}
		}
	}
	var original json.RawMessage
	if err := readBoundedJSON(filepath.Join(w.dir, "plan.json"), 8<<20, &original); err == nil {
		verified, handled, err := parseFrozen(ctx, original, true)
		if handled {
			if err == nil && verified.Digest != w.state.Digest {
				err = &processError{"PLAN_DIGEST_MISMATCH", "Frozen task changed"}
			}
			return verified, err
		}
	}
	// Preserve the original schema/diagnostic contract for inputs the native
	// decoder cannot represent (for example a non-scalar filesystem path).
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	cmd := exec.CommandContext(ctx, node, filepath.Join(dist, "legacy-cli.js"), "__verify-task", w.dir)
	raw, err := cmd.Output()
	var reply struct {
		OK    bool
		Data  frozenCommand
		Error *processError
	}
	if decodeErr := json.Unmarshal(raw, &reply); decodeErr != nil {
		if err != nil {
			return frozen, err
		}
		return frozen, decodeErr
	}
	if reply.Error != nil {
		return frozen, reply.Error
	}
	if err != nil {
		return frozen, err
	}
	if !reply.OK || reply.Data.Digest != w.state.Digest || len(reply.Data.Plan) == 0 {
		return frozen, &processError{"PLAN_DIGEST_MISMATCH", "Frozen task changed"}
	}
	return reply.Data, nil
}

func guardedComponent(ctx context.Context, mode, path string, plan json.RawMessage) (processResult, error) {
	var result processResult
	bin, err := os.Executable()
	if err != nil {
		return result, err
	}
	cmd := exec.Command(bin, mode, path)
	in, err := cmd.StdinPipe()
	if err != nil {
		return result, err
	}
	defer in.Close()
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		return result, err
	}
	// Worker death closes the pipe in the kernel. The independent guardian
	// persists the process outcome even if this worker cannot seal the task.
	done := make(chan struct{})
	defer close(done)
	go func() {
		if _, err := in.Write(append(plan, '\n')); err != nil {
			in.Close()
			return
		}
		select {
		case <-ctx.Done():
			fmt.Fprintln(in, "cancel")
			in.Close()
		case <-done:
		}
	}()
	if err = cmd.Wait(); err != nil || json.Unmarshal(out.Bytes(), &result) != nil {
		return result, &processError{"GUARDIAN_LOST", "Guardian ended without a result; inspect component and target before any retry"}
	}
	return result, nil
}

// Keep all state writes on the worker goroutine. A cancellation or a failed
// heartbeat cancels the current phase, then waits for its cleanup.
type watchedWorker interface {
	cancelled() error
	persist() error
}

func watch[T any](w watchedWorker, parent context.Context, work func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	type outcome struct {
		value T
		err   error
	}
	done := make(chan outcome, 1)
	go func() { v, err := work(ctx); done <- outcome{v, err} }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	next := time.Now().Add(time.Second)
	var failure error
	for {
		select {
		case o := <-done:
			if failure != nil {
				return o.value, failure
			}
			return o.value, o.err
		case <-tick.C:
			if err := w.cancelled(); err != nil {
				cancel()
			}
			if failure == nil && !time.Now().Before(next) {
				failure = w.persist()
				if failure != nil {
					cancel()
				}
				next = time.Now().Add(time.Second)
			}
		}
	}
}
func (w *taskWorker) cancelled() error {
	if owner := w.foreground; owner != nil {
		lost := false
		if owner.Start == "" {
			lost = os.Getppid() != owner.PID
		} else if !time.Now().Before(w.nextOwnerCheck) {
			start, err := processStart(owner.PID)
			if err != nil {
				return err
			}
			lost = start != owner.Start
			if !lost {
				w.nextOwnerCheck = time.Now().Add(time.Second)
			}
		}
		if lost {
			return &processError{"CANCELLED", "Foreground throughput controller exited"}
		}
	}
	_, err := os.Stat(filepath.Join(w.dir, "cancel.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		return &processError{"CANCELLED", "Cancellation requested"}
	}
	return err
}
func (w *taskWorker) execute(ctx context.Context, dist, host string) error {
	w.state.State, w.state.Phase = "running", "preflight"
	if err := w.persist(); err != nil {
		return err
	}
	if err := w.event("started", map[string]any{"host": host, "pid": os.Getpid()}); err != nil {
		return err
	}
	frozen, err := watch(w, ctx, func(ctx context.Context) (frozenCommand, error) { return w.preflight(ctx, dist) })
	if ctx.Err() != nil {
		return &processError{"CANCELLED", "Cancelled before dispatch"}
	}
	if cancelErr := w.cancelled(); cancelErr != nil {
		return cancelErr
	}
	if err != nil {
		return err
	}
	w.state.Dispatched, w.state.Phase = true, "execute"
	if frozen.Effect != "read-only" {
		w.state.Effect = "unknown"
	}
	if err = w.persist(); err != nil {
		return err
	}
	if err = w.event("dispatch-intent", map[string]any{"planDigest": frozen.Digest, "effect": frozen.Effect}); err != nil {
		return err
	}
	result, err := watch(w, ctx, func(ctx context.Context) (processResult, error) {
		return guardedComponent(ctx, "__guard", w.dir, frozen.Plan)
	})
	if err != nil {
		return err
	}
	w.state.Exit = result.ExitCode
	if !result.Dispatched {
		w.state.Dispatched = false
		w.state.Effect = "none"
	}
	if result.Error != nil {
		return result.Error
	}
	return nil
}
func (w *taskWorker) finish(runErr error) error {
	final := "completed"
	if runErr != nil {
		final = "failed"
		w.state.Error = failedSubmit(runErr).Error
		if w.state.Error.Code == "CANCELLED" {
			final = "cancelled"
		}
	}
	w.state.State, w.state.Phase = "running", "seal"
	if err := w.persist(); err != nil {
		return err
	}
	if err := syncJSON(filepath.Join(w.dir, "outcome.json"), map[string]any{"state": final, "processExitCode": w.state.Exit, "error": w.state.Error, "effect": w.state.Effect, "benchmarkValid": false, "finishedAt": nowISO()}); err != nil {
		return err
	}
	if err := w.event("finished", map[string]any{"state": final, "error": w.state.Error}); err != nil {
		return err
	}
	var files []map[string]any
	for _, name := range []string{"plan.json", "controller.json", "submission.json", "events.ndjson", "stdout.log", "stderr.log", "process-result.json", "outcome.json"} {
		sum, size, err := fileDigest(filepath.Join(w.dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		files = append(files, map[string]any{"path": name, "bytes": size, "sha256": sum})
	}
	if err := syncJSON(filepath.Join(w.dir, "evidence.json"), map[string]any{"schemaVersion": 1, "taskId": w.state.TaskID, "files": files}); err != nil {
		return err
	}
	w.state.State, w.state.Phase = final, "finished"
	return w.persist()
}

var taskIDPattern = regexp.MustCompile("^task-[a-f0-9-]{16,64}$")

func workTask(dist, root, id, token string) error {
	if !taskIDPattern.MatchString(id) {
		return fmt.Errorf("invalid task ID")
	}
	w := taskWorker{dir: filepath.Join(root, "tasks", id)}
	var launch taskLaunch
	if err := readBoundedJSON(filepath.Join(w.dir, "launch.json"), 65536, &launch); err != nil {
		return err
	}
	if launch.Foreground != nil && launch.Foreground.PID <= 0 {
		return fmt.Errorf("invalid foreground task owner")
	}
	w.foreground = launch.Foreground
	if token == "" || token != launch.Token {
		return fmt.Errorf("worker does not own this submission")
	}
	if err := os.Mkdir(filepath.Join(w.dir, ".worker-lock"), 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	if err := readBoundedJSON(filepath.Join(w.dir, "state.json"), 65536, &w.state); err != nil {
		return err
	}
	if w.state.TaskID != id || w.state.State != "queued" {
		return fmt.Errorf("unexpected initial task state")
	}
	start, err := processStart(os.Getpid())
	if err != nil {
		return err
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	if err = syncJSON(filepath.Join(w.dir, "owner.json"), map[string]any{"pid": os.Getpid(), "start": start, "token": token, "host": host}); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	return w.finish(w.execute(ctx, dist, host))
}
