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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Invoke one preparation or read action. A failure may have happened after an
// intent was recorded: never fall through to a second submission.
func httpRunComponent(ctx context.Context, dist, action string, input any) (map[string]json.RawMessage, error) {
	argv := []string{filepath.Join(dist, "http-run.js"), action}
	var body io.Reader
	if action == "--summary" {
		argv = append(argv, input.(string))
	} else {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	var result map[string]json.RawMessage
	err := nodeValue(ctx, "HTTP run", argv, body, &result)
	return result, err
}

type httpRunRequest struct {
	File       string         `json:"file"`
	Options    map[string]any `json:"options"`
	CancelAtMs *int64         `json:"cancelAtMs,omitempty"`
}

// Field order also preserves the original bytes of run.json for consumers
// that track the receipt itself as evidence.
type httpPreview struct {
	Directory           string `json:"directory"`
	Root                string `json:"root"`
	ProfileFile         string `json:"profileFile"`
	Engine              string `json:"engine"`
	Units               int64  `json:"units"`
	FixedWindowMs       int64  `json:"fixedWindowMs"`
	MaxExecutionMs      int64  `json:"maxExecutionMs"`
	BudgetMode          string `json:"budgetMode"`
	CleanupReserveMs    int64  `json:"cleanupReserveMs"`
	Scope               string `json:"scope"`
	BudgetSemantics     string `json:"budgetSemantics"`
	PerformanceAccepted bool   `json:"performanceAccepted"`
}
type httpRunReceipt struct {
	SchemaVersion int    `json:"schemaVersion"`
	Kind          string `json:"kind"`
	httpPreview
	RawDirectory string `json:"rawDirectory"`
	ReportJSON   string `json:"reportJson"`
	ReportHTML   string `json:"reportHtml"`
	Written      bool   `json:"written"`
	RequestID    string `json:"requestId"`
	TaskID       string `json:"taskId"`
	ProfileSHA   string `json:"profileSha256"`
	Acknowledged bool   `json:"submissionAcknowledged"`
	PlanDigest   string `json:"planDigest,omitempty"`
	TaskPlan     string `json:"taskPlan,omitempty"`
}

func (r httpRunReceipt) save() error {
	raw, err := jsJSON(r)
	if err != nil {
		return err
	}
	return syncBytes(filepath.Join(r.Directory, "run.json"), append(raw, '\n'))
}

func httpExecutionCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	if a.Path == "http engine register" {
		return httpRegisterCommand(a, dist, contracts, pretty)
	}
	if a.Path == "http plan" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if prepared, code, handled := nativeHTTPPlan(ctx, dist, a.Args[0].(string), a.optionValues()["out"].(string), contracts); handled {
			if code != 0 {
				return code, true
			}
			prepared.Frozen = nil
			next := []any{configNext{"execute", []string{"hgbench", "task", "run", "--plan", prepared.TaskPlan, "--detach"}}}
			return outputNext("http.plan", prepared, pretty, next), true
		}
		plan, err := httpRunComponent(ctx, dist, "--plan", map[string]any{"file": a.Args[0], "out": a.optionValues()["out"]})
		if err != nil {
			return commandOutcome(err), true
		}
		var path string
		if json.Unmarshal(plan["taskPlan"], &path) != nil || !filepath.IsAbs(path) {
			return commandError("INTERNAL_ERROR", "Invalid exported HTTP task path", 6), true
		}
		next := []any{map[string]any{"kind": "execute", "argv": []string{"hgbench", "task", "run", "--plan", path, "--detach"}}}
		return outputNext("http.plan", plan, pretty, next), true
	}
	if a.Path != "http run" {
		return 0, false
	}
	opts := a.optionValues()
	if opts["budgetMode"] != "total" && opts["budgetMode"] != "stage-sum" {
		return usageError("HTTP_RUN_BUDGET", "budget-mode must be total or stage-sum"), true
	}
	opts["root"] = a.Root
	return executeHTTPRun(context.Background(), httpRunRequest{File: a.Args[0].(string), Options: opts}, dist, contracts, opts["detach"] == true, pretty), true
}
func httpProfileProtocol(dist string) int {
	var req httpRunRequest
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	ctx, cancel := workflowLifetime()
	defer cancel()
	return executeHTTPRun(ctx, req, dist, installedConfigContracts(dist), true, false)
}

