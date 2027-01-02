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
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func currentAAWorker(ctx context.Context, dist string, args []string) int {
	if len(args) != 3 || !gateAbsolute(args[0]) || !gateAbsolute(args[1]) || !gateAbsolute(args[2]) {
		return 6
	}
	reply, err := reportCalibration(ctx, dist, args[0], args[1], args[2])
	if err != nil {
		problem := studyFailure(err, "CALIBRATION_IO_OR_INPUT")
		_ = json.NewEncoder(os.Stderr).Encode(evRecord("ok error", false, evRecord("code message", problem.code, problem.message)))
		return 6
	}
	_ = json.NewEncoder(os.Stdout).Encode(evRecord("ok data", true, reply))
	return 0
}

func currentAACommand(ctx context.Context, root, set, out string, timeout time.Duration) ([]byte, int, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, 0, "", err
	}
	cmd := exec.Command(exe, "__gate-replay", "current-aa", root, set, filepath.Join(out, "report"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LANG=C", "LC_ALL=C"}
	if python := os.Getenv("HGBENCH_PYTHON"); python != "" {
		cmd.Env = append(cmd.Env, "HGBENCH_PYTHON="+python)
	}
	runner := calibrationComponent
	runner.limit = 65536
	stdout, stderr, status, err := runner.runCommand(ctx, cmd, timeout, 4*time.Second)
	var pid, exit, signal, failure any
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	if cmd.ProcessState != nil {
		if s, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && s.Signaled() {
			signal = s.Signal().String()
		} else {
			exit = cmd.ProcessState.ExitCode()
		}
	}
	if err != nil {
		code := "CURRENT_AA_REPORT_SPAWN"
		var issue *workflowFault
		if errors.As(err, &issue) {
			switch issue.Code {
			case "HTTP_CALIBRATION_CANCELLED":
				code = "CURRENT_AA_CANCELLED"
			case "HTTP_CALIBRATION_TIMEOUT":
				code = "CURRENT_AA_REPORT_DEADLINE"
			case "HTTP_CALIBRATION_OUTPUT":
				code = "CURRENT_AA_COMMAND_OUTPUT"
			}
		}
		if ctx.Err() != nil {
			code = "CURRENT_AA_CANCELLED"
		}
		failure = code
		err = evIssue(code)
	}
	receipt, problem := prettyHTTPDocument(evRecord("argv pid exitCode terminationSignal failure stdout stderr", cmd.Args, pid, exit, signal, failure, string(stdout), string(stderr)))
	if problem == nil {
		problem = publishNewHTTPFile(filepath.Join(out, "command.json"), receipt)
	}
	if problem != nil {
		return nil, 0, "", problem
	}
	return receipt, status, evText(evDecode(stderr), "error.code"), err
}
