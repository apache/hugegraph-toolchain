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
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

// A single owner forwards cancellation through adapter startup, active effects
// and final cleanup. Closing the control pipe tells the child to release leases.
type workflowProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	in      *json.Decoder
	out     *json.Encoder
	done    chan struct{}
	waitErr error
	signals chan os.Signal
}

func startWorkflowProcess(ctx context.Context, program string, args ...string) (*workflowProcess, error) {
	cmd := exec.Command(program, args...)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Keep ownership of the read end while Wait observes process death. This
	// lets an attempt cancel an active measurement even between fact requests.
	stdout, writer, err := os.Pipe()
	if err != nil {
		stdin.Close()
		return nil, err
	}
	cmd.Stdout = writer
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	if err := cmd.Start(); err != nil {
		signal.Stop(signals)
		stdin.Close()
		stdout.Close()
		writer.Close()
		return nil, err
	}
	writer.Close()
	done := make(chan struct{})
	go func() {
		cancelled := ctx.Done()
		for {
			select {
			case <-done:
				return
			case <-cancelled:
				_ = cmd.Process.Signal(syscall.SIGTERM)
				cancelled = nil
			case sig := <-signals:
				_ = cmd.Process.Signal(sig)
			}
		}
	}()
	proc := &workflowProcess{cmd: cmd, stdin: stdin, stdout: stdout, in: json.NewDecoder(stdout), out: json.NewEncoder(stdin), done: done, signals: signals}
	proc.out.SetEscapeHTML(false)
	go func() {
		proc.waitErr = cmd.Wait()
		close(done)
	}()
	return proc, nil
}

// Join the current stage on demand without replaying earlier effects.
func startProjectPeer(ctx context.Context, dist string, request json.RawMessage) (*workflowProcess, error) {
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	p, err := startWorkflowProcess(ctx, node, filepath.Join(dist, "graph-project.js"), "--project-adapter")
	if err != nil {
		return nil, err
	}
	var ready struct{ Ready bool }
	err = readWorkflowFrame(p.in, &ready)
	if err == nil && !ready.Ready {
		err = fmt.Errorf("Invalid graph workload handshake")
	}
	if err == nil {
		err = p.out.Encode(request)
	}
	if err == nil {
		var plan graphProjectPlan
		err = readWorkflowFrame(p.in, &plan)
		if err == nil && (plan.Workspace == nil || plan.DryRun) {
			err = fmt.Errorf("Invalid graph workload plan")
		}
	}
	if err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func (p *workflowProcess) ask(step json.RawMessage) (json.RawMessage, error) {
	if err := p.out.Encode(step); err != nil {
		return nil, err
	}
	var result json.RawMessage
	err := readWorkflowFrame(p.in, &result)
	return result, err
}

func (p *workflowProcess) releaseProject() error {
	reply, err := p.ask(json.RawMessage(`{"action":"done"}`))
	if err != nil {
		return err
	}
	var ack struct{ Released bool }
	if json.Unmarshal(reply, &ack) != nil || !ack.Released {
		return fmt.Errorf("Missing graph workload cleanup acknowledgement")
	}
	return p.close()
}
func (p *workflowProcess) close() error {
	if p.cmd == nil {
		return nil
	}
	p.stdin.Close()
	_, _ = io.Copy(io.Discard, p.stdout)
	p.stdout.Close()
	<-p.done
	err := p.waitErr
	signal.Stop(p.signals)
	p.cmd = nil
	return err
}

type componentPeerError struct {
	text string
	wire json.RawMessage
}

func (e componentPeerError) Error() string { return e.text }

func decodeComponentFact(msg json.RawMessage, reply any) error {
	if bytes.HasPrefix(msg, []byte(`{"$jsError":`)) {
		var wrapped struct {
			Error json.RawMessage `json:"$jsError"`
		}
		var desc struct{ Text string }
		if json.Unmarshal(msg, &wrapped) != nil || json.Unmarshal(wrapped.Error, &desc) != nil || desc.Text == "" {
			return errors.New("Invalid component diagnostic")
		}
		return componentPeerError{desc.Text, wrapped.Error}
	}
	if reply == nil {
		return nil
	}
	return json.Unmarshal(msg, reply)
}

func componentFactSDKResult(command string, raw json.RawMessage, err error) int {
	var peerErr componentPeerError
	if errors.As(err, &peerErr) {
		return output(command, map[string]json.RawMessage{"$jsError": peerErr.wire}, false)
	}
	return presetSDKResult(command, raw, err)
}
