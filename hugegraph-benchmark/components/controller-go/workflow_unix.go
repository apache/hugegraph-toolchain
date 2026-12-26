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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Use the same coordinator as library callers. The adapter owns its original
// abort handlers and workspace lease and acknowledges cleanup before we exit.
func workflowCommand(a componentAction, dist string, pretty bool, inputs *graphProjectInputs) (int, bool) {
	return runWorkflowCommand(context.Background(), a, dist, pretty, nil, inputs)
}
func runWorkflowCommand(parent context.Context, a componentAction, dist string, pretty bool, release func() error, inputs *graphProjectInputs) (int, bool) {
	result, handled, err := workflowValue(parent, a, dist, inputs)
	if !handled {
		return 0, false
	}
	if release != nil {
		if e := release(); e != nil {
			return loaderPlanError(e), true
		}
	}
	if err != nil {
		var fault *workflowFault
		if errors.As(err, &fault) {
			return detailedCommandError(fault.Code, fault.outputMessage(), fault.ExitCode, fault.Retryable, fault.Details), true
		}
		return commandError("INTERNAL_ERROR", err.Error(), 6), true
	}
	var terminal struct{ Status *string }
	_ = json.Unmarshal(result, &terminal)
	code := output(strings.ReplaceAll(a.Path, " ", "."), result, pretty)
	if code == 0 && terminal.Status != nil && *terminal.Status != "completed" {
		code = 6
	}
	return code, true
}

// Existing custom adapters own their public protocol. If Node is absent the
// native worker can still validate the inputs before a runtime fact is needed.
func stockControllerRuntime() (string, bool) {
	program, stock := stockWorkflowProgram()
	if !stock {
		node := os.Getenv("HGBENCH_NODE")
		if node == "" {
			node = "node"
		}
		_, err := exec.LookPath(node)
		return "", errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist)
	}
	if os.Getenv("HGBENCH_NODE") == "" || os.Getenv("HGBENCH_LAUNCHER_NODE_VERSION") != "" {
		return program, true
	}
	standard, err := exec.LookPath("node")
	if err == nil {
		standard, err = filepath.EvalSymlinks(standard)
	}
	return program, err == nil && standard == program
}

// The SDK may supply its own program in a request, independently of the
// environment. Preserve that adapter even when PATH selects a stock runtime.
func nativeComponentEnabled(node string) bool {
	program, native := stockControllerRuntime()
	if !native {
		return false
	}
	if node == "" || node == "node" || node == program || node == os.Getenv("HGBENCH_NODE") {
		return true
	}
	resolved, err := filepath.EvalSymlinks(node)
	return err == nil && resolved == program
}

