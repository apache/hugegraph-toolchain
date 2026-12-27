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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func experimentReuse(root, dir, id, digest, parent string) submitReply {
	for i := 0; i < 20; i++ {
		var seen struct{ PlanDigest, ParentExperimentID string }
		if readBoundedJSON(filepath.Join(dir, "submission.json"), 8<<20, &seen) == nil && seen.PlanDigest != "" {
			if seen.PlanDigest != digest || seen.ParentExperimentID != parent {
				return submitError("REQUEST_ID_CONFLICT", "request-id already belongs to different inputs", 5)
			}
			if state, ok := experimentSnapshot(root, id); ok {
				state["reused"] = true
				return submitReply{Handled: true, Data: state}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return submitError("SUBMISSION_IN_PROGRESS", fmt.Sprintf("Submission reserved as %s; query status before retrying", id), 4)
}

// Once mkdir wins the reservation, every return is authoritative. An uncertain
// launch or receipt can never fall back into a second submission.
func submitExperiment(root, dist, key, parent string, plan experimentPlan) submitReply {
	if issue := plan.verifyFiles(); issue.Error != nil {
		return issue
	}
	var id string
	if key != "" {
		var ok bool
		id, ok = experimentKey(key)
		if !ok {
			return submitError("INVALID_REQUEST_ID", "request-id must be 1–128 visible ASCII characters", 2)
		}
	} else {
		token, err := uuid()
		if err != nil {
			return failedSubmit(err)
		}
		id = "exp-" + token
	}
	dir := filepath.Join(root, "experiments", id)
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return failedSubmit(err)
	}
	if err := os.Mkdir(dir, 0700); errors.Is(err, os.ErrExist) {
		return experimentReuse(root, dir, id, plan.Digest, parent)
	} else if err != nil {
		return failedSubmit(err)
	}
	now := nowISO()
	state := map[string]any{"schemaVersion": 1, "experimentId": id, "planDigest": plan.Digest, "createdAt": now, "updatedAt": now, "state": "queued", "phase": "queued", "completedRuns": 0, "totalRuns": plan.TotalRuns}
	receipt := map[string]string{"planDigest": plan.Digest}
	if parent != "" {
		state["parentExperimentId"] = parent
		receipt["parentExperimentId"] = parent
	}
	start := func() (*exec.Cmd, error) {
		files, err := controllerFiles(context.Background(), dist)
		if err != nil {
			return nil, err
		}
		// The worker applies the historical byte ceiling to the pretty-printed plan.
		body, err := jsJSONLine(plan.Raw, true)
		if err != nil {
			return nil, err
		}
		if err = syncBytes(filepath.Join(dir, "plan.json"), body); err != nil {
			return nil, err
		}
		for _, doc := range []struct {
			name  string
			value any
		}{
			{"controller.json", files}, {"state.json", state}, {"submission.json", receipt},
		} {
			if err := syncJSON(filepath.Join(dir, doc.name), doc.value); err != nil {
				return nil, err
			}
		}
		log, err := os.OpenFile(filepath.Join(dir, "controller.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		defer log.Close()
		bin, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(bin, "__fixture-worker", root, id)
		cmd.Dir = filepath.Dir(dist)
		cmd.Stdout, cmd.Stderr = log, log
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return cmd, nil
	}
	cmd, err := start()
	if err != nil {
		state["state"], state["phase"], state["updatedAt"] = "failed", "submission", nowISO()
		state["error"] = map[string]string{"code": "WORKER_START_FAILED", "message": err.Error()}
		if err := syncJSON(filepath.Join(dir, "state.json"), state); err != nil {
			return failedSubmit(err)
		}
		if err := syncJSON(filepath.Join(dir, "submission.json"), receipt); err != nil {
			return failedSubmit(err)
		}
		return submitError("WORKER_START_FAILED", "Worker failed to start; inspect "+id, 6)
	}
	pid := cmd.Process.Pid
	// Capture the start identity before reaping can make this PID reusable.
	owner := map[string]any{"pid": pid}
	if started, lookupErr := processStart(pid); lookupErr == nil {
		owner["start"] = started
	}
	// Reap the child if this process stays for a foreground wait. A detached
	// client can exit immediately because the worker owns a separate session.
	go func() { _ = cmd.Wait() }()
	err = syncJSON(filepath.Join(dir, "worker.json"), owner)
	if err != nil {
		return submitError("SUBMISSION_IN_PROGRESS", "Worker launched as "+id+"; query status before retrying", 4)
	}
	observed, ok := experimentSnapshot(root, id)
	if !ok {
		return submitError("SUBMISSION_IN_PROGRESS", "Submission reserved as "+id+"; query status before retrying", 4)
	}
	observed["reused"] = false
	return submitReply{Handled: true, Data: observed}
}

func experimentSubmitCommand(call *componentCall, dist, version string, pretty bool) (int, bool) {
	if call.Path != "run" && call.Path != "resume" {
		return 0, false
	}
	opts := map[string]string{}
	for _, opt := range call.Options {
		k := opt[0].(string)
		v, _ := opt[1].(string)
		opts[k] = v
	}
	root, err := filepath.Abs(call.Root)
	if err != nil {
		return 0, false
	}
	parent, path := opts["--experiment"], opts["--plan"]
	if call.Path == "resume" {
		if !experimentID.MatchString(parent) {
			return usageError("INVALID_EXPERIMENT_ID", "Invalid experiment ID"), true
		}
		previous, ok := experimentSnapshot(root, parent)
		if !ok {
			return 0, false
		}
		if previous["terminal"] != true || previous["state"] == "completed" || (previous["interrupted"] == true && previous["workerAlive"] == true) {
			return commandError("RESUME_CONFLICT", "Resume requires a failed, cancelled, or interrupted experiment", 5), true
		}
		path = filepath.Join(root, "experiments", parent, "plan.json")
	}
	raw, err := publicPlanFile(path)
	if err != nil {
		return publicPlanReadError(err)
	}
	plan, ok, issue := checkedExperimentPlan(raw, version, dist)
	if !ok {
		return 0, false
	}
	if issue.Error != nil {
		return commandError(issue.Error.Code, issue.Error.Message, issue.ExitCode), true
	}
	if _, dry := opts["--dry-run"]; dry {
		if issue := plan.verifyFiles(); issue.Error != nil {
			return commandError(issue.Error.Code, issue.Error.Message, issue.ExitCode), true
		}
		return output("run", map[string]any{"executed": false, "planDigest": plan.Digest, "scope": "controller-fixture"}, pretty), true
	}
	result := submitExperiment(root, dist, opts["--request-id"], parent, plan)
	if result.Error != nil {
		return writeCommandError(result.Error.Code, result.Error.Message, result.ExitCode, result.Retryable), true
	}
	state := result.Data
	id := state["experimentId"].(string)
	if _, detach := opts["--detach"]; call.Path == "run" && !detach {
		reused := state["reused"]
		for state["terminal"] != true {
			time.Sleep(100 * time.Millisecond)
			state, ok = experimentSnapshot(root, id)
			if !ok {
				return commandError("INPUT_UNREADABLE", "Cannot inspect submitted experiment "+id+"; query the original request", 2), true
			}
		}
		state["reused"] = reused
		code := outputNext("run", state, pretty, experimentNext(root, id))
		if code == 0 && state["state"] != "completed" {
			code = 6
		}
		return code, true
	}
	return outputNext(call.Path, state, pretty, experimentNext(root, id)), true
}

func experimentSubmitProtocol(root, dist string, args []string) error {
	framed := len(args) == 1
	var key, parent string
	var size []string
	if framed {
		size = args
	} else {
		key, parent = args[0], args[1]
	}
	raw, err := submissionBytes(os.Stdin, size)
	if err != nil {
		return err
	}
	if framed {
		var request struct {
			Plan                          json.RawMessage
			RequestID, ParentExperimentID string
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			return err
		}
		raw, key, parent = request.Plan, request.RequestID, request.ParentExperimentID
	}
	var c struct{ Version string }
	if err := readBoundedJSON(filepath.Join(dist, "command-catalog.json"), 16<<20, &c); err != nil {
		return err
	}
	result := submitReply{}
	if len(raw) > 0 && (framed || parent == "" || experimentID.MatchString(parent)) {
		plan, ok, issue := inspectExperimentPlan(raw, c.Version, dist, framed)
		if issue.Error != nil {
			result = issue
		} else if ok {
			result = submitExperiment(root, dist, key, parent, plan)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
