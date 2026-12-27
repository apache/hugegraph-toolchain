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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"
)

var experimentID = regexp.MustCompile(`^exp-[a-f0-9-]{16,64}$`)
var fixtureID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func experimentKey(key string) (string, bool) {
	if len(key) < 1 || len(key) > 128 {
		return "", false
	}
	for _, v := range key {
		if v < 33 || v > 126 {
			return "", false
		}
	}
	raw, _ := jsJSON(key)
	sum := sha256.Sum256(raw)
	return "exp-" + hex.EncodeToString(sum[:16]), true
}

func experimentNext(root, id string) []any {
	return []any{nextCommand{Kind: "read", Argv: []string{"hgbench", "--root", root, "status", "--experiment", id}},
		nextCommand{Kind: "read", Argv: []string{"hgbench", "--root", root, "results", "show", "--experiment", id}}}
}

// An experiment state is a v1 controller-fixture document, with its own
// heartbeat, interruption interval and owner format distinct from component tasks.
func experimentSnapshot(root, id string) (map[string]any, bool) {
	dir := filepath.Join(root, "experiments", id)
	var raw map[string]any
	if !experimentID.MatchString(id) || readBoundedJSON(filepath.Join(dir, "state.json"), 8<<20, &raw) != nil {
		return nil, false
	}
	state, ok := objectFields(raw, []string{"schemaVersion", "experimentId", "planDigest", "state", "phase", "createdAt", "updatedAt", "completedRuns", "totalRuns"}, []string{"workerPid", "verdict", "error", "parentExperimentId"})
	if !ok || state["schemaVersion"] != float64(1) || state["experimentId"] != id || !withinInt(state["completedRuns"], 0, 1<<53-1) || !withinInt(state["totalRuns"], 1, 1<<53-1) {
		return nil, false
	}
	digest, _ := state["planDigest"].(string)
	status, _ := state["state"].(string)
	if !digestPattern.MatchString(digest) || !slices.Contains([]string{"queued", "running", "completed", "failed", "cancelled"}, status) {
		return nil, false
	}
	for _, key := range []string{"phase", "createdAt", "updatedAt"} {
		if _, ok := state[key].(string); !ok {
			return nil, false
		}
	}
	if value, exists := state["verdict"]; exists && value != "correctness-failed" && value != "descriptive-only" {
		return nil, false
	}
	if value, exists := state["parentExperimentId"]; exists {
		s, _ := value.(string)
		if !fixtureID.MatchString(s) {
			return nil, false
		}
	}
	if value, exists := state["error"]; exists {
		detail, ok := objectFields(value, []string{"code", "message"}, nil)
		_, code := detail["code"].(string)
		_, msg := detail["message"].(string)
		if !ok || !code || !msg {
			return nil, false
		}
	}
	var pid int
	if value, exists := state["workerPid"]; exists {
		if !withinInt(value, 1, 1<<31-1) {
			return nil, false
		}
		pid = int(value.(float64))
	}
	var owner map[string]any
	if readBoundedJSON(filepath.Join(dir, "worker.json"), 8<<20, &owner) == nil && withinInt(owner["pid"], 1, 1<<31-1) {
		pid = int(owner["pid"].(float64))
	}
	alive := false
	if pid > 0 {
		// Legacy receipts contain only a PID. processStart also filters zombies.
		expected, recorded := owner["start"].(string)
		actual, lookupErr := processStart(pid)
		if lookupErr == nil {
			alive = actual != "" && (!recorded || actual == expected)
		} else {
			// An unavailable start time alone cannot justify a second dispatch.
			err := syscall.Kill(pid, 0)
			alive = err == nil || errors.Is(err, syscall.EPERM)
		}
	}
	updated, err := time.Parse(time.RFC3339Nano, state["updatedAt"].(string))
	if err != nil {
		return nil, false
	}
	ageMs := time.Now().UnixMilli() - updated.UnixMilli()
	terminal := status == "completed" || status == "failed" || status == "cancelled"
	interrupted := !terminal && !alive && ageMs > 3000
	state["terminal"], state["interrupted"], state["stalled"] = terminal || interrupted, interrupted, !terminal && alive && ageMs > 15000
	state["workerAlive"], state["evidenceDir"], state["pollAfterMs"] = alive, dir, 1000
	if terminal || interrupted {
		state["pollAfterMs"] = 0
	}
	return state, true
}

func experimentControl(words []string, root string, pretty bool, sdk bool) (int, bool) {
	var keys []string
	switch words[0] {
	case "status":
		keys = []string{"--experiment", "--request-id"}
	case "wait":
		keys = []string{"--experiment", "--timeout-ms"}
	case "cancel":
		keys = []string{"--experiment"}
	default:
		return 0, false
	}
	values, ok := optionValues(words[1:], keys...)
	if !ok {
		return 0, false
	}
	id := values["--experiment"]
	if words[0] == "status" {
		key := values["--request-id"]
		if (id == "") == (key == "") {
			return usageError("INVALID_SELECTOR", "Provide exactly one of --experiment or --request-id"), true
		}
		if key != "" {
			if _, provided := values["--experiment"]; provided {
				return 0, false
			}
			id, ok = experimentKey(key)
			if !ok {
				return usageError("INVALID_REQUEST_ID", "request-id must be 1–128 visible ASCII characters"), true
			}
		}
	} else if _, ok := values["--experiment"]; !ok {
		return 0, false
	}
	var timeout time.Duration
	if words[0] == "wait" {
		ms := 30000
		if s, ok := values["--timeout-ms"]; ok {
			n, valid := cliInteger(s, false, 0, 60000)
			if !valid {
				return 0, false
			}
			ms = int(n)
		}
		timeout = time.Duration(ms) * time.Millisecond
	}
	if !experimentID.MatchString(id) {
		return usageError("INVALID_EXPERIMENT_ID", "Invalid experiment ID"), true
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return 0, false
	}
	end := time.Now().Add(timeout)
	state, ok := experimentSnapshot(root, id)
	if !ok {
		return 0, false
	}
	for words[0] == "wait" && state["terminal"] != true && time.Now().Before(end) {
		time.Sleep(min(100*time.Millisecond, time.Until(end)))
		state, ok = experimentSnapshot(root, id)
		if !ok {
			return 0, false
		}
	}
	if words[0] == "cancel" {
		request := state["terminal"] != true
		if request {
			if err := os.WriteFile(filepath.Join(root, "experiments", id, "cancel"), []byte("requested\n"), 0600); err != nil {
				var pathErr *os.PathError
				if errors.As(err, &pathErr) {
					fault := artifactIO(pathErr.Op, pathErr.Path, pathErr.Err)
					if sdk {
						_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"file": fault})
						return 0, true
					}
					return commandError("INTERNAL_ERROR", loaderFileDiagnostic(fault), 6), true
				}
				return commandError("INTERNAL_ERROR", err.Error(), 6), true
			}
		}
		state["cancellationRequested"] = request
	}
	wire := orderedObjectJSON(state, "schemaVersion experimentId planDigest state phase createdAt updatedAt workerPid completedRuns totalRuns verdict error parentExperimentId terminal interrupted stalled workerAlive evidenceDir pollAfterMs cancellationRequested")
	return outputNext(words[0], wire, pretty, experimentNext(root, id)), true
}
