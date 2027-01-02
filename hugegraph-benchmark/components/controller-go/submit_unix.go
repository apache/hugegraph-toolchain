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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Keep the original JSON string when a signed v1 path contains an isolated
// UTF-16 code unit. Filesystem names use UTF-8, but the diagnostic is also
// part of the archived task record.
type taskDiagnostic struct {
	Code    string          `json:"code"`
	Message json.RawMessage `json:"message"`
}

func taskMessage(code, message string) *taskDiagnostic {
	raw, _ := jsJSON(message)
	return &taskDiagnostic{code, raw}
}

func (e *taskDiagnostic) Error() string {
	var message string
	_ = json.Unmarshal(e.Message, &message)
	return message
}

func prefixJSONString(prefix string, value json.RawMessage) json.RawMessage {
	raw, _ := jsJSON(prefix)
	return append(raw[:len(raw)-1], value[1:]...)
}

type submitReply struct {
	Handled   bool            `json:"handled"`
	Data      map[string]any  `json:"data,omitempty"`
	Error     *taskDiagnostic `json:"error,omitempty"`
	ExitCode  int             `json:"exitCode,omitempty"`
	Retryable bool            `json:"retryable,omitempty"`
	File      *artifactFault  `json:"file,omitempty"`
}

func (r submitReply) workflowError() *workflowFault {
	return &workflowFault{Code: r.Error.Code, Message: r.Error.Error(), rawMessage: r.Error.Message, ExitCode: r.ExitCode, Retryable: r.Retryable}
}

