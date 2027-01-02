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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// Mapping and Request retain the v1 schema's serialized field order. The
// acquisition of the attempt directory is the point after which no caller
// may enter another execution path for this job.
type loaderAttempt struct {
	loaderInputs
	Mapping     json.RawMessage     `json:"mapping"`
	Request     json.RawMessage     `json:"request"`
	Command     []string            `json:"command"`
	JVMOpts     string              `json:"jvmOpts"`
	TokenEnv    string              `json:"tokenEnv,omitempty"`
	TimeoutMs   int64               `json:"timeoutMs"`
	MaxLogBytes int64               `json:"maxLogBytes"`
	Intent      loaderReceiptIntent `json:"intent"`
}
type loaderCompletion struct {
	Executed        bool   `json:"executed"`
	ProcessExitCode *int   `json:"processExitCode"`
	LoadVerified    bool   `json:"loadVerified"`
	ReceiptPath     string `json:"receiptPath"`
	NextAction      string `json:"nextAction"`
	Reason          string `json:"reason"`
}
type loaderAttemptReply struct {
	Signatures []string          `json:"signatures,omitempty"`
	File       *artifactFault    `json:"file,omitempty"`
	Fault      *workflowFault    `json:"fault,omitempty"`
	Aborted    bool              `json:"aborted,omitempty"`
	Result     *loaderCompletion `json:"result,omitempty"`
}
type guardedLoader struct {
	Reason          string
	Executed        bool
	ProcessExitCode *int
	Receipt         *wireReceipt
	ReceiptIssue    string
}

var ownerDisconnected = errors.New("Loader controller disconnected")

func (p *loaderAttempt) supervised(ctx context.Context, dir string, token string) (guardedLoader, error) {
	var result guardedLoader
	bin, err := os.Executable()
	if err != nil {
		return result, err
	}
	guard := exec.Command(bin, "__loader-guard", dir)
	guard.Env = append(os.Environ(), "JVM_OPTS="+p.JVMOpts)
	in, err := guard.StdinPipe()
	if err != nil {
		return result, err
	}
	defer in.Close()
	var stdout, stderr bytes.Buffer
	guard.Stdout, guard.Stderr = &stdout, &stderr
	args := p.Command
	if token != "" {
		args = append(args, "--token", strings.TrimPrefix(token, "Bearer "))
	}
	plan := processPlan{Command: args, Cwd: dir, TimeoutMs: p.TimeoutMs, TerminateGraceMs: 2000, MaxLogBytes: p.MaxLogBytes, LoaderReceipt: &p.Intent}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := guard.Start(); err != nil {
		return result, err
	}
	// The guardian observes EOF even if the foreground controller is killed.
	// Bearer arguments only cross the private pipe.
	if err := json.NewEncoder(in).Encode(plan); err != nil {
		in.Close()
		guard.Wait()
		return result, err
	}
	done := make(chan error, 1)
	go func() { done <- guard.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		if !errors.Is(context.Cause(ctx), ownerDisconnected) {
			_, _ = io.WriteString(in, "cancel\n")
		}
		in.Close()
		err = <-done
	}
	if err != nil {
		if stderr.Len() > 0 {
			return result, errors.New(strings.TrimSpace(stderr.String()))
		}
		return result, err
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		return result, err
	}
	return result, nil
}

func attemptCheckpoint(ctx context.Context, dir string, files protocolFiles) error {
	_, err := files.checkpoint(ctx, dir)
	if !errors.Is(err, errProtocolCompatibility) {
		return err
	}
	// Request/receipt diagnostics for unusual v1 encodings remain available.
	// Only checkpoint this existing attempt; the compatibility command cannot dispatch a Loader.
	bin, e := os.Executable()
	if e != nil {
		return e
	}
	args := []string{"--root", dir, "benchmark", "checkpoint", files.Request}
	if files.Receipt != "" {
		args = append(args, "--receipt", files.Receipt, "--artifact-root", dir)
	}
	raw, _, e := adapterInputOutput(ctx, bin, args, nil, 16<<20, syscall.SIGTERM)
	var reply struct {
		OK    bool
		Error struct {
			Code, Message string
			Retryable     bool
			Details       json.RawMessage
		}
	}
	if json.Unmarshal(raw, &reply) == nil {
		if e == nil && reply.OK {
			return nil
		}
		var exit *exec.ExitError
		if errors.As(e, &exit) && reply.Error.Code != "" {
			return &workflowFault{Code: reply.Error.Code, Message: reply.Error.Message, Details: reply.Error.Details, Retryable: reply.Error.Retryable, ExitCode: exit.ExitCode()}
		}
	}
	return checkpointFault("INTERNAL_ERROR", "Cannot validate the Loader checkpoint", 6)
}

