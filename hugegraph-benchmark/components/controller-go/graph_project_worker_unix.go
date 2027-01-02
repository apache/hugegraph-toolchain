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
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// This process owns the outer lease. Loss of the foreground CLI closes its
// control pipe, cancelling any active component before its lease is released.
func graphProjectWorkerCommand(dist string) int {
	defer workloadSignals()()
	connected, stop, read := workflowFrames(json.NewDecoder(os.Stdin))
	defer stop()
	ctx, disarm := signal.NotifyContext(connected, os.Interrupt, syscall.SIGTERM)
	defer disarm()
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	w := projectWorker{dist: dist}
	if err := out.Encode(map[string]bool{"ready": true}); err != nil {
		return 1
	}
	var request json.RawMessage
	if err := read(&request); err != nil {
		return 1
	}
	var req struct {
		Options struct {
			Root          string
			ProjectInputs *graphProjectInputs
		}
	}
	if err := json.Unmarshal(request, &req); err != nil || req.Options.ProjectInputs == nil {
		return writeWorkflowFailure(out, commandFault(errors.New("Missing bound graph project")))
	}
	w.root, w.inputs = req.Options.Root, req.Options.ProjectInputs
	var peer *workflowProcess
	fallback := func(ctx context.Context, step projectStep, reply any) error {
		if peer == nil {
			p, err := startProjectPeer(ctx, dist, request)
			if err != nil {
				return err
			}
			peer = p
		}
		if err := peer.out.Encode(step); err != nil {
			return err
		}
		return readWorkflowFrame(peer.in, reply)
	}
	data, err := w.run(connected, ctx, fallback)
	if peer != nil {
		if err == nil {
			err = peer.releaseProject()
		}
		if closed := peer.close(); err == nil {
			err = closed
		}
	}
	if err != nil {
		return writeWorkflowFailure(out, commandFault(err))
	}
	if out.Encode(map[string]any{"$result": data}) != nil {
		return 1
	}
	return 0
}

func writeWorkflowFailure(out *json.Encoder, fault *workflowFault) int {
	failure := map[string]any{"code": fault.Code, "message": fault.outputMessage(), "exitCode": fault.ExitCode, "retryable": fault.Retryable}
	if len(fault.Details) > 0 {
		failure["details"] = fault.Details
	}
	if out.Encode(map[string]any{"$failure": failure}) != nil {
		return 1
	}
	return 0
}

func (w *projectWorker) release() error {
	if w.lease == "" {
		return nil
	}
	_, err := changeImportLock(w.inputs.Plan.Out, os.Getpid(), false, w.lease)
	return err
}