// The SDK keeps stdin open until it receives the submission acknowledgement.
// EOF during preparation asks the owner to stop before launching another worker.
func workflowLifetime() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel() }()
	return ctx, cancel

}

func reserveHTTPRun(preview httpPreview, key, before string) (httpRunReceipt, error) {
	var r httpRunReceipt
	if key == "" {
		random, err := uuid()
		if err != nil {
			return r, err
		}
		key = "http-" + random
	}
	id, ok := taskIDForKey(key)
	if !ok {
		return r, invalidConfig("INVALID_REQUEST_ID", "request-id must be 1..128 visible ASCII characters")
	}
	if err := os.MkdirAll(filepath.Dir(preview.Directory), 0700); err != nil {
		return r, err
	}
	if err := os.Mkdir(preview.Directory, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return r, &workflowFault{Code: "HTTP_RUN_EXISTS", Message: "Run directory already exists. Inspect run.json or intent.json and query its original task; choose a new directory for a new run.", ExitCode: 4}
		}
		return r, err
	}
	rawDir := filepath.Join(preview.Directory, "evidence")
	r = httpRunReceipt{SchemaVersion: 1, Kind: "http-run", httpPreview: preview, RawDirectory: rawDir, ReportJSON: filepath.Join(rawDir, "analysis", "report.json"),
		ReportHTML: filepath.Join(rawDir, "analysis", "report.html"), Written: true, RequestID: key, TaskID: id, ProfileSHA: before}
	if err := r.save(); err != nil {
		return r, err
	}
	return r, nil
}

func executeHTTPRun(parent context.Context, req httpRunRequest, dist string, contracts map[string]json.RawMessage, detach, pretty bool) int {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	// Release before a foreground wait: interrupting the display must leave a
	// submitted task running under its owning worker.
	defer stop()
	var deadline time.Time
	if req.CancelAtMs != nil {
		now := time.Now()
		deadline = now.Add(time.UnixMilli(*req.CancelAtMs).Sub(now))
	}
	inspection, err := inspectHTTPRun(ctx, req, dist, contracts)
	if err != nil {
		return commandOutcome(err)
	}
	if ctx.Err() != nil {
		return commandError("INTERNAL_ERROR", "HTTP run interrupted during preparation", 6)
	}
	if req.Options["dryRun"] == true {
		return output("http.run", struct {
			httpPreview
			Written    bool `json:"written"`
			Dispatched bool `json:"dispatched"`
		}{httpPreview: inspection.Preview}, pretty)
	}
	key, _ := req.Options["requestId"].(string)
	r, task, err := submitHTTPRun(ctx, inspection, dist, key, deadline, false)
	if err != nil {
		return commandOutcome(err)
	}
	stop()
	return presentHTTPRun(r, task, dist, detach, pretty)
}