func (p *loaderAttempt) execute(ctx context.Context, dir string) (reply loaderAttemptReply) {
	if len(p.Command) == 0 || !p.Intent.valid() || p.TimeoutMs < 1 || p.TimeoutMs > 86400000 || p.MaxLogBytes < 1 || p.MaxLogBytes > loaderLogLimit || !json.Valid(p.Request) || !json.Valid(p.Mapping) {
		reply.Fault = checkpointFault("INTERNAL_ERROR", "Invalid Loader execution plan", 6)
		return
	}
	root, err := filepath.EvalSymlinks(p.Root)
	if err != nil {
		reply.File = artifactIO("realpath", p.Root, err)
		return
	}
	root, err = filepath.Abs(root)
	if err != nil {
		reply.Fault = checkpointFault("INTERNAL_ERROR", err.Error(), 6)
		return
	}
	inputs := p.loaderInputs
	inputs.Root = root
	checked := inputs.verify(ctx)
	reply.Signatures = checked.Signatures
	if ctx.Err() != nil {
		reply.Aborted = true
		return
	}
	if f := checked.Fault; f != nil {
		switch f.Code {
		case "":
			reply.Fault = checkpointFault("SF100_PROTOCOL_INVALID", f.Message, 2)
		case "LOADER_COMPONENT_CHANGED":
			reply.Fault = checkpointFault(f.Code, f.Message, 5)
		default:
			reply.File = f
		}
		return
	}
	var token string
	if p.TokenEnv != "" {
		token = os.Getenv(p.TokenEnv)
		if token == "" {
			reply.Fault = checkpointFault("LOADER_AUTH", "Configured Loader token environment variable is missing", 2)
			return
		}
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		reply.File = artifactIO("mkdir", dir, err)
		return
	}
	internal := func(err error) { reply.Fault = checkpointFault("INTERNAL_ERROR", err.Error(), 6) }
	if err := writeSnapshotJSON(filepath.Join(dir, "struct.json"), p.Mapping); err != nil {
		internal(err)
		return
	}
	files := protocolFiles{Request: filepath.Join(dir, "request.json")}
	if err := writeSnapshotJSON(files.Request, p.Request); err != nil {
		internal(err)
		return
	}
	if err := attemptCheckpoint(ctx, dir, files); err != nil {
		reply.Fault = protocolFault(err)
		return
	}
	if ctx.Err() != nil {
		reply.Aborted = true
		return
	}
	outcome, err := p.supervised(ctx, dir, token)
	if errors.Is(context.Cause(ctx), ownerDisconnected) {
		reply.Aborted = true
		return
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			reply.Aborted = true
		} else {
			internal(err)
		}
		return
	}
	if outcome.ReceiptIssue != "" {
		reply.Fault = checkpointFault("SF100_PROTOCOL_INVALID", outcome.ReceiptIssue, 2)
		return
	}
	if outcome.Receipt == nil {
		internal(errors.New("Loader supervisor returned no receipt"))
		return
	}
	raw, err := jsJSON(outcome.Receipt)
	if err != nil {
		internal(err)
		return
	}
	files.Receipt, files.ArtifactRoot = filepath.Join(dir, "receipt.json"), dir
	if err := writeSnapshotJSON(files.Receipt, raw); err != nil {
		internal(err)
		return
	}
	// Explicit cancellation still gets a sealed cancelled receipt once the
	// owned process group is gone.
	if err := attemptCheckpoint(context.WithoutCancel(ctx), dir, files); err != nil {
		reply.Fault = protocolFault(err)
		return
	}
	reply.Result = &loaderCompletion{Executed: outcome.Executed, ProcessExitCode: outcome.ProcessExitCode, ReceiptPath: files.Receipt, NextAction: "reconcile", Reason: outcome.Reason}
	return
}

func loaderAttemptProtocol(out string) error {
	return loaderOperation(func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p loaderAttempt
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return p.execute(ctx, out), nil
	})
}

func loaderOperation(op func(context.Context, json.RawMessage) (any, error)) error {
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	in := bufio.NewScanner(os.Stdin)
	// The v1 job is at most 32 MiB; a cached per-file stat stamp also includes its digest.
	in.Buffer(make([]byte, 4096), 128<<20)
	in.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return 0, nil, io.ErrUnexpectedEOF
		}
		return 0, nil, nil
	})
	if !in.Scan() {
		if err := in.Err(); err != nil {
			return err
		}
		return errors.New("missing Loader attempt")
	}
	raw := append(json.RawMessage(nil), in.Bytes()...)
	ctx, cancel := context.WithCancelCause(signals)
	defer cancel(nil)
	go func() {
		if in.Scan() && in.Text() == "cancel" {
			cancel(context.Canceled)
		} else {
			cancel(ownerDisconnected)
		}
	}()
	reply, err := op(ctx, raw)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	return out.Encode(reply)
}
