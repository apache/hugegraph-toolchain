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
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Both component streams share the declared byte allowance. Keep draining
// them during cleanup so a full pipe cannot strand an owned child.
type componentCapture struct {
	mu        sync.Mutex
	data      [2]bytes.Buffer
	remaining int
	exceeded  chan struct{}
}
type componentStream struct {
	capture *componentCapture
	index   int
}

func (s componentStream) Write(raw []byte) (int, error) {
	c := s.capture
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.remaining >= 0 {
		n := min(c.remaining, len(raw))
		c.data[s.index].Write(raw[:n])
		c.remaining -= len(raw)
		if c.remaining < 0 {
			close(c.exceeded)
		}
	}
	return len(raw), nil
}

type groupedHTTPComponent struct {
	family, title, operation, output, unavailable string
	limit                                         int
}

var runtimeComponent = groupedHTTPComponent{"runtime", "Runtime", "Runtime probe", "Runtime component exceeded its JSON output budget", "Cannot start the runtime provenance component", 1 << 20}
var capacityComponent = groupedHTTPComponent{"capacity", "Capacity", "Capacity command", "Capacity component exceeded its output cap", "Cannot start the capacity component", 16 << 20}
var calibrationComponent = groupedHTTPComponent{"calibration", "Calibration", "Calibration command", "Calibration component exceeded output budget", "Cannot start the local calibration component", 16 << 20}

func (p groupedHTTPComponent) fault(code, message string, status int) *workflowFault {
	return checkpointFault("HTTP_"+strings.ToUpper(p.family)+"_"+code, message, status)
}
func (p groupedHTTPComponent) interrupt(sig os.Signal) error {
	if sig == os.Interrupt {
		return p.fault("CANCELLED", p.operation+" interrupted", 130)
	}
	return p.fault("CANCELLED", p.operation+" terminated", 143)
}

