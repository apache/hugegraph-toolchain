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
	"regexp"
	"strings"
	"syscall"
	"time"
)

type environmentRequest struct{ Action, Attempt, Settings string }

const environmentBudgetNote = "Container TTL is independent of task/SSH. Polling disk protection may overshoot one interval."

var environmentControlPath = regexp.MustCompile(`^(?:(?:conf/)?(?:graphs/)?[a-zA-Z0-9_.-]+|jvm-observation/(?:spec|plan|plan\.lock)\.json)$`)

func (r environmentRequest) run(parent context.Context, dist string, contracts map[string]json.RawMessage) (preparedTaskReply, error) {
	args := []string{filepath.Join(filepath.Dir(dist), "components", "http", "hugegraph-environment.py"), r.Action}
	timeout := 30 * time.Second
	switch r.Action {
	case "plan":
		if !filepath.IsAbs(r.Settings) {
			return preparedTaskReply{}, errors.New("Missing environment settings")
		}
		args = append(args, "--settings", r.Settings, "--out", r.Attempt)
		timeout = 300 * time.Second
	case "status", "stop":
		args = append(args, "--attempt", r.Attempt)
		if r.Action == "stop" {
			timeout = 90 * time.Second
		}
	default:
		return preparedTaskReply{}, errors.New("Unknown environment action")
	}
	if !filepath.IsAbs(r.Attempt) {
		return preparedTaskReply{}, errors.New("Missing environment attempt")
	}
	python, ok := os.LookupEnv("HGBENCH_PYTHON")
	if !ok {
		python = "python3"
	}
	ctx, stop := context.WithTimeout(parent, timeout)
	defer stop()
	stdout, stderr, err := adapterOutput(ctx, python, args, 2<<20, syscall.SIGTERM)
	if err != nil {
		code := 6
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			code = 3
		}
		f := checkpointFault("HTTP_ENVIRONMENT_FAILED", "Environment component failed; inspect its diagnostic and same attempt", code)
		f.Details = bytes.TrimSpace(stdout)
		if !json.Valid(f.Details) {
			f.Details, _ = jsJSON(map[string]json.RawMessage{"diagnostic": diagnosticPrefix(stderr, 2048)})
		}
		return preparedTaskReply{}, f
	}
	raw := bytes.TrimSpace(stdout)
	// The installed V8 version determines the SDK SyntaxError or the error
	// from reading a property of null. Hand off the saved bytes, never the action.
	if !json.Valid(raw) || string(raw) == "null" {
		return preparedTaskReply{Pending: "decode", Body: stdout}, nil
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var version float64
	var command string
	data := fields["data"]
	if json.Unmarshal(fields["schemaVersion"], &version) != nil || version != 1 || string(fields["ok"]) != "true" || json.Unmarshal(fields["command"], &command) != nil || command != r.Action ||
		len(data) == 0 || (data[0] != '{' && data[0] != '[' && string(data) != "null") {
		return preparedTaskReply{}, checkpointFault("HTTP_ENVIRONMENT_PROTOCOL", "Invalid environment component response", 6)
	}
	if r.Action != "plan" {
		return preparedTaskReply{Data: data}, nil
	}
	if string(data) == "null" {
		return preparedTaskReply{Pending: "decode", Body: stdout}, nil
	}
	return r.finish(parent, contracts, data, python)
}

