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
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type comparisonRequest struct {
	Component, Node string
	Args            []string
}

// Each stream keeps the original execFile byte budget. The caller receives the
// exact successful provider envelope; the SDK continues to expose its own JS values.
func (r comparisonRequest) run(parent context.Context, dist string) (json.RawMessage, error) {
	program := r.Node
	switch r.Component {
	case "comparison-workflow.py":
		program = componentPython()
	case "paired-evidence.mjs", "comparison-plan.mjs":
		if program == "" {
			program = "node"
		}
	default:
		return nil, errors.New("Invalid HTTP comparison component")
	}
	ctx, cancel := context.WithTimeout(parent, 330*time.Second)
	defer cancel()
	if r.Component == "paired-evidence.mjs" && nativeComponentEnabled(r.Node) {
		return r.report(ctx, dist)
	}
	if r.Component == "comparison-plan.mjs" && nativeComponentEnabled(r.Node) {
		if data, handled, err := r.planner(ctx, dist); handled {
			return data, err
		}
	}
	path := filepath.Join(filepath.Dir(dist), "components", "http", r.Component)
	stdout, stderr, err := adapterOutput(ctx, program, append([]string{path}, r.Args...), 16<<20, syscall.SIGTERM)
	raw := bytes.TrimSpace(stdout)
	if err != nil {
		status := 6
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			status = 3
		}
		f := checkpointFault("HTTP_COMPARISON_FAILED", "Comparison component failed; inspect its diagnostic and the same attempt", status)
		if len(raw) == 0 {
			raw = bytes.TrimSpace(stderr)
		}
		if json.Valid(raw) {
			f.Details = raw
		} else {
			f.Details, _ = jsJSON(map[string]json.RawMessage{"diagnostic": diagnosticPrefix(stderr, 2048)})
		}
		return nil, f
	}
	if !json.Valid(raw) {
		return nil, checkpointFault("HTTP_COMPARISON_PROTOCOL", "Comparison component returned invalid JSON", 6)
	}
	return raw, nil
}

func (r comparisonRequest) data(ctx context.Context, dist string) (json.RawMessage, error) {
	raw, err := r.run(ctx, dist)
	if err != nil {
		return nil, err
	}
	if string(raw) == "null" {
		return nil, errors.New("TypeError: Cannot read properties of null (reading 'ok')")
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	data := fields["data"]
	if string(fields["ok"]) != "true" || len(data) == 0 || (data[0] != '{' && data[0] != '[') {
		return nil, checkpointFault("HTTP_COMPARISON_PROTOCOL", "Unexpected comparison protocol response", 6)
	}
	return data, nil
}

func comparisonSDKCommand(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var req comparisonRequest
	if err := in.Decode(&req); err != nil {
		return commandOutcome(err)
	}
	ctx, cancel := whileConnected(in)
	defer cancel()
	raw, err := req.run(ctx, dist)
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.comparison.component", raw, false)
}

func comparisonCommand(a componentAction, dist string, pretty bool) (int, bool) {
	action, ok := strings.CutPrefix(a.Path, "http comparison ")
	if !ok {
		return 0, false
	}
	opts := a.optionValues()
	req := comparisonRequest{Component: "comparison-plan.mjs", Node: os.Getenv("HGBENCH_NODE")}
	next := []any{}
	var binding *comparisonTaskBinding
	var taskRoot string
	argPath := func(flag string, value any) bool {
		s, ok := value.(string)
		if !ok {
			return false
		}
		path, err := configAbs(s)
		if err != nil {
			return false
		}
		req.Args = append(req.Args, flag, path)
		return true
	}
	switch action {
	case "describe", "status", "stop":
		if action == "describe" && opts["execution"] != true {
			return 0, false
		}
		if py, set := os.LookupEnv("HGBENCH_PYTHON"); set && py == "" {
			return 0, false
		}
		req.Component = "comparison-workflow.py"
		req.Args = []string{action}
		if action != "describe" && a.Args[0] != "" && !argPath("--attempt", a.Args[0]) {
			return 0, false
		}
		req.Args = append(req.Args, "--json")
	case "prepare":
		if py, set := os.LookupEnv("HGBENCH_PYTHON"); set && py == "" {
			return 0, false
		}
		req.Component = "comparison-workflow.py"
		req.Args = []string{"freeze"}
		if !argPath("--runtime", a.Args[0]) || !argPath("--plan", opts["plan"]) {
			return 0, false
		}
		out := opts["out"].(string)
		path, outErr := configAbs(out)
		parent, parentErr := filepath.EvalSymlinks(filepath.Dir(path))
		var rootErr error
		taskRoot, rootErr = configAbs(a.Root)
		if out == "" || outErr != nil || parentErr != nil || rootErr != nil {
			return 0, false
		}
		budget, timeout, readErr := readComparisonBudgets(filepath.Join(req.Args[len(req.Args)-1], "plan.json"))
		if readErr != nil {
			return publicPlanReadError(readErr)
		}
		if timeout > 604800000 {
			return commandError("HTTP_COMPARISON_TASK_BUDGET", "Comparison plus cleanup exceeds the seven-day task limit; use a smaller explicit plan budget", 3), true
		}
		dir := filepath.Join(parent, filepath.Base(out))
		binding = &comparisonTaskBinding{Directory: dir, Budgets: budget}
		req.Args = append(req.Args, "--out", dir, "--json")
	case "plan":
		if !argPath("--input", a.Args[0]) || !argPath("--http-plan", opts["httpPlan"]) || !argPath("--out", opts["out"]) {
			return 0, false
		}
		next = append(next, nextCommand{"read", []string{"hgbench", "http", "comparison", "verify", req.Args[len(req.Args)-1]}})
	case "verify":
		if !argPath("--verify", a.Args[0]) {
			return 0, false
		}
	case "report":
		req.Component = "paired-evidence.mjs"
		if !argPath("--execution", a.Args[0]) || !argPath("--plan", opts["plan"]) || !argPath("--out", opts["out"]) {
			return 0, false
		}
	default:
		return 0, false
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	data, err := req.data(ctx, dist)
	if err != nil {
		var f *workflowFault
		if errors.As(err, &f) && len(f.Details) > 0 {
			f.Details = runtimeWireValue(f.Details)
		}
		return commandOutcome(err), true
	}
	if binding != nil {
		receipt, err := binding.finish(ctx, data)
		if err == nil && receipt.Pending != "" {
			body, _ := jsJSON(map[string]any{"reply": receipt, "binding": binding})
			err = nodeValue(ctx, "comparison task", []string{filepath.Join(dist, "http-comparison.js"), "--finish-workflow-task"}, bytes.NewReader(body), &receipt.Data)
		}
		if err != nil {
			return commandOutcome(err), true
		}
		data = receipt.Data
		next = append(next, nextCommand{"execute", []string{"hgbench", "--root", taskRoot, "task", "run", "--plan", filepath.Join(binding.Directory, "task.json"), "--detach"}})
	}
	return outputNext(strings.ReplaceAll(a.Path, " ", "."), runtimeWireValue(data), pretty, next), true
}