// Reserve, freeze and dispatch exactly one run. Return its durable identity
// even if the final acknowledgement cannot be saved after dispatch.
func submitHTTPRun(ctx context.Context, inspection httpInspection, dist, key string, deadline time.Time, foreground bool) (httpRunReceipt, json.RawMessage, error) {
	if ctx.Err() != nil {
		return httpRunReceipt{}, nil, errors.New("HTTP run interrupted during preparation")
	}
	if len(inspection.Input) == 0 {
		return httpRunReceipt{}, nil, errors.New("Missing validated HTTP input")
	}
	if inspection.Preview.Engine == "go-http-v1" && !foreground {
		warnTimeNamespace()
	}
	r, err := reserveHTTPRun(inspection.Preview, key, inspection.ProfileSHA)
	if err != nil {
		return r, nil, err
	}
	frozen, err := freezeHTTPRun(ctx, dist, r, inspection.Input)
	if err != nil {
		return r, nil, err
	}
	current, _, err := fileDigest(r.ProfileFile)
	if err != nil {
		return r, nil, err
	}
	if current != r.ProfileSHA {
		return r, nil, &workflowFault{Code: "HTTP_RUN_PROFILE_CHANGED", Message: "Profile changed during preparation; no task was submitted. Keep this attempt and use a new directory.", ExitCode: 5}
	}
	var timeout *int64
	if !deadline.IsZero() {
		ms := time.Until(deadline).Milliseconds() - r.CleanupReserveMs
		if ms < 1 {
			return r, nil, invalidConfig("HTTP_RUN_DEADLINE", "Whole-run deadline expired during preparation; no task submitted")
		}
		timeout = &ms
	}
	if ctx.Err() != nil {
		return r, nil, errors.New("HTTP run interrupted during preparation")
	}
	task, digest, err := dispatchHTTPPlan(ctx, dist, r.Root, r.RequestID, frozen, timeout, foreground)
	if err != nil {
		return r, nil, err
	}
	r.Acknowledged, r.PlanDigest, r.TaskPlan = true, digest, filepath.Join(r.Root, "tasks", r.TaskID, "plan.json")
	if err := r.save(); err != nil {
		return r, nil, err
	}
	return r, task, nil
}

// Use the existing bounded task log only when the foreground workflow failed.
// Do not replay a potentially large trace or copy arbitrary stderr into CLI JSON.
func explainMissingReport(summary map[string]any, r httpRunReceipt) {
	if summary["reason"] != "INPUT_UNREADABLE" {
		return
	}
	dir := filepath.Join(r.Root, "tasks", r.TaskID)
	summary["stderr"] = filepath.Join(dir, "stderr.log")
	summary["rawManifest"] = filepath.Join(r.RawDirectory, "raw.lock.json")
	log, ok := taskLog(dir, "stderr")
	if !ok {
		return
	}
	tail, _ := log["text"].(string)
	for _, line := range strings.Split(tail, "\n") {
		if detail, ok := strings.CutPrefix(line, "analyze workflow evidence: "); ok {
			summary["reason"] = "REPORT_EVIDENCE"
			summary["stage"] = "RAW_VERIFICATION"
			summary["diagnostic"] = limitedMessage(detail, 1000)
			return
		}
	}
}

func presentHTTPRun(r httpRunReceipt, task json.RawMessage, dist string, detach, pretty bool) int {
	data := struct {
		httpRunReceipt
		Task    any `json:"task"`
		Summary any `json:"summary,omitempty"`
	}{httpRunReceipt: r, Task: task}
	next := taskNext(r.Root, r.TaskID)
	if detach {
		return outputNext("http.run", data, pretty, next)
	}
	state, ok := snapshot(r.Root, r.TaskID)
	if !ok {
		return commandError("TASK_METADATA_UNREADABLE", "Cannot inspect submitted task "+r.TaskID+"; query the original request", 3)
	}
	state, err := followTaskState(context.Background(), r.Root, r.TaskID, state, time.Time{}, 0, nil)
	if err != nil {
		return commandError("TASK_METADATA_UNREADABLE", err.Error(), 3)
	}
	data.Task = state
	summary := readHTTPSummary(r.ReportJSON)
	if summary.Handled {
		if state["state"] != "completed" {
			explainMissingReport(summary.Data, r)
		}
		data.Summary = summary.Data
	} else {
		original, err := httpRunComponent(context.Background(), dist, "--summary", r.ReportJSON)
		if err != nil {
			return commandOutcome(err)
		}
		data.Summary = original
	}
	code := outputNext("http.run", data, pretty, next)
	if code == 0 && (state["state"] != "completed" || state["interrupted"] == true) {
		return 6
	}
	return code
}

