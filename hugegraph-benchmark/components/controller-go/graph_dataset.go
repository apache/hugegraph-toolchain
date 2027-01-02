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
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Keep conversion, archive validation and reference generation in the one
// existing Python component. The CLI owns its deadline, output and signals.
func graphDataCommand(a componentAction, r route, dist string, pretty bool) (int, bool) {
	root := filepath.Dir(dist)
	command := strings.ReplaceAll(a.Path, " ", ".")
	switch a.Path {
	case "graph dataset list":
		raw, err := os.ReadFile(filepath.Join(root, "benchmarks/graph-query-v0.1/datasets.json"))
		if err != nil || !json.Valid(raw) {
			return 0, false
		}
		return output(command, json.RawMessage(raw), pretty), true
	case "graph dataset prepare", "graph reference index", "graph reference export":
	default:
		return 0, false
	}
	opts := a.optionValues()
	program := opts["python"].(string)
	flags := make(map[string]string, len(r.Options))
	for flag, opt := range r.Options {
		flags[opt.Key] = flag
	}
	dataset := a.Path == "graph dataset prepare"
	var args []string
	var seconds int64
	limit, grace := 1<<20, int64(5)
	if dataset {
		out, err := filepath.Abs(opts["out"].(string))
		if err != nil || program == "" {
			return 0, false
		}
		args = []string{filepath.Join(root, "tools/graph-dataset.py"), "--out", out}
		seconds = map[string]int64{"1": 7200, "10": 21600, "100": 172800}[opts["scale"].(string)]
		limit, grace = 8<<20, 10
	} else {
		args = []string{filepath.Join(root, "tools/graph-reference.py"), strings.TrimPrefix(a.Path, "graph reference ")}
	}
	// Ordered options preserve the exact component argv shown by reference dry-runs.
	for _, opt := range a.Options {
		key := opt[0].(string)
		if key == "python" || dataset && key == "out" || !dataset && key == "dryRun" {
			continue
		}
		args = append(args, flags[key])
		if enabled, ok := opt[1].(bool); ok {
			if !enabled {
				args = args[:len(args)-1]
			}
			continue
		}
		v := opt[1].(string)
		if key == "maxSeconds" || dataset && key != "scale" && key != "cache" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != v || n < -9007199254740991 || n > 9007199254740991 {
				return 0, false
			}
			if key == "maxSeconds" {
				if !dataset && (n < 1 || n > 604800) {
					return usageError("GRAPH_REFERENCE_BUDGET", "max-seconds must be an integer from 1 to 604800"), true
				}
				if dataset && (n < 0 || n > 2147473) {
					return 0, false
				}
				seconds = n
			}
		}
		args = append(args, v)
	}
	if !dataset && opts["dryRun"] == true {
		return output(command, map[string]any{"executable": program, "args": args, "dispatched": false, "written": false}, pretty), true
	}
	if program == "" {
		return 0, false
	}
	return graphPython(command, program, args, time.Duration(seconds+grace)*time.Second, limit, pretty), true
}

func graphPython(command, program string, args []string, timeout time.Duration, limit int, pretty bool) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	data, err := graphPythonResult(ctx, program, args, timeout, limit)
	if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	return output(command, data, pretty)
}

func graphPythonResult(ctx context.Context, program string, args []string, timeout time.Duration, limit int) (json.RawMessage, error) {
	timed, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	buf, stderr, err := adapterOutput(timed, program, args, limit, syscall.SIGTERM)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("AbortError: The operation was aborted")
	}
	if err != nil {
		msg := "Error: " + err.Error()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			msg = fmt.Sprintf("Error: Command failed: %s %s\n%s", program, strings.Join(args, " "), stderr)
		}
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			msg = "Error: spawn " + program + " ENOENT"
		}
		return nil, errors.New(msg)
	}
	if !json.Valid(buf) {
		if len(strings.TrimSpace(string(buf))) == 0 {
			return nil, fmt.Errorf("SyntaxError: Unexpected end of JSON input")
		}
		return nil, fmt.Errorf("SyntaxError: Invalid JSON from graph component")
	}
	return json.RawMessage(buf), nil
}
