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
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

type measurementChildError struct {
	Message string   `json:"message"`
	Code    string   `json:"code,omitempty"`
	Path    string   `json:"path,omitempty"`
	Args    []string `json:"args,omitempty"`
}

// The control process has a protocol pipe for stdout. Preserve arbitrary
// runner output bytes and their ordering ahead of the final receipt frame.
type measurementOutput struct {
	out    *json.Encoder
	cancel context.CancelFunc
}

func (w measurementOutput) Write(p []byte) (int, error) {
	if err := w.out.Encode(struct {
		Bytes []byte `json:"$stdout"`
	}{p}); err != nil {
		w.cancel()
		return 0, err
	}
	return len(p), nil
}

func (e measurementExecution) runChild(ctx context.Context, p measurementProfile, id string, out *json.Encoder) *measurementChildError {
	result := filepath.Join(e.Directory, "runs", id+".json")
	return e.runFiles(ctx, p, filepath.Join(e.Directory, "requests", id+".json"), filepath.Join(e.Directory, "traces", id+".ndjson"), result, out)
}

func (e measurementExecution) runFiles(ctx context.Context, p measurementProfile, request, trace, result string, out *json.Encoder) *measurementChildError {
	args := []string{"--request", request, "--trace", trace, "--output", result}
	program, label := e.Node, "runner"
	var env []string
	if p.goRunner() {
		program, label = p.Executor.Binary.Path, "Go runner"
		args = append([]string{"run"}, args...)
		if p.Executor.HostIdentityGate {
			args = append(args, "--identity-gate", result+".identity")
		}
		env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "GOMAXPROCS=" + strconv.Itoa(p.Executor.Gomaxprocs), "GOGC=100", "GOMEMLIMIT=off", "GODEBUG="}
		if key := p.AuthorizationEnv; key != "" {
			if value, ok := os.LookupEnv(key); ok {
				env = append(env, key+"="+value)
			}
		}
	} else {
		args = append([]string{filepath.Join(e.Component, "runner.mjs")}, args...)
	}
	childCtx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(childCtx, program, args...)
	cmd.Env = env
	if out == nil {
		cmd.Stdout = os.Stdout
	} else {
		cmd.Stdout = measurementOutput{out, stop}
	}
	cmd.Stderr = os.Stderr
	stopChildGracefully(cmd)
	err := cmd.Run()
	if err == nil {
		return nil
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		code, signal := "null", "null"
		if n := exited.ExitCode(); n >= 0 {
			code = strconv.Itoa(n)
		} else {
			signal = measurementSignal(exited.ProcessState)
		}
		return &measurementChildError{Message: fmt.Sprintf("%s exited %s (%s)", label, code, signal)}
	}
	if cmd.Process == nil {
		code := filesystemCode(err)
		if errors.Is(err, exec.ErrNotFound) {
			code = "ENOENT"
		}
		return &measurementChildError{Message: "spawn " + program + " " + code, Code: code, Path: program, Args: args}
	}
	return &measurementChildError{Message: err.Error()}
}

func stopChildGracefully(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = 3 * time.Second
}