func dispatchHTTPPlan(ctx context.Context, dist, root, key string, raw json.RawMessage, timeout *int64, foreground bool) (json.RawMessage, string, error) {
	frozen, ok, err := parseFrozen(ctx, raw, false)
	if err != nil {
		r := failedSubmit(err)
		return nil, "", r.workflowError()
	}
	if ok && (timeout == nil || (*timeout >= 100 && *timeout <= 7*24*60*60*1000)) {
		if timeout != nil {
			raw, err = retimeHTTPPlan(raw, *timeout)
			if err != nil {
				return nil, "", err
			}
			// Revalidate the plan to bind the submitted state to the new timeout.
			frozen, ok, err = parseFrozen(ctx, raw, false)
			if err != nil || !ok {
				return nil, "", errors.New("Invalid adjusted HTTP task plan")
			}
		}
		var owner *foregroundTaskOwner
		if foreground {
			owner = &foregroundTaskOwner{PID: os.Getpid()}
		}
		reply := submitFrozen(ctx, root, dist, key, raw, frozen, owner)
		if reply.Error != nil {
			return nil, "", reply.workflowError()
		}
		task, _ := json.Marshal(reply.Data)
		return task, frozen.Digest, nil
	}
	// A declined native plan has not reserved a task. Preserve v1 schema and
	// digest behavior for unusual JS strings or an out-of-range child timeout.
	input := map[string]any{"root": root, "requestId": key, "frozen": raw}
	if foreground {
		// This worker will be forked by the compatibility process, so its
		// immediate parent cannot identify the real attempt owner.
		pid := os.Getpid()
		start, err := processStart(pid)
		if err != nil {
			return nil, "", err
		}
		if start == "" {
			return nil, "", errors.New("Cannot identify the foreground throughput controller")
		}
		input["foreground"] = foregroundTaskOwner{PID: pid, Start: start}
	}
	if timeout != nil {
		input["timeoutMs"] = *timeout
	}
	reply, err := httpRunComponent(ctx, dist, "--submit-compat", input)
	if err != nil {
		return nil, "", err
	}
	var digest string
	if json.Unmarshal(reply["digest"], &digest) != nil || len(reply["task"]) == 0 {
		return nil, "", errors.New("Invalid HTTP submission acknowledgement")
	}
	return reply["task"], digest, nil
}

// The v1 digest sorts object keys; the saved wire document preserves field order.
func retimeHTTPPlan(raw json.RawMessage, timeout int64) (json.RawMessage, error) {
	var content map[string]any
	if err := json.Unmarshal(raw, &content); err != nil {
		return nil, err
	}
	delete(content, "digest")
	var doc taskDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	plan, ok := content["plan"].(map[string]any)
	if !ok {
		return nil, errors.New("Invalid frozen task plan")
	}
	if unpairedJSONSurrogate(raw) {
		files, ok := frozenFiles(content["files"])
		if !ok {
			return nil, errProtocolCompatibility
		}
		var err error
		_, doc.Files, err = preserveFrozenPaths(raw, plan, files)
		if err != nil {
			return nil, err
		}
		content["files"] = doc.Files
	}
	plan["timeoutMs"] = timeout
	data, err := jsJSON(content)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	doc.Digest, doc.Plan = hex.EncodeToString(sum[:]), taskPlanWire(plan)
	return jsJSON(doc)
}

// The graph probe has its own preparation budget. Freeze the actual remaining
// child timeout at submission using the same digest and task store as HTTP runs.
func windowedTaskProtocol(dist, root string) int {
	var req struct {
		Frozen               json.RawMessage
		DeadlineMs, BudgetMs int64
	}
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	owner, release := workflowLifetime()
	defer release()
	now := time.Now()
	deadline := now.Add(time.UnixMilli(req.DeadlineMs).Sub(now))
	task, err := submitWindowedTask(owner, dist, root, req.Frozen, req.BudgetMs, deadline, false)
	if err != nil {
		return commandOutcome(err)
	}
	return output("task.run", task, false)
}

func submitWindowedTask(owner context.Context, dist, root string, frozen json.RawMessage, budget int64, deadline time.Time, foreground bool) (json.RawMessage, error) {
	remaining := min(budget, time.Until(deadline).Milliseconds())
	if remaining < 1000 {
		return nil, invalidConfig("THROUGHPUT_CANCELLED", "Stopped during initialization preparation")
	}
	ctx, cancel := context.WithDeadline(owner, deadline)
	defer cancel()
	task, _, err := dispatchHTTPPlan(ctx, dist, root, "", frozen, &remaining, foreground)
	return task, err
}
