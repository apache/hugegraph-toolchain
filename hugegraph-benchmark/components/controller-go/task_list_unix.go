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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"syscall"
)

type taskInventory struct {
	scope, membership string
	entries           []string
}
type taskCursor struct {
	Version    int    `json:"version"`
	Scope      string `json:"scope"`
	Membership string `json:"membership"`
	After      string `json:"after"`
}

func inventory(root string) (taskInventory, error) {
	var inv taskInventory
	path := filepath.Join(root, "tasks")
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return inv, nil
	}
	if err != nil {
		if info, statErr := os.Lstat(path); statErr == nil && !info.IsDir() {
			return inv, invalidConfig("TASK_STORE_INVALID", "Task store must be a regular directory")
		}
		return inv, errProtocolCompatibility
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return inv, errProtocolCompatibility
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return inv, errProtocolCompatibility
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return inv, errProtocolCompatibility
	}
	host, err := os.Hostname()
	if err != nil {
		return inv, errProtocolCompatibility
	}
	inv.scope, err = valueDigest(map[string]string{"host": host, "path": real, "dev": fmt.Sprint(st.Dev), "ino": fmt.Sprint(st.Ino)})
	if err != nil {
		return inv, errProtocolCompatibility
	}
	names, err := dir.Readdirnames(10001)
	if len(names) > 10000 {
		return inv, invalidConfig("TASK_STORE_LIMIT", "Task store exceeds 10000 entries; use separate run roots")
	}
	if err != nil && err != io.EOF {
		return inv, errProtocolCompatibility
	}
	inv.entries = []string{}
	for _, s := range names {
		if taskIDPattern.MatchString(s) {
			inv.entries = append(inv.entries, s)
		}
	}
	sort.Strings(inv.entries)
	inv.membership, err = valueDigest(inv.entries)
	return inv, err
}
func listCommand(args []string, root string, pretty bool) (int, bool) {
	opts, ok := optionValues(args, "--limit", "--cursor")
	if !ok {
		return 0, false
	}
	limit := 20
	if val, has := opts["--limit"]; has {
		n, valid := cliInteger(val, false, 1, 100)
		if !valid {
			return 0, false
		}
		limit = int(n)
	}
	var cur taskCursor
	token, hasCursor := opts["--cursor"]
	if hasCursor {
		if !decodeTaskCursor(token, &cur) {
			return usageError("INVALID_CURSOR", "Use the opaque nextCursor returned by task list"), true
		}
	}
	before, err := inventory(root)
	if err != nil {
		return taskReadFailure(err)
	}
	start := 0
	if hasCursor {
		if cur.Scope != before.scope {
			return usageError("CURSOR_SCOPE_MISMATCH", "Task cursor belongs to a different host or store"), true
		}
		if cur.Membership != before.membership {
			return writeCommandError("CURSOR_STALE", "Task membership changed; restart task list without a cursor", 4, true), true
		}
		idx := slices.Index(before.entries, cur.After)
		if idx < 0 {
			return usageError("INVALID_CURSOR", "Unknown cursor position"), true
		}
		start = idx + 1
	}
	stop := min(start+limit, len(before.entries))
	type entry struct {
		TaskID      string            `json:"taskId"`
		EvidenceDir string            `json:"evidenceDir"`
		Available   bool              `json:"available"`
		Snapshot    json.RawMessage   `json:"snapshot"`
		Error       map[string]string `json:"error"`
	}
	items := []entry{}
	entryErrors := 0
	next := []any{}
	for _, id := range before.entries[start:stop] {
		state, err := inspectTask(root, id)
		if err != nil {
			var problem *configProblem
			if !errors.As(err, &problem) {
				return 0, false
			}
			entryErrors++
			items = append(items, entry{id, filepath.Join(root, "tasks", id), false, nil, map[string]string{"code": problem.Code, "message": "Inspect this task's metadata; do not automatically resubmit it"}})
			continue
		}
		items = append(items, entry{id, state["evidenceDir"].(string), true, taskSnapshotJSON(state), nil})
		next = append(next, nextCommand{Kind: "read", Argv: []string{"hgbench", "--root", root, "task", "status", "--id", id}})
	}
	after, err := inventory(root)
	if err != nil {
		return taskReadFailure(err)
	}
	if after.scope != before.scope || after.membership != before.membership {
		return writeCommandError("CURSOR_STALE", "Task membership changed during reading; restart the listing", 4, true), true
	}
	hasMore := stop < len(before.entries)
	var cursor *string
	if hasMore {
		body, _ := json.Marshal(taskCursor{1, before.scope, before.membership, before.entries[stop-1]})
		token := base64.RawURLEncoding.EncodeToString(body)
		cursor = &token
		next = append(next, nextCommand{Kind: "read", Argv: []string{"hgbench", "--root", root, "task", "list", "--limit", strconv.Itoa(limit), "--cursor", token}})
	}
	view := map[string]any{"schemaVersion": 1, "root": root, "observedAt": nowISO(), "order": "task-id-ascending", "consistency": "membership-checked-live-states", "totalTasks": len(before.entries), "items": items, "entryErrors": entryErrors, "hasMore": hasMore, "nextCursor": cursor, "benchmarkValid": false, "resultScope": "component-process-lifecycle"}
	return outputNext("task.list", orderedObjectJSON(view, "schemaVersion root observedAt order consistency totalTasks items entryErrors hasMore nextCursor benchmarkValid resultScope"), pretty, next), true
}

func decodeTaskCursor(token string, cur *taskCursor) bool {
	if len(token) > 1024 {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || base64.RawURLEncoding.EncodeToString(raw) != token {
		return false
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	if _, ok := objectFields(obj, []string{"version", "scope", "membership", "after"}, nil); !ok {
		return false
	}
	if obj["version"] != float64(1) {
		return false
	}
	cur.Scope, _ = obj["scope"].(string)
	cur.Membership, _ = obj["membership"].(string)
	cur.After, _ = obj["after"].(string)
	return digestPattern.MatchString(cur.Scope) && digestPattern.MatchString(cur.Membership) && taskIDPattern.MatchString(cur.After)
}