func (w *projectWorker) perform(ctx context.Context, s projectStep) (any, error) {
	p := w.inputs.Plan
	switch s.Action {
	case "workspace":
		if s.Existing == nil {
			return nil, errProtocolCompatibility
		}
		lease, err := changeImportLock(p.Out, os.Getpid(), true, "")
		if err != nil {
			return nil, err
		}
		if !lease.Handled {
			return nil, errProtocolCompatibility
		}
		w.lease = lease.ID
		return map[string]any{"existing": *s.Existing, "leaseId": lease.ID, "ownerPID": os.Getpid()}, nil
	case "workspace-file-error":
		if s.Fault == nil {
			return nil, fmt.Errorf("Missing workspace file diagnostic")
		}
		message := loaderFileDiagnostic(s.Fault)
		if s.Fault.Path == "" {
			message = strings.TrimSuffix(message, " ''")
		}
		return nil, errors.New(message)
	case "project-expired":
		return nil, fmt.Errorf("TimeoutError: The operation was aborted due to timeout")
	case "prepare-dataset":
		if ctx.Err() != nil {
			return nil, graphAbort(ctx.Err())
		}
		_, err := os.Lstat(p.Dataset)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errProtocolCompatibility
		}
		args := []string{filepath.Join(filepath.Dir(w.dist), "tools", "graph-dataset.py"), "--out", p.Dataset, "--scale", strconv.Itoa(p.ScaleFactor)}
		if err == nil && p.Resume {
			args = append(args, "--resume")
		}
		seconds := map[int]time.Duration{1: 7200, 10: 21600, 100: 172800}[p.ScaleFactor]
		_, err = graphPythonResult(ctx, "python3", args, (seconds+10)*time.Second, 8<<20)
		return struct{}{}, err
	case "import-by-acknowledgements":
		return w.importDataset(ctx, s.BudgetMs)
	case "prepare-graph-profile":
		var b struct{ Reference, Snapshot string }
		if json.Unmarshal(s.State, &b) != nil || b.Reference == "" || b.Snapshot == "" {
			return nil, fmt.Errorf("Missing graph preparation inputs")
		}
		req := graphPrepareRequest{Reference: b.Reference, Profile: w.inputs.Profile, Options: graphPrepareOptions{Out: filepath.Join(p.Out, "graph.json"), GraphURL: w.config.GraphURL, TraversalSource: w.config.TraversalSource, ImportSnapshot: b.Snapshot, MinEdgeCoverage: w.config.MinimumEdgeCoverage, Reuse: p.Resume}}
		_, err := prepareGraphConfig(w.dist, installedConfigContracts(w.dist), req)
		var problem *configProblem
		var file *os.PathError
		if errors.As(err, &problem) {
			return nil, &workflowFault{Code: problem.Code, Message: problem.Message, ExitCode: problem.ExitCode, Details: problem.Details}
		}
		if !w.embedded && errors.As(err, &file) {
			return nil, errors.New(loaderFileDiagnostic(artifactIO(file.Op, file.Path, file.Err)))
		}
		return struct{}{}, err
	case "measure":
		if ctx.Err() != nil {
			return nil, graphAbort(ctx.Err())
		}
		a := w.inputs.measurement(w.root, s.Preset, s.BudgetMs)
		result, _, err := workflowValue(ctx, a, w.dist, nil)
		return result, err
	case "finish":
		return map[string]string{"status": s.Status}, nil
	default:
		return nil, errProtocolCompatibility
	}
}

// EOF is the importer's cancellation protocol. Keep its input open after the
// request, then wait for the original child to settle any ambiguous write.
func (w *projectWorker) importDataset(ctx context.Context, budget int64) (any, error) {
	if ctx.Err() != nil {
		return nil, graphAbort(ctx.Err())
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, "__graph-project-import")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	cmd.Cancel = stdin.Close
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := w.inputs.Plan
	req := map[string]any{"dataset": p.Dataset, "out": filepath.Join(p.Out, "import"), "loaderHome": w.inputs.LoaderHome, "graphUrl": w.config.GraphURL, "traversalSource": w.config.TraversalSource, "minimumEdgeCoverage": w.config.MinimumEdgeCoverage, "loader": w.config.Loader, "authorizationEnv": w.inputs.AuthorizationEnv, "resume": p.Resume, "budgetMs": budget}
	var reply struct {
		Handled, OK *bool
		Data        json.RawMessage
		Error       *workflowFault
	}
	err = json.NewEncoder(stdin).Encode(req)
	if err == nil {
		err = json.NewDecoder(stdout).Decode(&reply)
	}
	stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)
	waited := cmd.Wait()
	if reply.Error != nil && cmd.ProcessState.ExitCode() > 0 {
		reply.Error.ExitCode = cmd.ProcessState.ExitCode()
		return nil, reply.Error
	}
	// An acknowledged import still owns its receipt when cancellation races
	// with process exit. The scheduler checks its deadline before measurement.
	if err == nil && reply.OK != nil && *reply.OK && len(reply.Data) > 0 && cmd.ProcessState.Success() {
		return reply.Data, nil
	}
	if ctx.Err() != nil {
		return nil, graphAbort(ctx.Err())
	}
	if err != nil {
		return nil, err
	}
	if waited != nil {
		return nil, waited
	}
	if reply.Handled != nil && !*reply.Handled {
		return nil, errProtocolCompatibility
	}
	return nil, fmt.Errorf("Invalid graph import result")
}
