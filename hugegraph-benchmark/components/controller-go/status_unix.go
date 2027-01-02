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
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

var ownerUUID = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)
var taskUTC = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z$`)

func taskTimestamp(value string) (time.Time, bool) {
	if !taskUTC.MatchString(value) {
		return time.Time{}, false
	}
	instant, err := time.Parse(time.RFC3339Nano, value)
	return instant, err == nil
}

var invalidTaskMetadata = invalidConfig("TASK_METADATA_INVALID", "Task metadata does not match its schema")

func metadata(path string, originalFault *json.RawMessage) (map[string]any, error) {
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, invalidConfig("TASK_METADATA_INVALID", "Task metadata must be a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if len(raw) > 65536 {
		return nil, invalidConfig("TASK_METADATA_TOO_LARGE", "Task metadata exceeds 64 KiB")
	}
	if !utf8.Valid(raw) {
		return nil, errProtocolCompatibility
	}
	if json.Unmarshal(raw, &data) != nil {
		return nil, invalidTaskMetadata
	}
	if unpairedJSONSurrogate(raw) {
		if originalFault == nil {
			return nil, errProtocolCompatibility
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		*originalFault = fields["error"]
		delete(fields, "error")
		rest, err := json.Marshal(fields)
		if err != nil || unpairedJSONSurrogate(rest) {
			return nil, errProtocolCompatibility
		}
	}
	return data, nil
}
func validState(state map[string]any) (time.Time, bool) {
	_, ok := objectFields(state, []string{"schemaVersion", "taskId", "planDigest", "state", "phase", "createdAt", "updatedAt", "dispatched", "effect", "processExitCode", "error"}, nil)
	digest, _ := state["planDigest"].(string)
	phase, _ := state["phase"].(string)
	status, _ := state["state"].(string)
	effect, _ := state["effect"].(string)
	_, boolOK := state["dispatched"].(bool)
	id, _ := state["taskId"].(string)
	if !ok || state["schemaVersion"] != float64(1) || !taskName.MatchString(id) || !digestPattern.MatchString(digest) || !boolOK ||
		!slices.Contains([]string{"queued", "preflight", "execute", "seal", "finished"}, phase) ||
		!slices.Contains([]string{"queued", "running", "completed", "failed", "cancelled"}, status) ||
		(effect != "none" && effect != "unknown") {
		return time.Time{}, false
	}
	if v := state["processExitCode"]; v != nil && !withinInt(v, -9007199254740991, 9007199254740991) {
		return time.Time{}, false
	}
	if v := state["error"]; v != nil {
		e, ok := objectFields(v, []string{"code", "message"}, nil)
		_, code := e["code"].(string)
		_, msg := e["message"].(string)
		if !ok || !code || !msg {
			return time.Time{}, false
		}
	}
	created, _ := state["createdAt"].(string)
	updated, _ := state["updatedAt"].(string)
	_, validCreated := taskTimestamp(created)
	t, validUpdated := taskTimestamp(updated)
	return t, validCreated && validUpdated
}
func processStart(pid int) (string, error) {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		// The process can exit between opening its proc entry and reading it.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		i := bytes.LastIndexByte(raw, ')')
		if i < 0 {
			return "", fmt.Errorf("invalid proc start time")
		}
		fields := strings.Fields(string(raw[i+1:]))
		if len(fields) < 20 {
			return "", fmt.Errorf("invalid proc start time")
		}
		if fields[0] == "Z" || fields[0] == "X" {
			return "", nil
		}
		boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(boot)) + ":" + fields[19], nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "lstart=", "-o", "stat=").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(raw))
	index := strings.LastIndexAny(value, " \t")
	if index < 0 || strings.HasPrefix(value[index+1:], "Z") {
		return "", nil
	}
	return strings.TrimSpace(value[:index]), nil
}
func ownerStatus(dir, here string) (string, error) {
	data, err := metadata(filepath.Join(dir, "owner.json"), nil)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	_, ok := objectFields(data, []string{"pid", "host", "start", "token"}, nil)
	host, hostOK := data["host"].(string)
	start, startOK := data["start"].(string)
	token, _ := data["token"].(string)
	if !ok || !hostOK || !startOK || !ownerUUID.MatchString(token) || !withinInt(data["pid"], 1, maxSafeCLIInteger) {
		return "", invalidTaskMetadata
	}
	if host != here {
		return "different-host", nil
	}
	actual, err := processStart(int(data["pid"].(float64)))
	if err != nil {
		return "unavailable", nil
	}
	if actual != "" && start == actual {
		return "alive", nil
	}
	return "gone", nil
}
func snapshot(root, id string) (map[string]any, bool) {
	state, err := inspectTask(root, id)
	return state, err == nil
}

func inspectTask(root, id string) (map[string]any, error) {
	if !taskIDPattern.MatchString(id) {
		return nil, invalidConfig("INVALID_TASK_ID", "Invalid task ID")
	}
	root, err := filepath.Abs(root)
	if err != nil || strings.ContainsRune(root, 0) {
		return nil, errProtocolCompatibility
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, errProtocolCompatibility
	}
	scope := taskLookupScope{host, root, id}
	dir := filepath.Join(root, "tasks", id)
	if err := scope.checkDirectory(dir); err != nil {
		return nil, err
	}
	state, updated, err := scope.readState(dir)
	if err != nil {
		return nil, err
	}
	return scope.observeState(dir, state, updated)
}

func (scope taskLookupScope) readState(dir string) (map[string]any, time.Time, error) {
	path := filepath.Join(dir, "state.json")
	var originalFault json.RawMessage
	state, err := metadata(path, &originalFault)
	if err != nil {
		return nil, time.Time{}, scope.metadataError(path, err)
	}
	updated, ok := validState(state)
	if !ok {
		return nil, time.Time{}, invalidTaskMetadata
	}
	if originalFault != nil {
		state["error"] = originalFault
	}
	if state["taskId"] != scope.id {
		return nil, time.Time{}, invalidConfig("TASK_IDENTITY_INVALID", "Task state ID differs from directory")
	}
	return state, updated, nil
}

func taskTerminal(state map[string]any) bool {
	return state["state"] == "completed" || state["state"] == "failed" || state["state"] == "cancelled"
}

func (scope taskLookupScope) observeState(dir string, state map[string]any, updated time.Time) (map[string]any, error) {
	terminal := taskTerminal(state)
	owner := "missing"
	if !terminal {
		var err error
		owner, err = ownerStatus(dir, scope.host)
		if err != nil {
			return nil, scope.metadataError(filepath.Join(dir, "owner.json"), err)
		}
	}
	ageMs := time.Now().UnixMilli() - updated.UnixMilli()
	// The owner can publish a terminal state and exit between the two reads.
	// Confirm a suspected interruption once, without polling a live worker.
	interrupted := !terminal && (owner == "gone" || (owner == "missing" && ageMs > 10000))
	if interrupted {
		var err error
		state, updated, err = scope.readState(dir)
		if err != nil {
			return nil, err
		}
		ageMs = time.Now().UnixMilli() - updated.UnixMilli()
		terminal = taskTerminal(state)
		interrupted = !terminal && (owner == "gone" || ageMs > 10000)
		if terminal {
			owner = "missing"
		}
	}
	state["terminal"] = terminal || interrupted
	state["interrupted"] = interrupted
	state["ownerStatus"] = owner
	state["stalled"] = !terminal && ageMs > 15000
	state["evidenceDir"] = dir
	state["pollAfterMs"] = 1000
	if terminal || interrupted {
		state["pollAfterMs"] = 0
	}
	state["benchmarkValid"] = false
	state["resultScope"] = "component-process-lifecycle"
	state["recovery"] = "inspect-outcome"
	if interrupted || state["effect"] == "unknown" {
		state["recovery"] = "inspect-component-evidence-before-new-attempt"
	}
	return state, nil
}

func taskSnapshotJSON(state map[string]any) json.RawMessage {
	return orderedObjectJSON(state, "schemaVersion taskId planDigest state phase createdAt updatedAt dispatched effect processExitCode error "+
		"terminal interrupted ownerStatus stalled evidenceDir pollAfterMs benchmarkValid resultScope recovery")
}

func optionValues(args []string, keys ...string) (map[string]string, bool) {
	v := map[string]string{}
	for i := 0; i < len(args); i++ {
		k, val, eq := strings.Cut(args[i], "=")
		// Repeated options need every occurrence validated by the command catalog.
		if _, repeated := v[k]; repeated || !slices.Contains(keys, k) {
			return nil, false
		}
		if !eq {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "-") {
				return nil, false
			}
			val = args[i]
		}
		v[k] = val
	}
	return v, true
}

func taskNext(root, id string) []any {
	var next []any
	for _, cmd := range []string{"status", "events", "logs"} {
		next = append(next, nextCommand{Kind: "read", Argv: []string{"hgbench", "--root", root, "task", cmd, "--id", id}})
	}
	return next
}
func requestTaskCancellation(root, id string) error {
	return syncJSON(filepath.Join(root, "tasks", id, "cancel.json"), map[string]any{"taskId": id, "requestedAt": nowISO()})
}

// Follow the original task without creating another waiter process at each
// interval. A single durable cancellation request is enough for its owner.
func followTaskState(ctx context.Context, root, id string, state map[string]any, deadline time.Time, parent int, abort <-chan struct{}) (map[string]any, error) {
	for state["terminal"] != true {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if parent != 0 && os.Getppid() != parent {
			return nil, fmt.Errorf("task waiter disconnected")
		}
		pause := 200 * time.Millisecond
		if !deadline.IsZero() {
			left := time.Until(deadline)
			if left <= 0 {
				if err := requestTaskCancellation(root, id); err != nil {
					return nil, err
				}
				deadline = time.Time{}
			} else {
				pause = min(pause, left)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-abort:
			deadline = time.Now()
			abort = nil
			continue
		case <-time.After(pause):
		}
		var ok bool
		state, ok = snapshot(root, id)
		if !ok {
			return nil, &processError{"TASK_METADATA_UNREADABLE", "Cannot inspect submitted task " + id + "; query the original request"}
		}
	}
	return state, nil
}

// Follow the id from the acknowledged attempt state. An unrecognized task
// uses the same SDK compatibility reader as the public task command.
func followThroughputChild(ctx context.Context, root, id string, deadline time.Time, cancelled bool, abort <-chan struct{}) (string, error) {
	state, ok := snapshot(root, id)
	if !ok {
		return "", nil
	}
	if cancelled {
		deadline = time.Now()
	}
	state, err := followTaskState(ctx, root, id, state, deadline, 0, abort)
	if err != nil {
		var issue *processError
		if errors.As(err, &issue) {
			return "", &configProblem{Code: issue.Code, Message: issue.Message, ExitCode: 3}
		}
		return "", &configProblem{Code: "INTERNAL_ERROR", Message: err.Error(), ExitCode: 6}
	}
	return state["state"].(string), nil // validated by snapshot
}

func followTaskCommand(root string, args []string) (int, bool) {
	opts, ok := optionValues(args, "--id", "--cancel-at-ms")
	if !ok {
		return 0, false
	}
	id := opts["--id"]
	state, ok := snapshot(root, id)
	if !ok {
		return 0, false
	}
	var deadline time.Time
	if v, exists := opts["--cancel-at-ms"]; exists {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, false
		}
		// Transfer the remaining budget across process startup once. After this
		// conversion every deadline comparison uses the native monotonic clock.
		now := time.Now()
		deadline = now.Add(time.UnixMilli(n).Sub(now))
	}
	state, err := followTaskState(context.Background(), root, id, state, deadline, os.Getppid(), nil)
	if err != nil {
		var issue *processError
		if errors.As(err, &issue) {
			return commandError(issue.Code, issue.Message, 3), true
		}
		return commandError("INTERNAL_ERROR", err.Error(), 6), true
	}
	return outputNext("task.follow", state, false, taskNext(root, id)), true
}

func readTaskCommand(words []string, root string, pretty bool) (int, bool) {
	cmd := words[1]
	if cmd == "list" {
		return listCommand(words[2:], root, pretty)
	}
	keys := []string{"--id"}
	switch cmd {
	case "status":
		keys = append(keys, "--request-id")
	case "wait":
		keys = append(keys, "--timeout-ms", "--after-cursor")
	case "logs":
		keys = append(keys, "--stream")
	case "events":
		keys = append(keys, "--after-cursor", "--limit")
	case "artifacts":
	case "cancel":
	default:
		return 0, false
	}
	values, ok := optionValues(words[2:], keys...)
	if !ok {
		return 0, false
	}
	id := values["--id"]
	if key := values["--request-id"]; key != "" {
		if _, specified := values["--id"]; specified {
			return 0, false
		}
		var valid bool
		id, valid = taskIDForKey(key)
		if !valid {
			return 0, false
		}
	}
	if cmd == "status" && taskIDPattern.MatchString(id) {
		state, err := inspectTask(root, id)
		if err != nil {
			return taskReadFailure(err)
		}
		return outputNext("task.status", taskSnapshotJSON(state), pretty, taskNext(root, id)), true
	}
	state, ok := snapshot(root, id)
	if !ok {
		return 0, false
	}
	switch cmd {
	case "logs", "events", "artifacts":
		return evidenceCommand(cmd, state, id, values, pretty)
	case "wait":
		ms := 30000
		if val, ok := values["--timeout-ms"]; ok {
			n, valid := cliInteger(val, false, 0, 60000)
			if !valid {
				return 0, false
			}
			ms = int(n)
		}
		end := time.Now().Add(time.Duration(ms) * time.Millisecond)
		for {
			if value, present := values["--after-cursor"]; present {
				cursor, valid := cliInteger(value, false, 0, maxSafeCLIInteger)
				if !valid {
					return 0, false
				}
				page, err := eventPage(state["evidenceDir"].(string), id, int(cursor), 100)
				if err != nil {
					return taskReadFailure(err)
				}
				for k, v := range page {
					state[k] = v
				}
				if len(page["events"].([]json.RawMessage)) > 0 {
					break
				}
			}
			if state["terminal"] == true || !time.Now().Before(end) {
				break
			}
			time.Sleep(min(200*time.Millisecond, time.Until(end)))
			state, ok = snapshot(root, id)
			if !ok {
				return 0, false
			}
		}
	case "cancel":
		cancel := state["terminal"] != true
		if cancel {
			err := requestTaskCancellation(root, id)
			if err != nil {
				return commandError("INTERNAL_ERROR", err.Error(), 6), true
			}
		}
		state["cancellationRequested"] = cancel
		state["cancellationComplete"] = state["state"] == "cancelled"
	}
	return outputNext("task."+cmd, state, pretty, taskNext(root, id)), true
}
