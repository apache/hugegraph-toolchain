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
	"path/filepath"
)

// Retain passthrough budget fields and their order for the original
// JSON.stringify comparison. Schema fields come first in declaration order.
type comparisonTaskBinding struct {
	Directory string          `json:"directory"`
	Budgets   json.RawMessage `json:"budgets"`
}

func readComparisonBudgets(path string) (json.RawMessage, int, error) {
	raw, err := configFile(path, 16<<20)
	if err != nil {
		return nil, 0, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, 0, errProtocolCompatibility
	}
	budgets, timeout, ok := comparisonBudgets(fields["budgets"])
	if !ok {
		return nil, 0, errProtocolCompatibility
	}
	return budgets, timeout, nil
}

func comparisonBudgets(raw json.RawMessage) (json.RawMessage, int, bool) {
	if !json.Valid(raw) {
		return nil, 0, false
	}
	obj, err := readGraphState(runtimeWireValue(raw))
	if err != nil {
		return nil, 0, false
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil || !withinInt(values["maxTotalMilliseconds"], 1, 604800000) || !withinInt(values["stopMs"], 1, 300000) || !withinInt(values["sealAndAnalyzeMs"], 1, 300000) {
		return nil, 0, false
	}
	mode, hasMode := values["budgetMode"]
	if hasMode && mode != "total" && mode != "stage-sum" {
		return nil, 0, false
	}
	timeout := int(values["maxTotalMilliseconds"].(float64))
	if mode != "total" {
		timeout += int(values["stopMs"].(float64)+values["sealAndAnalyzeMs"].(float64)) + 10000
	}
	canonical := &graphState{indices: map[string]int{}}
	for _, key := range []string{"maxTotalMilliseconds", "budgetMode", "stopMs", "sealAndAnalyzeMs"} {
		if val := obj.get(key); val != nil {
			canonical.set(key, val)
			obj.remove(key)
		}
	}
	obj.remove("__proto__")
	canonical.fields = append(canonical.fields, obj.fields...)
	return runtimeWireValue(canonical.wire()), timeout, true
}

func (b comparisonTaskBinding) finish(ctx context.Context, data json.RawMessage) (preparedTaskReply, error) {
	pending := preparedTaskReply{Pending: "plan", Data: data}
	obj, err := readGraphState(data)
	var attempt string
	if err != nil || !filepath.IsAbs(b.Directory) || json.Unmarshal(obj.get("attempt"), &attempt) != nil || attempt != b.Directory || string(obj.get("executed")) != "false" {
		return preparedTaskReply{}, checkpointFault("HTTP_COMPARISON_PROTOCOL", "Comparison attempt identity differs", 6)
	}
	runtime, ok := workflowObject(filepath.Join(attempt, "runtime.json"), 64<<20)
	settings, _ := runtime["settings"].(map[string]any)
	python, _ := settings["hostPython"].(string)
	version := runtime["schemaVersion"]
	identities, hasIdentities := runtime["identities"].(map[string]any)
	binary, hasBinary := identities["goBinary"]
	goIdentity, _ := binary.(map[string]any)
	goPath, _ := goIdentity["path"].(string)
	if !ok || !hasIdentities || python == "" || (version != 1.0 && version != 2.0) || ((hasBinary || version == 2.0) && goPath == "") {
		return pending, nil
	}
	actual, timeout, readErr := readComparisonBudgets(filepath.Join(attempt, "comparison", "plan.json"))
	original, _, bound := comparisonBudgets(b.Budgets)
	if readErr != nil || !bound {
		return pending, nil
	}
	if !bytes.Equal(actual, original) {
		return preparedTaskReply{}, checkpointFault("HTTP_COMPARISON_PROTOCOL", "Comparison budget changed during preparation", 6)
	}
	files := []string{"comparison-workflow.py", "runtime.json", "runtime.lock.json", "comparison/plan.json", "comparison/plan.lock.json"}
	if version == 2.0 {
		files = append(files, "go-comparison-runtime.py", "go-process-observer.py", "go-clock-probe.py",
			"go-clock-proof/producer.py", "go-clock-proof/proof.json", "go-clock-proof/raw.lock.json", "go-clock-proof/stderr.txt")
	}
	for i, name := range files {
		files[i] = filepath.Join(attempt, name)
	}
	if version == 2.0 {
		files = append(files, goPath)
	}
	task := taskPlanDocument{1, "component-task", "http-comparison",
		[]string{python, filepath.Join(attempt, "comparison-workflow.py"), "run", "--attempt", attempt},
		attempt, files, "database", timeout, 30000, 1048576}
	if err := publishWorkflowTask(ctx, attempt, task, obj); err != nil {
		return preparedTaskError(err, data)
	}
	obj.set("replayAllowed", false)
	return preparedTaskReply{Data: obj.wire()}, nil
}

func comparisonTaskSDKCommand() int {
	in := json.NewDecoder(os.Stdin)
	var req struct {
		Binding comparisonTaskBinding
		Data    json.RawMessage
	}
	if in.Decode(&req) != nil || len(req.Data) == 0 {
		return commandOutcome(errors.New("Invalid comparison task request"))
	}
	ctx, stop := whileConnected(in)
	defer stop()
	receipt, err := req.Binding.finish(ctx, req.Data)
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.comparison.prepare", receipt, false)
}
