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
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const offlineReplyLimit = 4 << 20

// The evidence reader verifies original run files. Go owns the public options,
// process deadline, report rendering and publication.
func offlineReportCommand(call componentAction, dist string, pretty bool) (int, bool) {
	if call.Path == "http throughput report" || call.Path == "graph report" {
		opts := call.optionValues()
		args := []string{filepath.Join(filepath.Dir(dist), "components/http/throughput-reader.mjs"), "public-report", call.Args[0].(string), opts["out"].(string)}
		if path, ok := opts["targetDiagnostics"].(string); ok {
			args = append(args, path)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if _, native := stockControllerRuntime(); native {
			dir, err := configAbs(call.Args[0].(string))
			if err == nil {
				in, err := readThroughputReportInput(dir)
				if err == nil {
					out, err := configAbs(opts["out"].(string))
					if err != nil {
						return commandOutcome(err), true
					}
					var diagnostics string
					if path, _ := opts["targetDiagnostics"].(string); path != "" {
						diagnostics, err = configAbs(path)
						if err != nil {
							return commandOutcome(err), true
						}
					}
					data, err := nativeArchiveReport(ctx, dist, archiveReportRequest{dir, out, diagnostics, in})
					if err != nil {
						return commandOutcome(err), true
					}
					return output(strings.ReplaceAll(call.Path, " ", "."), data, pretty), true
				}
				if !errors.Is(err, errProtocolCompatibility) {
					return commandOutcome(err), true
				}
			}
		}
		var data json.RawMessage
		if code := nodeAction(ctx, "throughput report", args, nil, &data); code != 0 {
			return code, true
		}
		return output(strings.ReplaceAll(call.Path, " ", "."), data, pretty), true
	}
	if call.Path != "http report" && call.Path != "http compare" {
		return 0, false
	}
	action := strings.TrimPrefix(call.Path, "http ")
	opts := call.optionValues()
	if action == "report" {
		opts["directory"] = call.Args[0]
	}
	v := opts["windowMs"].(string)
	n := cliNumber(v)
	if math.IsNaN(n) || math.IsInf(n, 0) {
		opts["windowMs"] = nil
	} else {
		opts["windowMs"] = n
	}
	body, err := json.Marshal(opts)
	if err != nil || len(body) > 65536 {
		return 0, false
	}
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	parent, release := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer release()
	ctx, stop := context.WithTimeout(parent, 300*time.Second)
	defer stop()
	args := []string{filepath.Join(filepath.Dir(dist), "components/http/reports.mjs"), action, string(body)}
	var stdout []byte
	if _, native := stockControllerRuntime(); native {
		stdout, err = nativeOfflineReport(ctx, dist, node, args)
	} else {
		stdout, _, err = adapterOutput(ctx, node, args, offlineReplyLimit, os.Kill)
	}
	if err != nil && (len(stdout) == 0 || ctx.Err() != nil) {
		// Preserve the public cause from Node's child-process error, including
		// null after termination and a numeric status for component exits.
		var cause any
		var exit *exec.ExitError
		switch {
		case errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound):
			cause = "ENOENT"
		case errors.Is(err, os.ErrPermission):
			cause = "EACCES"
		case errors.As(err, &exit) && exit.ExitCode() >= 0:
			cause = exit.ExitCode()
		}
		details, _ := json.Marshal(map[string]any{"cause": cause})
		return detailedCommandError("REPORT_COMPONENT", "Offline reporting failed or exceeded its 300-second deadline; split inputs and retry with a new output", 6, false, details), true
	}
	var reply struct {
		OK    *bool
		Data  json.RawMessage
		Error struct {
			Code, Message *string
			Details       json.RawMessage
		}
	}
	if !json.Valid(stdout) {
		return commandError("REPORT_PROTOCOL", "Report component returned invalid JSON", 6), true
	}
	if json.Unmarshal(stdout, &reply) == nil && reply.OK != nil {
		if !*reply.OK && reply.Error.Code != nil && reply.Error.Message != nil {
			return detailedCommandError(*reply.Error.Code, *reply.Error.Message, 2, false, reply.Error.Details), true
		}
		raw := bytes.TrimSpace(reply.Data)
		if *reply.OK && len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') {
			return output("http."+action, json.RawMessage(raw), pretty), true
		}
	}
	return commandError("REPORT_PROTOCOL", "Report component returned an invalid envelope", 6), true
}
