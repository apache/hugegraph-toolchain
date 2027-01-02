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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"unicode/utf16"
)

type preparedTaskReply struct {
	Data    json.RawMessage `json:"data,omitempty"`
	Pending string          `json:"pending,omitempty"`
	Body    []byte          `json:"body,omitempty"`
	File    *artifactFault  `json:"file,omitempty"`
}

func preparedTaskError(err error, data json.RawMessage) (preparedTaskReply, error) {
	if errors.Is(err, errProtocolCompatibility) {
		return preparedTaskReply{Pending: "freeze", Data: data}, nil
	}

	var f *os.PathError
	if errors.As(err, &f) {
		return preparedTaskReply{Pending: "file-error", File: artifactIO(f.Op, f.Path, f.Err)}, nil
	}
	var link *os.LinkError
	if errors.As(err, &link) {
		fault := artifactIO(link.Op, link.Old, link.Err)
		fault.Dest = link.New
		return preparedTaskReply{Pending: "file-error", File: fault}, nil
	}
	return preparedTaskReply{}, err
}

func publishWorkflowTask(ctx context.Context, dir string, task taskPlanDocument, obj *graphState) error {
	source, _ := jsJSON(task)
	taskPath := filepath.Join(dir, "task.json")
	if err := writeSnapshotJSON(filepath.Join(dir, "task.source.json"), source); err != nil {
		return err
	}
	doc, ok := freezePlanContext(ctx, source, dir)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ok {
		return errProtocolCompatibility
	}
	body, err := jsJSON(doc)
	if err != nil {
		return err
	}
	if err = writeSnapshotJSON(taskPath, body); err != nil {
		return err
	}
	obj.set("taskPlan", taskPath)
	obj.set("taskPlanDigest", doc.Digest)

	return nil
}

type workflowTaskBinding struct {
	Directory       string         `json:"directory"`
	Budgets         map[string]any `json:"budgets"`
	TaskRoot        string         `json:"taskRoot,omitempty"`
	StatusDirectory string         `json:"statusDirectory,omitempty"`
}

// Zod counts UTF-16 code units for this path maximum.
func capacityProgramPath(path string) bool {
	return strings.HasPrefix(path, "/") && !strings.ContainsAny(path, "\r\n\x00,") && len(utf16.Encode([]rune(path))) <= 2048
}

func calibrationBudgets(runtime map[string]any) (map[string]any, bool) {
	values, _ := runtime["budgets"].(map[string]any)
	if runtime["kind"] != "http-calibration-runtime" || !withinInt(values["prepareMilliseconds"], 1000, 604800000) || !withinInt(values["maxRunMilliseconds"], 1000, 604800000) || !withinInt(values["cleanupMilliseconds"], 5000, 20000) {
		return nil, false
	}
	return map[string]any{"prepareMilliseconds": values["prepareMilliseconds"], "maxRunMilliseconds": values["maxRunMilliseconds"], "cleanupMilliseconds": values["cleanupMilliseconds"]}, true
}