func (r environmentRequest) finish(ctx context.Context, contracts map[string]json.RawMessage, data json.RawMessage, python string) (preparedTaskReply, error) {
	obj, err := readGraphState(data)
	var bound string
	if err != nil || json.Unmarshal(obj.get("attempt"), &bound) != nil || bound != r.Attempt || string(obj.get("executed")) != "false" {
		return preparedTaskReply{}, checkpointFault("HTTP_ENVIRONMENT_PROTOCOL", "Environment attempt identity differs", 6)
	}
	pending := preparedTaskReply{Pending: "plan", Data: data}
	planFile := filepath.Join(r.Attempt, "plan.json")
	raw, err := configFile(planFile, 8<<20)
	var plan map[string]json.RawMessage
	var controls []map[string]any
	if err != nil || json.Unmarshal(raw, &plan) != nil || json.Unmarshal(plan["controlFiles"], &controls) != nil || len(controls) < 1 || len(controls) > 32 {
		return pending, nil
	}
	settings, err := normalizeConfig(contracts, "http-environment-settings", plan["settings"])
	var options struct {
		Mode   string
		Budget struct{ WallSeconds, StartupSeconds, ShutdownSeconds int }
	}
	if err != nil || json.Unmarshal(settings, &options) != nil {
		return pending, nil
	}
	tracked := []string{planFile, filepath.Join(r.Attempt, "plan.lock.json")}
	for _, f := range controls {
		name, _ := f["path"].(string)
		sha, _ := f["sha256"].(string)
		if len(f) != 3 || !environmentControlPath.MatchString(name) || !digestPattern.MatchString(sha) || !withinInt(f["bytes"], 0, maxJSSafeInteger) {
			return pending, nil
		}
		tracked = append(tracked, filepath.Join(r.Attempt, name))
	}
	budget := options.Budget
	command := []string{python, filepath.Join(r.Attempt, "hugegraph-environment.py"), "serve", "--attempt", r.Attempt}
	task := taskPlanDocument{1, "component-task", "hugegraph-http-" + options.Mode, command, r.Attempt, tracked, "database", (budget.WallSeconds + budget.StartupSeconds + budget.ShutdownSeconds + 300) * 1000, min(30000, (budget.ShutdownSeconds+5)*1000), 1048576}
	if err := publishWorkflowTask(ctx, r.Attempt, task, obj); err != nil {
		return preparedTaskError(err, data)
	}
	obj.set("actualModeVerified", false)
	obj.set("performanceAccepted", false)
	obj.set("budgetSemantics", environmentBudgetNote)
	return preparedTaskReply{Data: obj.wire()}, nil
}

func environmentSDKCommand(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var req environmentRequest
	if err := in.Decode(&req); err != nil {
		return commandOutcome(err)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	reply, err := req.run(ctx, dist, installedConfigContracts(dist))
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.environment."+req.Action, reply, false)
}

func httpEnvironmentCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	action, ok := strings.CutPrefix(a.Path, "http environment ")
	if !ok {
		return 0, false
	}
	if python, set := os.LookupEnv("HGBENCH_PYTHON"); set && python == "" {
		return 0, false
	}
	req := environmentRequest{Action: action}
	var root string
	var err error
	switch action {
	case "plan":
		file := a.Args[0].(string)
		raw, e := configFile(file, 65536)
		if e != nil {
			return configCommandResult("http.environment.plan", nil, nil, e, pretty, false)
		}
		if _, e = normalizeConfigFile(contracts, "http-environment-settings", raw, file); e != nil {
			return configCommandResult("http.environment.plan", nil, nil, e, pretty, false)
		}
		root, err = configAbs(a.Root)
		if err != nil {
			return 0, false
		}
		req.Settings, err = configAbs(file)
		out := a.optionValues()["out"].(string)
		path, e := configAbs(out)
		if err != nil || e != nil || out == "" {
			return 0, false
		}
		parent, e := filepath.EvalSymlinks(filepath.Dir(path))
		if e != nil {
			return 0, false
		}
		req.Attempt = filepath.Join(parent, filepath.Base(out))
	case "status", "stop":
		req.Attempt, err = configAbs(a.Args[0].(string))
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	reply, err := req.run(ctx, dist, contracts)
	if err != nil {
		var f *workflowFault
		if errors.As(err, &f) && len(f.Details) > 0 {
			f.Details = runtimeWireValue(f.Details)
		}
		return commandOutcome(err), true
	}
	if reply.Pending != "" {
		body, _ := jsJSON(map[string]any{"reply": reply, "action": req.Action, "attempt": req.Attempt})
		err = nodeValue(ctx, "environment receipt", []string{filepath.Join(dist, "http-environment.js"), "--finish-environment"}, bytes.NewReader(body), &reply.Data)
		if err != nil {
			return commandOutcome(err), true
		}
	}
	next := []any{}
	if action == "plan" {
		next = append(next, nextCommand{"execute", []string{"hgbench", "--root", root, "task", "run", "--plan", filepath.Join(req.Attempt, "task.json"), "--detach"}})
	}
	return outputNext(strings.ReplaceAll(a.Path, " ", "."), runtimeWireValue(reply.Data), pretty, next), true
}
