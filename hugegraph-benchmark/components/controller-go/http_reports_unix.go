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
	"io"
	"os"
	"path/filepath"
)

// Keep the 300-second public deadline and the legacy whole-command adapter for
// custom runtimes. Stock readers return input facts; the controller owns replay,
// inspection and the single publication.
func nativeOfflineReport(ctx context.Context, dist, node string, args []string) (body []byte, failure error) {
	var proc *workflowProcess
	var unbind func() bool
	defer func() {
		if proc == nil {
			return
		}
		if closeErr := proc.close(); closeErr != nil && (failure == nil || errors.Is(failure, io.EOF) || errors.Is(failure, os.ErrClosed)) {
			failure = closeErr
		}
		unbind()
	}()
	readFact := func(step comparisonReadStep, dest any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if proc == nil {
			var err error
			proc, err = startWorkflowProcess(ctx, node, append(args, "--report-facts")...)
			if err != nil {
				return err
			}
			process := proc.cmd.Process
			unbind = context.AfterFunc(ctx, func() { _ = process.Kill() })
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := proc.out.Encode(step); err != nil {
			return err
		}
		var frame struct {
			Value json.RawMessage
			Error *struct {
				Code, Message string
				Details       json.RawMessage
			}
		}
		if err := proc.in.Decode(&frame); err != nil {
			return err
		}
		if e := frame.Error; e != nil {
			fault := reportFault{Code: e.Code, Message: e.Message}
			if e.Details != nil {
				fault.Details = e.Details
			}
			return &archivePublicationError{fault}
		}
		if frame.Value == nil {
			return errors.New("Missing offline report fact")
		}
		return json.Unmarshal(frame.Value, dest)
	}
	data, err := planAndExecuteOffline(ctx, json.RawMessage(args[2]), args[1] == "report", func(step comparisonReadStep, dest any) error {
		switch step.Action {
		case "reporter":
			id, err := identifyBuild(filepath.Dir(dist))
			if err != nil {
				return &archivePublicationError{reportFault{Code: "REPORT_FAILED", Message: err.Error()}}
			}
			*dest.(*json.RawMessage), err = jsJSON(id)
			return err
		case "publish":
			*dest.(*bool) = ctx.Err() == nil
			return ctx.Err()
		default:
			return readFact(step, dest)
		}
	})
	var fault *archivePublicationError
	if errors.As(err, &fault) {
		return offlineReportEnvelope(orderedObjectJSON(map[string]any{"ok": false, "error": fault.Fault}, "ok error"))
	}
	if err != nil {
		return nil, err
	}
	return offlineReportEnvelope(orderedObjectJSON(map[string]any{"ok": true, "data": data}, "ok data"))
}

// The external reader protocol includes its terminating newline in the limit.
// Preserve the same public truncation diagnostic for stock and custom readers.
func offlineReportEnvelope(raw json.RawMessage) ([]byte, error) {
	line := append(raw, '\n')
	if len(line) > offlineReplyLimit {
		return line[:offlineReplyLimit], errors.New("stdout maxBuffer length exceeded")
	}
	return line, nil
}
