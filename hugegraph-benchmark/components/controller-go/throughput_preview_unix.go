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
	"os/signal"
	"path/filepath"
	"syscall"
)

// Preview is read-only. Historical inputs that require source schema diagnostics
// can be passed through before any workload or output directory is reserved.
func previewThroughput(ctx context.Context, dist, node, file, root, track string, opts map[string]any) (json.RawMessage, error) {
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	workload := throughputWorkload{File: file, Root: root, Track: track, Options: opts}
	compiled, err := workload.compile(dist, func(step planSourceStep, value any) error {
		if node == "" || step.Action == "source-input" || step.Action == "source-settings" {
			return errProtocolCompatibility
		}
		body, err := jsJSON(step)
		if err != nil {
			return err
		}
		raw, _, err := adapterInputOutput(ctx, node, []string{filepath.Join(dist, "throughput-plan-source.js"), "--fact"}, bytes.NewReader(body), 16<<20, syscall.SIGTERM)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var reply struct {
			OK       bool
			Data     json.RawMessage
			Error    workflowFault
			ExitCode int
		}
		if json.Unmarshal(raw, &reply) != nil {
			return errProtocolCompatibility
		}
		if !reply.OK && reply.Error.Code != "" {
			reply.Error.ExitCode = reply.ExitCode
			return &reply.Error
		}
		if err != nil || !reply.OK {
			return errProtocolCompatibility
		}
		return json.Unmarshal(reply.Data, value)
	})
	if err != nil {
		return nil, err
	}
	p, err := readGraphState(compiled.Preview)
	if err != nil {
		return nil, err
	}
	p.set("written", false)
	p.set("dispatched", false)
	return p.wire(), nil
}

func throughputPreviewValue(ctx context.Context, dist, node, file, root, track string, opts map[string]any) (json.RawMessage, bool, error) {
	raw, err := previewThroughput(ctx, dist, node, file, root, track, opts)
	var issue *configProblem
	if errors.As(err, &issue) {
		return nil, true, &workflowFault{Code: issue.Code, Message: issue.Message, ExitCode: issue.ExitCode, Details: issue.Details}
	}
	if errors.Is(err, errProtocolCompatibility) {
		return nil, false, nil
	}
	var path *os.PathError
	if errors.As(err, &path) {
		return nil, false, nil
	}
	return raw, true, err
}