func workflowObject(path string, limit int64) (map[string]any, bool) {
	raw, err := configFile(path, limit)
	var obj map[string]any
	if err != nil || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func (b workflowTaskBinding) finish(ctx context.Context, family string, data json.RawMessage) (preparedTaskReply, error) {
	pending := preparedTaskReply{Pending: "plan", Data: data}
	dir := b.Directory
	if !filepath.IsAbs(dir) {
		return pending, nil
	}
	workflow, ok := workflowObject(filepath.Join(dir, "workflow.json"), 16<<20)
	if !ok {
		return pending, nil
	}
	runtime, _ := workflow["runtime"].(map[string]any)
	comparison, _ := runtime["comparisonRuntime"].(map[string]any)
	python, _ := comparison["hostPython"].(string)
	version, defined := comparison["schemaVersion"]
	if python == "" || defined && version != 1.0 && version != 2.0 {
		return pending, nil
	}
	var reply map[string]any
	if json.Unmarshal(data, &reply) != nil {
		return pending, nil
	}
	sha, _ := reply["planSha256"].(string)
	if reply["attempt"] != dir || reply["executed"] != false || !digestPattern.MatchString(sha) {
		return pending, nil
	}
	var files []string
	var name string
	var timeout int
	if family == "capacity" {
		if !capacityProgramPath(python) || !reflect.DeepEqual(runtime["budgets"], b.Budgets) ||
			!withinInt(workflow["maxRunMilliseconds"], 30000, 604800000) || reply["maxRunMilliseconds"] != workflow["maxRunMilliseconds"] {
			return pending, nil
		}
		phase, _ := reply["phase"].(string)
		var pair []string
		switch phase {
		case "exploration":
			pair = []string{"capacity-plan.json", "capacity.lock.json"}
		case "confirmation":
			pair = []string{"confirmation-plan.json", "confirmation.lock.json"}
		default:
			return pending, nil
		}
		if !reflect.DeepEqual(reply["planFiles"], []any{pair[0], pair[1]}) {
			return pending, nil
		}
		plan, ok := workflowObject(filepath.Join(dir, "capacity", pair[0]), 16<<20)
		if _, hasDigest := plan["planDigest"].(string); !ok || !hasDigest || plan["phase"] != phase {
			return pending, nil
		}
		files = []string{"capacity-workflow.py", "calibration-workflow.py", "comparison-workflow.py", "comparison-runtime.json", "execution-runtime.json", "workflow.json", "workflow.lock.json", "capacity/" + pair[0], "capacity/" + pair[1]}
		name = "http-capacity-" + phase
		timeout = int(workflow["maxRunMilliseconds"].(float64))
	} else {
		budgets, ok := calibrationBudgets(runtime)
		if !ok || !reflect.DeepEqual(budgets, b.Budgets) {
			return pending, nil
		}
		name = "http-calibration-cohort"
		timeout = int(budgets["maxRunMilliseconds"].(float64)+budgets["cleanupMilliseconds"].(float64)) + 10000
		files = []string{"calibration-workflow.py", "comparison-workflow.py", "workflow.json", "workflow.lock.json", "calibration/plan.json", "calibration/plan.lock.json"}
	}
	if version == 2.0 {
		files = append(files, "go-comparison-runtime.py", "go-process-observer.py", "go-clock-probe.py")
	}
	for i, file := range files {
		files[i] = filepath.Join(dir, file)
	}
	program := filepath.Join(dir, family+"-workflow.py")
	task := taskPlanDocument{1, "component-task", name, []string{python, "-B", program, "run", "--attempt", dir}, dir, files, "database", timeout, 30000, 1048576}
	obj, err := readGraphState(data)
	if err != nil {
		return pending, nil
	}
	if err := publishWorkflowTask(ctx, dir, task, obj); err != nil {
		return preparedTaskError(err, data)
	}
	obj.set("replayAllowed", false)
	if family == "capacity" {
		obj.set("executed", false)
		obj.set("performanceAccepted", false)
	}
	return preparedTaskReply{Data: obj.wire()}, nil
}

func prepareGroupedCommand(a componentAction, contracts map[string]json.RawMessage, req httpComponentRequest) (int, bool) {
	opts := a.optionValues()
	input, err := configAbs(a.Args[0].(string))
	if err != nil {
		return 0, false
	}
	plan, e1 := configAbs(opts["plan"].(string))
	out := opts["out"].(string)
	path, e2 := configAbs(out)
	if e1 != nil || e2 != nil || out == "" {
		return 0, false
	}
	limit := int64(65536)
	if req.Family == "calibration" {
		limit = 8 << 20
	}
	raw, err := configFile(input, limit)
	if err != nil {
		return configCommandResult("http."+req.Family+".prepare", nil, nil, err, req.Pretty, false)
	}
	if req.Family == "capacity" {
		raw, err = normalizeConfig(contracts, "http-capacity-execution-runtime", raw)
		if err != nil {
			return 0, false
		}
	}
	var runtime map[string]any
	if json.Unmarshal(raw, &runtime) != nil {
		return 0, false
	}
	if req.Family == "capacity" {
		window, _ := runtime["cleanWindow"].(map[string]any)
		executable, _ := window["systemctlExecutable"].(string)
		if !capacityProgramPath(executable) {
			return 0, false
		}
	}
	budgets, ok := runtime["budgets"].(map[string]any)
	if req.Family == "calibration" {
		budgets, ok = calibrationBudgets(runtime)
		if ok && budgets["maxRunMilliseconds"].(float64)+budgets["cleanupMilliseconds"].(float64)+10000 > 604800000 {
			return commandError("HTTP_CALIBRATION_TASK_BUDGET", "Cohort and cleanup exceed seven-day task limit", 3), true
		}
	}
	if !ok {
		return 0, false
	}
	root, e := configAbs(a.Root)
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if e != nil || err != nil {
		return 0, false
	}
	dir := filepath.Join(parent, filepath.Base(out))
	req.Task = &workflowTaskBinding{Directory: dir, Budgets: budgets, TaskRoot: root, StatusDirectory: path}
	req.Args = []string{"prepare", "--runtime", input, "--plan", plan, "--out", dir}
	req.TimeoutMs = int(budgets["prepareMilliseconds"].(float64)) + 30000
	if req.Family == "calibration" {
		req.TimeoutMs = int(budgets["prepareMilliseconds"].(float64)) + 10000
	}
	return runGroupedCommand(req)
}
