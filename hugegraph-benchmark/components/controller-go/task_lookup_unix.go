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
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// An ordinary successful control command has already returned from the fast
// path. Diagnose a missing local record only after all CLI options were parsed.
func taskLookupFailure(a componentAction) (int, bool) {
	switch a.Path {
	case "task status", "task wait", "task cancel", "task logs", "task events", "task artifacts":
	default:
		return 0, false
	}
	opts := a.optionValues()
	if a.Path == "task events" {
		if _, ok := cliInteger(fmt.Sprint(opts["limit"]), false, 1, 1000); !ok {
			return usageError("INVALID_CURSOR", "after-cursor must be nonnegative; limit must be 1..1000"), true
		}
	}
	id, hasID := opts["id"].(string)
	if a.Path == "task status" {
		key, _ := opts["requestId"].(string)
		if (id == "") == (key == "") {
			return usageError("INVALID_SELECTOR", "Provide exactly one of --id or --request-id"), true
		}
		// The existing selector uses nullish coalescing for an explicit empty ID.
		if !hasID {
			var ok bool
			id, ok = taskIDForKey(key)
			if !ok {
				return usageError("INVALID_REQUEST_ID", "request-id must be 1..128 visible ASCII characters"), true
			}
		}
	}
	if !taskIDPattern.MatchString(id) {
		return usageError("INVALID_TASK_ID", "Invalid task ID"), true
	}
	_, err := inspectTask(a.Root, id)
	return taskReadFailure(err)
}

func taskReadFailure(err error) (int, bool) {
	var problem *configProblem
	if errors.As(err, &problem) {
		return commandOutcome(err), true
	}
	return 0, false
}

type taskLookupScope struct{ host, root, id string }

func (scope taskLookupScope) problem(code, message string, status int, path, cause, missing string) error {
	d := map[string]any{"host": scope.host, "root": scope.root, "taskId": scope.id, "path": path, "componentOutcome": "unknown", "automaticReplayAllowed": false}
	if cause != "" {
		d["cause"] = cause
	}
	if missing != "" {
		d["missingElement"] = missing
	}
	return &configProblem{Code: code, Message: message, ExitCode: status, Details: orderedObjectJSON(d, "host root taskId path cause componentOutcome automaticReplayAllowed missingElement")}
}

func (scope taskLookupScope) checkDirectory(dir string) error {
	root := scope.root
	store := filepath.Dir(dir)
	for i, path := range []string{root, store, dir} {
		element := [3]string{"root", "store", "task"}[i]
		invalid := "TASK_STORE_INVALID"
		if i == 2 {
			invalid = "TASK_DIRECTORY_INVALID"
		}
		info, err := os.Lstat(path)
		alias := err == nil && i == 0 && info.Mode()&os.ModeSymlink != 0
		if alias {
			info, err = os.Stat(path)
		}
		if err != nil {
			cause := filesystemCode(err)
			if cause == "UNKNOWN" {
				return errProtocolCompatibility
			}
			if cause == "ENOENT" && !alias {
				return scope.problem("TASK_NOT_FOUND", "No local task record exists on this host at the selected --root; component outcome is unknown. Do not automatically resubmit", 3, path, cause, element)
			}
			code := "TASK_STORE_UNREADABLE"
			message := "Cannot inspect the local task store; check its path, permissions and original metadata before any new attempt"
			if alias {
				message = "The selected --root alias is invalid or unreadable; inspect it before any new attempt"
			}
			if cause == "ENOTDIR" || cause == "ELOOP" || alias && cause == "ENOENT" {
				code = invalid
			}
			return scope.problem(code, message, 3, path, cause, "")
		}
		if !info.IsDir() {
			message := "Task store must be a directory"
			if i == 2 {
				message = "Task entry must be a directory, not a symlink"
			}
			return scope.problem(invalid, message, 2, path, "", "")
		}
	}
	return nil
}

func (scope taskLookupScope) metadataError(path string, err error) error {
	var problem *configProblem
	if errors.As(err, &problem) || errors.Is(err, errProtocolCompatibility) {
		return err
	}
	cause := filesystemCode(err)
	if cause == "UNKNOWN" {
		return errProtocolCompatibility
	}
	if errors.Is(err, os.ErrNotExist) {
		return scope.problem("TASK_METADATA_MISSING", "The existing task record has missing metadata; inspect the original record before any new attempt", 3, path, cause, "")
	}
	return scope.problem("TASK_METADATA_UNREADABLE", "Cannot read existing task metadata; inspect permissions and the original record before any new attempt", 3, path, cause, "")
}