func submitError(code, message string, exit int) submitReply {
	return submitReply{Handled: true, Error: taskMessage(code, message), ExitCode: exit, Retryable: code == "SUBMISSION_IN_PROGRESS"}
}
func failedSubmit(err error) submitReply {
	var diagnostic *taskDiagnostic
	if errors.As(err, &diagnostic) {
		return submitReply{Handled: true, Error: diagnostic, ExitCode: 5}
	}
	var file presetFileError
	if errors.As(err, &file) {
		reply := submitError("INTERNAL_ERROR", file.Error(), 6)
		reply.File = file.fault
		return reply
	}
	var issue *processError
	if errors.As(err, &issue) {
		return submitError(issue.Code, issue.Message, 5)
	}
	return submitError("INTERNAL_ERROR", err.Error(), 6)
}
func uuid() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func previousSubmission(root, dir, id, digest string) submitReply {
	for i := 0; i < 20; i++ {
		var prior struct{ PlanDigest string }
		if readBoundedJSON(filepath.Join(dir, "submission.json"), 8<<20, &prior) == nil && prior.PlanDigest != "" {
			if prior.PlanDigest != digest {
				return submitError("REQUEST_ID_CONFLICT", "request-id belongs to different inputs", 5)
			}
			if state, ok := snapshot(root, id); ok {
				state["reused"] = true
				return submitReply{Handled: true, Data: state}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return submitError("SUBMISSION_IN_PROGRESS", "Reserved task "+id+"; query the same request-id before retrying", 4)
}
func taskIDForKey(key string) (string, bool) {
	if len(key) < 1 || len(key) > 128 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", false
	}
	quoted, _ := jsJSON(key)
	sum := sha256.Sum256(quoted)
	return "task-" + hex.EncodeToString(sum[:16]), true
}

func submission(root, dist, key string, raw json.RawMessage) submitReply {
	return submissionContext(context.Background(), root, dist, key, raw, nil)
}

func submissionContext(ctx context.Context, root, dist, key string, raw json.RawMessage, owner *foregroundTaskOwner) submitReply {
	if err := ctx.Err(); err != nil {
		return failedSubmit(err)
	}
	frozen, ok, err := parseFrozen(ctx, raw, false)
	if !ok {
		return submitReply{}
	}
	if err != nil {
		return failedSubmit(err)
	}
	return submitFrozen(ctx, root, dist, key, raw, frozen, owner)
}

func submitFrozen(ctx context.Context, root, dist, key string, raw json.RawMessage, frozen frozenCommand, foreground *foregroundTaskOwner) submitReply {
	if err := ctx.Err(); err != nil {
		return failedSubmit(err)
	}
	token, err := uuid()
	if err != nil {
		return failedSubmit(err)
	}
	id := "task-" + token
	if key != "" {
		var valid bool
		id, valid = taskIDForKey(key)
		if !valid {
			return submitError("INVALID_REQUEST_ID", "request-id must be 1..128 visible ASCII characters", 2)
		}
	}
	store := filepath.Join(root, "tasks")
	if err = os.MkdirAll(store, 0700); err != nil {
		return failedSubmit(err)
	}
	dir := filepath.Join(store, id)
	if err = os.Mkdir(dir, 0700); errors.Is(err, os.ErrExist) {
		return previousSubmission(root, dir, id, frozen.Digest)
	} else if err != nil {
		return failedSubmit(err)
	}
	now := nowISO()
	state := taskState{SchemaVersion: 1, TaskID: id, Digest: frozen.Digest, State: "queued", Phase: "queued", Created: now, Updated: now, Effect: "none"}
	// JS plan files measure literal UTF-8 bytes, including '<', '>' and '&'.
	// HTML escaping here could move a valid plan past the worker's 8 MiB cap.
	body, err := jsJSONLine(raw, false)
	if err != nil {
		return failedSubmit(err)
	}
	if err = syncBytes(filepath.Join(dir, "plan.json"), body); err != nil {
		return failedSubmit(err)
	}
	if err = syncJSON(filepath.Join(dir, "state.json"), state); err != nil {
		return failedSubmit(err)
	}
	receipt := map[string]string{"planDigest": frozen.Digest}
	start := func() error {
		_, ok, err := parseFrozen(ctx, raw, true)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("tracked component input unavailable")
		}
		files, err := controllerFiles(ctx, dist)
		if err != nil {
			return err
		}
		if err = syncJSON(filepath.Join(dir, "controller.json"), files); err != nil {
			return err
		}
		owner, err := uuid()
		if err != nil {
			return err
		}
		launch := taskLaunch{Token: owner, Foreground: foreground}
		if err = syncJSON(filepath.Join(dir, "launch.json"), launch); err != nil {
			return err
		}
		if err = syncJSON(filepath.Join(dir, "submission.json"), receipt); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(dir, "controller.log"), os.O_APPEND|os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer f.Close()
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(bin, "__task-worker", root, id, owner)
		cmd.Dir = filepath.Dir(dist)
		cmd.Stdout, cmd.Stderr = f, f
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = cmd.Start(); err != nil {
			return err
		}
		// The worker runs in its own session and survives a foreground exit.
		// A long-lived throughput owner must also collect each exited worker.
		go func() { _ = cmd.Wait() }()
		return nil
	}
	if err = start(); err != nil {
		state.State, state.Phase, state.Updated = "failed", "finished", nowISO()
		failure := failedSubmit(err)
		state.Error = taskMessage("TASK_SUBMISSION_FAILED", err.Error())
		if failure.ExitCode == 5 {
			state.Error.Message = prefixJSONString("Error: ", failure.Error.Message)
		}
		if recordErr := syncJSON(filepath.Join(dir, "state.json"), state); recordErr != nil {
			return failedSubmit(recordErr)
		}
		if recordErr := syncJSON(filepath.Join(dir, "submission.json"), receipt); recordErr != nil {
			return failedSubmit(recordErr)
		}
		return failure
	}
	observed, ok := snapshot(root, id)
	if !ok {
		return submitError("TASK_METADATA_UNREADABLE", "Cannot inspect submitted task "+id+"; query the original request", 3)
	}
	observed["reused"] = false
	return submitReply{Handled: true, Data: observed}
}

// Preserve the old bounded private protocol. New SDKs declare the exact size
// of in-memory input; neither missing nor trailing bytes may reserve a task.
func submissionBytes(input io.Reader, sizeArg []string) ([]byte, error) {
	limit := int64(8 << 20)
	framed := len(sizeArg) == 1
	if framed {
		n, err := strconv.ParseInt(sizeArg[0], 10, 64)
		if err != nil || n < 1 || n > maxSafeCLIInteger {
			return nil, fmt.Errorf("invalid submission size")
		}
		limit = n
	}
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if framed && int64(len(raw)) != limit {
		return nil, fmt.Errorf("incomplete or oversized submission")
	}
	if int64(len(raw)) > limit {
		return nil, nil
	}
	return raw, nil
}

func submitProtocol(root, dist, key string, sizeArg []string) error {
	raw, err := submissionBytes(os.Stdin, sizeArg)
	if err != nil {
		return err
	}
	var owner *foregroundTaskOwner
	if len(sizeArg) == 1 {
		var req struct {
			Frozen     json.RawMessage
			Foreground *foregroundTaskOwner
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return err
		}
		if req.Foreground != nil && req.Foreground.PID <= 0 {
			return fmt.Errorf("invalid foreground task owner")
		}
		if req.Foreground != nil && req.Foreground.Start == "" && req.Foreground.PID == os.Getppid() {
			// The SDK inserted this short-lived submitter between the original
			// parent and worker. Bind the original parent by its process start.
			req.Foreground.Start, err = processStart(req.Foreground.PID)
			if err != nil {
				return err
			}
		}
		raw, owner = req.Frozen, req.Foreground
	}
	var reply submitReply
	if len(raw) > 0 {
		reply = submissionContext(context.Background(), root, dist, key, raw, owner)
	}
	return json.NewEncoder(os.Stdout).Encode(reply)
}
func runTaskCommand(words []string, root, dist string, pretty bool) (int, bool) {
	dry, detach := false, false
	var plan, key string
	for i := 0; i < len(words); i++ {
		k, v, has := strings.Cut(words[i], "=")
		switch k {
		case "--dry-run", "--detach":
			if has {
				return 0, false
			}
			if k == "--dry-run" {
				dry = true
			} else {
				detach = true
			}
		case "--plan", "--request-id":
			if !has {
				i++
				if i >= len(words) || strings.HasPrefix(words[i], "-") {
					return 0, false
				}
				v = words[i]
			}
			if k == "--plan" {
				plan = v
			} else {
				key = v
			}
		default:
			return 0, false
		}
	}
	if plan == "" {
		return 0, false
	}
	input, err := configAbs(plan)
	if err != nil {
		return 0, false
	}
	raw, err := publicPlanFile(input)
	if err != nil {
		return publicPlanReadError(err)
	}
	if dry {
		f, ok, err := parseFrozen(context.Background(), raw, true)
		if !ok {
			return 0, false
		}
		if err != nil {
			issue := failedSubmit(err)
			return commandError(issue.Error.Code, issue.Error.Message, issue.ExitCode), true
		}
		return output("task.run", map[string]any{"executed": false, "planDigest": f.Digest, "budgets": f.Plan}, pretty), true
	}
	r := submission(root, dist, key, raw)
	if !r.Handled {
		return 0, false
	}
	if r.Error != nil {
		return writeCommandError(r.Error.Code, r.Error.Message, r.ExitCode, r.Retryable), true
	}
	data := r.Data
	id := data["taskId"].(string)
	reused := data["reused"]
	if !detach {
		var err error
		data, err = followTaskState(context.Background(), root, id, data, time.Time{}, 0, nil)
		if err != nil {
			return commandError("TASK_METADATA_UNREADABLE", err.Error(), 3), true
		}
	}
	data["reused"] = reused
	code := outputNext("task.run", data, pretty, taskNext(root, id))
	if code == 0 && !detach && (data["state"] != "completed" || data["interrupted"] == true) {
		code = 6
	}
	return code, true
}