func workflowValue(parent context.Context, a componentAction, dist string, inputs *graphProjectInputs) (json.RawMessage, bool, error) {
	opts := a.optionValues()
	module, action := "http-throughput.js", "--throughput-adapter"
	project := a.Path == "graph benchmark"
	nativeLive := false
	switch a.Path {
	case "graph import":
		module, action = "graph-project.js", "--import-adapter"
	case "graph benchmark":
		opts["projectInputs"] = inputs
		module, action = "graph-project.js", "--project-adapter"
	case "graph run", "graph calibrate", "http throughput run", "http throughput calibrate":
		if opts["budgetMode"] != "total" && opts["budgetMode"] != "stage-sum" {
			return nil, true, planFault("THROUGHPUT_BUDGET_MODE", "Use total or stage-sum")
		}
		opts["calibrationOnly"] = strings.HasSuffix(a.Path, "calibrate")
		track := "http"
		if strings.HasPrefix(a.Path, "graph ") {
			track = "graph"
			opts["track"] = track
		}
		program, native := stockControllerRuntime()
		nativeLive = native && opts["dryRun"] != true
		if native && opts["dryRun"] == true && os.Getenv("NODE_OPTIONS") == "" {
			if preview, handled, err := throughputPreviewValue(parent, dist, program, a.Args[0].(string), a.Root, track, opts); handled {
				return preview, true, err
			}
		}
	default:
		return nil, false, nil
	}
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	program, argv := node, []string{filepath.Join(dist, module), action}
	worker := ""
	if nativeLive {
		worker = "__throughput-live"
	} else if project && inputs != nil && os.Getenv("NODE_OPTIONS") == "" && os.Getenv("NODE_USE_ENV_PROXY") == "" {
		worker = "__graph-project-worker"
	}
	if worker != "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, true, err
		}
		program, argv = exe, []string{worker}
	}
	proc, err := startWorkflowProcess(parent, program, argv...)
	if err != nil {
		return nil, true, err
	}
	in, out := proc.in, proc.out
	var ready struct{ Ready, ThroughputPlan, ThroughputWorker bool }
	var result json.RawMessage
	dry := opts["dryRun"] == true
	early := false
	run := func() error {
		if err := readWorkflowFrame(in, &ready); err != nil {
			return err
		}
		if !ready.Ready {
			return fmt.Errorf("invalid workload adapter handshake")
		}
		root, err := filepath.Abs(a.Root)
		if err != nil {
			return err
		}
		opts["root"] = root
		request := map[string]any{"file": a.Args[0], "options": opts}
		bindPlan := ready.ThroughputPlan && action == "--throughput-adapter"
		if bindPlan {
			request["controllerPlan"] = true
		}
		if err = out.Encode(request); err != nil {
			return err
		}
		if bindPlan {
			var ack struct{ Bind bool }
			if err := readWorkflowFrame(in, &ack); err != nil {
				return err
			}
			if !ack.Bind {
				return fmt.Errorf("missing throughput plan binding")
			}
			track := "http"
			if opts["track"] == "graph" {
				track = "graph"
			}
			workload := throughputWorkload{File: a.Args[0].(string), Root: root, Track: track, Options: opts}
			plan, err := workload.compile(dist, func(step planSourceStep, value any) error {
				if err := out.Encode(step); err != nil {
					return err
				}
				return readWorkflowFrame(in, value)
			})
			if err := sendThroughputPlan(out, plan, err); err != nil {
				return err
			}
		}
		if project && worker == "" {
			response := graphProjectResponse{dryRun: dry, inputs: inputs}
			if err := exchangeGraphProject(in, out, &response); err != nil {
				return err
			}
			result = response.data
			var closeAck struct{ Released bool }
			if err := readWorkflowFrame(in, &closeAck); err != nil {
				return err
			}
			if !closeAck.Released {
				return fmt.Errorf("missing graph project cleanup acknowledgement")
			}
			return nil
		}
		if !dry && worker == "" && !(action == "--throughput-adapter" && ready.ThroughputWorker) {
			if a.Path == "graph import" {
				err = exchangeImport(in, out)
			} else {
				track := "http"
				if opts["track"] == "graph" {
					track = "graph"
				}
				err = exchangeThroughput(in, out, &scheduleRequest{Track: track, CalibrationOnly: opts["calibrationOnly"] == true})
			}
			early = err != nil
		}
		if !early {
			err = readWorkflowFrame(in, &struct{}{})
		}
		var end *workflowEnd
		if errors.As(err, &end) {
			result = end.data
			return nil
		}
		if err == nil {
			return fmt.Errorf("missing throughput result")
		}
		return err
	}
	err = run()
	waited := proc.close()
	if err == nil || (!ready.Ready && errors.Is(err, io.EOF) && waited != nil) {
		err = waited
	}
	if err != nil {
		return nil, true, err
	}
	var end struct {
		Status              *string
		Written, Dispatched *bool
	}
	if len(result) == 0 || json.Unmarshal(result, &end) != nil || (dry && (end.Written == nil || *end.Written || end.Dispatched == nil || *end.Dispatched)) || (!dry && (end.Status == nil || (early && *end.Status != "partial"))) {
		return nil, true, fmt.Errorf("Invalid workload result")
	}
	return result, true, nil
}
