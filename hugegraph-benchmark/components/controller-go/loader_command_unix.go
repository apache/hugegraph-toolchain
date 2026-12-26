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
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

func nativeLoaderAttempt(job *checkedLoaderJob, out string) (loaderAttempt, error) {
	var p loaderAttempt
	var v struct{ Mapping json.RawMessage }
	if err := json.Unmarshal(job.Raw, &v); err != nil {
		return p, err
	}
	root, err := filepath.Abs(job.inputRoot)
	if err != nil {
		return p, err
	}
	// Empty and invalid filesystem arguments retain their original platform diagnostics.
	if job.inputRoot == "" || strings.ContainsRune(job.inputRoot, 0) {
		return p, errProtocolCompatibility
	}
	p.Root, p.Inputs = job.inputRoot, job.inputs
	for _, item := range job.runtime["files"].([]any) {
		f := item.(map[string]any)
		path := f["path"].(string)
		if strings.ContainsRune(path, 0) {
			return p, errProtocolCompatibility
		}
		p.Files = append(p.Files, controllerFile{Path: path, SHA256: f["sha256"].(string)})
	}
	p.Mapping, err = absoluteLoaderMapping(v.Mapping, root)
	if err != nil {
		return p, err
	}
	p.Request, err = jsJSON(job.request)
	if err != nil {
		return p, err
	}
	launch, err := job.launch(out)
	if err != nil {
		return p, err
	}
	command, err := jsJSON(launch.Command)
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal(command, &p.Command); err != nil {
		return p, err
	}
	p.JVMOpts = launch.Environment.JVMOpts
	p.TokenEnv, _ = job.config["tokenEnv"].(string)
	p.MaxLogBytes, p.TimeoutMs = int64(job.config["maxLogBytes"].(float64)), int64(job.config["processTimeoutMs"].(float64))
	p.Intent = loaderReceiptIntent{job.request.RequestID, job.request.AttemptID, job.RequestDigest, job.request.Budget}
	return p, nil
}

// The installed SDK asks for this same plan before attaching its per-file
// verification cache. The preparation call never reserves an attempt.
func prepareLoaderAttemptCommand(file, dir string) int {
	job, fault := readCheckedLoader(file, false)
	if fault != nil {
		return commandError(fault.Code, fault.Message, fault.Exit)
	}
	if job == nil {
		return loaderContextCompatibility
	}
	p, err := nativeLoaderAttempt(job, dir)
	if errors.Is(err, errProtocolCompatibility) {
		return loaderContextCompatibility
	}
	if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	return 0
}

func executeLoaderCommand(job *checkedLoaderJob, outputDir string, pretty bool) (int, bool) {
	dir, err := filepath.Abs(outputDir)
	if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6), true
	}
	p, err := nativeLoaderAttempt(job, dir)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6), true
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	reply := p.execute(ctx, dir)
	if f := reply.File; f != nil {
		if f.Op == "realpath" && f.Path == p.Root {
			f.Path = job.inputRoot
		}
		return commandError("INTERNAL_ERROR", loaderFileDiagnostic(f), 6), true
	}
	if f := reply.Fault; f != nil {
		return detailedCommandError(f.Code, f.Message, f.ExitCode, f.Retryable, f.Details), true
	}
	if reply.Aborted {
		return commandError("CANCELLED", "Loader cancelled before dispatch", 4), true
	}
	if code := output("benchmark.loader-run", reply.Result, pretty); code != 0 {
		return code, true
	}
	return 4, true
}
