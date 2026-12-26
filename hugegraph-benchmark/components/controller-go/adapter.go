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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// A one-request operation keeps its input pipe open until it returns a receipt.
func whileConnected(in *json.Decoder) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { var unused json.RawMessage; _ = in.Decode(&unused); cancel() }()
	return ctx, cancel
}

// Components have independent stdout and stderr limits. Stop the process as
// soon as either stream overflows, even if the program then waits for input.
type componentBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (b *componentBuffer) Write(p []byte) (int, error) {
	n := min(b.limit-b.buf.Len(), len(p))
	_, _ = b.buf.Write(p[:n])
	if n < len(p) && !b.overflow {
		b.overflow = true
		b.cancel()
	}
	return len(p), nil
}

func adapterOutput(ctx context.Context, program string, args []string, limit int, terminate os.Signal) ([]byte, []byte, error) {
	return adapterInputOutput(ctx, program, args, nil, limit, terminate)
}

func adapterInputOutput(ctx context.Context, program string, args []string, input io.Reader, limit int, terminate os.Signal) ([]byte, []byte, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(terminate)
	}
	cmd.WaitDelay = 10 * time.Second
	stdout := componentBuffer{limit: limit, cancel: stop}
	stderr := componentBuffer{limit: limit, cancel: stop}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, &stdout, &stderr
	err := cmd.Run()
	if stdout.overflow {
		err = errors.New("stdout maxBuffer length exceeded")
	}
	if stderr.overflow {
		err = errors.New("stderr maxBuffer length exceeded")
	}
	return stdout.buf.Bytes(), stderr.buf.Bytes(), err
}

// Domain adapters return the v1 diagnostic details as well as their exit code.
func nodeAction(ctx context.Context, label string, argv []string, body io.Reader, result any) int {
	return commandOutcome(nodeValue(ctx, label, argv, body, result))
}

func nodeValue(ctx context.Context, label string, argv []string, body io.Reader, result any) error {
	return nodeProgramValue(ctx, "", label, argv, body, result)
}
func nodeProgramValue(ctx context.Context, node, label string, argv []string, body io.Reader, result any) error {
	return boundedNodeValue(ctx, node, label, argv, body, result, 16<<20)
}
func boundedNodeValue(ctx context.Context, node, label string, argv []string, body io.Reader, result any, limit int) error {
	if node == "" {
		node = os.Getenv("HGBENCH_NODE")
		if node == "" {
			node = "node"
		}
	}
	raw, _, err := adapterInputOutput(ctx, node, argv, body, limit, syscall.SIGTERM)
	var reply struct {
		OK       *bool
		Data     json.RawMessage
		ExitCode int
		Error    struct {
			Code, Message string
			Retryable     bool
			Details       json.RawMessage
		}
	}
	if json.Unmarshal(raw, &reply) == nil && reply.OK != nil {
		if *reply.OK && err == nil && len(reply.Data) > 0 && reply.Data[0] == '{' && json.Unmarshal(reply.Data, result) == nil {
			return nil
		}
		if !*reply.OK && reply.Error.Code != "" && reply.ExitCode > 0 && reply.ExitCode <= 255 {
			return &workflowFault{Code: reply.Error.Code, Message: reply.Error.Message, ExitCode: reply.ExitCode, Retryable: reply.Error.Retryable, Details: reply.Error.Details}
		}
	}
	message := "Invalid " + label + " component response"
	if err != nil {
		message = fmt.Sprintf("%s component %s: %v", label, argv[1], err)
	}
	return errors.New(message)
}

type workflowFault struct {
	fromAdapter   bool
	rawMessage    json.RawMessage
	Code, Message string
	ExitCode      int
	Retryable     bool
	Details       json.RawMessage
}

func (e *workflowFault) Error() string { return e.Message }

func (e *workflowFault) outputMessage() any {
	if e.rawMessage != nil {
		return e.rawMessage
	}
	return e.Message
}

// The public CLI renders errors once. Embedded workflows return these same
// diagnostics to their owner without writing into a control protocol's stdout.
func commandFault(err error) *workflowFault {
	var f *workflowFault
	if errors.As(err, &f) {
		return f
	}
	var p *configProblem
	if errors.As(err, &p) {
		return &workflowFault{Code: p.Code, Message: p.Message, ExitCode: p.ExitCode, Details: p.Details}
	}
	return &workflowFault{Code: "INTERNAL_ERROR", Message: err.Error(), ExitCode: 6}
}
func commandOutcome(err error) int {
	if err == nil {
		return 0
	}
	f := commandFault(err)
	return detailedCommandError(f.Code, f.outputMessage(), f.ExitCode, f.Retryable, f.Details)
}

// A throughput adapter can finish early with an offline preview or a partial
// report after a child failure. Neither is an acknowledgement to dispatch again.
type workflowEnd struct{ data json.RawMessage }

func (e *workflowEnd) Error() string { return "workload adapter finished" }

func readWorkflowFrame(in *json.Decoder, dst any) error {
	var raw json.RawMessage
	if err := in.Decode(&raw); err != nil {
		return err
	}
	// Ordinary acknowledgements include arrays of throughput observations. Only
	// these reserved envelopes end a public exchange between stages.
	if bytes.HasPrefix(raw, []byte(`{"$failure":`)) {
		var reply struct {
			Failure workflowFault `json:"$failure"`
		}
		if json.Unmarshal(raw, &reply) != nil || reply.Failure.Code == "" || reply.Failure.ExitCode < 1 || reply.Failure.ExitCode > 255 {
			return fmt.Errorf("invalid workload adapter failure")
		}
		reply.Failure.fromAdapter = true
		return &reply.Failure
	}
	if bytes.HasPrefix(raw, []byte(`{"$result":`)) {
		var reply struct {
			Result json.RawMessage `json:"$result"`
		}
		if json.Unmarshal(raw, &reply) != nil || len(reply.Result) == 0 || reply.Result[0] != '{' {
			return fmt.Errorf("invalid workload adapter result")
		}
		return &workflowEnd{reply.Result}
	}
	if p, ok := dst.(*json.RawMessage); ok {
		*p = raw
		return nil
	}
	return json.Unmarshal(raw, dst)
}