// Native reports do work between worker processes. Keep the public signal
// and its exit status across those gaps and through nested cleanup.
func (p groupedHTTPComponent) signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case sig := <-signals:
			cancel(p.interrupt(sig))
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(signals); cancel(nil) }
}
func (p groupedHTTPComponent) run(parent context.Context, program string, args []string, timeout, grace time.Duration) ([]byte, []byte, int, error) {
	return p.runCommand(parent, exec.Command(program, args...), timeout, grace)
}
func (p groupedHTTPComponent) runCommand(parent context.Context, cmd *exec.Cmd, timeout, grace time.Duration) ([]byte, []byte, int, error) {
	if err := context.Cause(parent); err != nil {
		return nil, nil, 0, err
	}
	if p.family == "jvm" {
		cmd.Env = []string{"PATH=/usr/bin:/usr/local/bin:/bin", "LANG=C.UTF-8", "LC_ALL=C.UTF-8"}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	capture := componentCapture{remaining: p.limit, exceeded: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = componentStream{&capture, 0}, componentStream{&capture, 1}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	if err := cmd.Start(); err != nil {
		exit := 6
		if p.family == "capacity" || errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			exit = 3
		}
		return nil, nil, 0, p.fault("UNAVAILABLE", p.unavailable, exit)
	}
	group := -cmd.Process.Pid
	if p.family == "runtime" || p.family == "jvm" {
		defer syscall.Kill(group, syscall.SIGKILL)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	var failure error
	overflow := func() error {
		return p.fault("OUTPUT", p.output, 6)
	}
	select {
	case <-exited:
		if capture.remaining < 0 {
			return nil, nil, 0, overflow()
		}
		if p.family == "jvm" && !errors.Is(syscall.Kill(group, 0), syscall.ESRCH) {
			return nil, nil, 0, evIssue("JVM_PARSER_GROUP_REMAINED")
		}
		return capture.data[0].Bytes(), capture.data[1].Bytes(), cmd.ProcessState.ExitCode(), nil
	case <-capture.exceeded:
		failure = overflow()
	case <-deadline.C:
		failure = p.fault("TIMEOUT", p.title+" component exceeded its deadline", 6)
	case sig := <-signals:
		failure = p.interrupt(sig)
	case <-parent.Done():
		failure = context.Cause(parent)
	}
	_ = syscall.Kill(group, syscall.SIGTERM)
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-exited:
	case <-timer.C:
		_ = syscall.Kill(group, syscall.SIGKILL)
		<-exited
	}
	return nil, nil, 0, failure
}

func componentPython() string {
	if python, set := os.LookupEnv("HGBENCH_PYTHON"); set {
		return python
	}
	return "python3"
}
func runGroupedCommand(request httpComponentRequest) (int, bool) {
	// Keep the owned group supervisor alive long enough to clean up when
	// the public CLI is killed. EOF on this pipe also covers a lost terminal.
	exe, err := os.Executable()
	if err != nil {
		return commandOutcome(err), true
	}
	peer, err := startWorkflowProcess(context.Background(), exe, "__http-component")
	if err != nil {
		return commandOutcome(err), true
	}
	if err = peer.out.Encode(request); err == nil {
		_, err = io.Copy(os.Stdout, peer.stdout)
	}
	waited := peer.close()
	if err != nil {
		return commandOutcome(err), true
	}
	var exit *exec.ExitError
	if errors.As(waited, &exit) && exit.ExitCode() > 0 {
		return exit.ExitCode(), true
	}
	return commandOutcome(waited), true
}

type httpComponentRequest struct {
	Study                   *calibrationStudyCall
	Diagnostic              *httpDiagnostic
	Task                    *workflowTaskBinding
	Args                    []string
	Family, Component, Node string
	TimeoutMs, CleanupMs    int
	Public, Pretty          bool
	Proof                   string
}

// The SDK keeps stdin open until the component exits. Forwarded signals retain
// their public exit codes; an EOF also cleans up if the SDK process disappears.
func httpComponentCommand(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var request httpComponentRequest
	if in.Decode(&request) != nil {
		return commandError("INTERNAL_ERROR", "Invalid HTTP component request", 6)
	}
	policy := calibrationComponent
	var err error
	if request.Study == nil && request.Diagnostic == nil {
		policy, err = request.policy()
		if err != nil {
			return commandOutcome(err)
		}
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		var name string
		if in.Decode(&name) == nil {
			if name == "SIGINT" {
				cancel(policy.interrupt(os.Interrupt))
				return
			}
			if name == "SIGTERM" {
				cancel(policy.interrupt(syscall.SIGTERM))
				return
			}
		}
		cancel(context.Canceled)
	}()
	if request.Study != nil {
		request, err = request.Study.prepare(ctx, dist, request)
		if err != nil {
			return commandOutcome(err)
		}
	}
	if request.Diagnostic != nil {
		request, err = request.Diagnostic.prepare(ctx, dist, request)
		if err != nil {
			if !request.Public {
				var f presetFileError
				if errors.As(err, &f) {
					return presetSDKResult("http.diagnostic", nil, err)
				}
			}
			return commandOutcome(err)
		}
	}
	result, err := request.execute(ctx, dist, policy)
	if err != nil {
		var fault *workflowFault
		if request.Public && errors.As(err, &fault) && len(fault.Details) > 0 {
			fault.Details = runtimeWireValue(fault.Details)
		}
		return commandOutcome(err)
	}
	if request.Public {
		result = runtimeWireValue(result)
	}
	if request.Diagnostic != nil {
		return outputNext(strings.ReplaceAll(request.Diagnostic.Route, " ", "."), result, request.Pretty, request.Diagnostic.next(request.Public))
	}
	next := []any{}
	if request.Public && request.Study != nil && request.Study.Action == "plan" {
		next = append(next, nextCommand{"read", []string{"hgbench", "http", "calibration", "verify", request.Args[len(request.Args)-1]}})
	}
	if request.Proof != "" {
		next = append(next, nextCommand{"read", []string{"hgbench", "http", "runtime", "verify", request.Proof}})
	}
	if request.Public && request.Family == "calibration" && request.Task != nil {
		var task struct{ TaskPlan, PlanSha256 string }
		if json.Unmarshal(result, &task) != nil || task.TaskPlan == "" || !digestPattern.MatchString(task.PlanSha256) {
			return commandOutcome(errors.New("Invalid prepared calibration task"))
		}
		next = append(next, struct {
			Kind   string   `json:"kind"`
			Effect string   `json:"effect"`
			Argv   []string `json:"argv"`
		}{"execute", "database", []string{"hgbench", "--root", request.Task.TaskRoot, "task", "run", "--plan", task.TaskPlan, "--detach", "--request-id", "calibration-" + task.PlanSha256}}, nextCommand{"read", []string{"hgbench", "http", "calibration", "status", request.Task.StatusDirectory}})
	}
	return outputNext("http."+policy.family+"."+request.Args[0], result, request.Pretty, next)
}
