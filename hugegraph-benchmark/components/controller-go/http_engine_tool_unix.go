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
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

func engineToolCommand(a componentAction, dist string, pretty bool) (int, bool) {
	opts := a.optionValues()
	out, err := configAbs(opts["out"].(string))
	if err != nil {
		return 0, false
	}
	ctx := context.Background()
	root := filepath.Dir(dist)
	cwd, err := configAbs(".")
	if err != nil {
		return 0, false
	}
	program := "python3"
	timeout := 45000
	var args []string
	if a.Path == "http engine build" {
		goPath, err := configAbs(opts["go"].(string))
		if err != nil {
			return 0, false
		}
		if _, native := stockControllerRuntime(); native {
			ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
			result, err := buildHTTPExecutor(ctx, root, goPath, out)
			if err != nil {
				return commandOutcome(err), true
			}
			return output("http.engine.build", result, pretty), true
		}
		program = os.Getenv("HGBENCH_NODE")
		if program == "" {
			program = "node"
		}
		if path, err := exec.LookPath(program); err == nil {
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				program = resolved
			}
		}
		args = []string{filepath.Join(root, "components/http-go/build.mjs"), "--go", goPath, "--out", out}
		timeout = 330000
	} else {
		binary, err := configAbs(opts["binary"].(string))
		if err != nil {
			return 0, false
		}
		_, err = inspectHTTPBinary(ctx, binary)
		if errors.Is(err, errProtocolCompatibility) {
			var identity json.RawMessage
			err = nodeValue(ctx, "clock binary", []string{filepath.Join(dist, "http-clock-reader.js"), "--inspect-binary", binary}, nil, &identity)
		}
		if err != nil {
			var path *os.PathError
			if errors.As(err, &path) {
				err = presetFileError{artifactIO(path.Op, path.Path, path.Err)}
			}
			return commandOutcome(err), true
		}
		args = []string{filepath.Join(root, "components/http/go-clock-probe.py"), "--binary", binary, "--image-id", opts["imageId"].(string), "--out", out}
	}
	plan := processPlan{Command: append([]string{program}, args...), Cwd: cwd, TimeoutMs: int64(timeout), TerminateGraceMs: 10000, MaxLogBytes: 1 << 20}
	body, err := jsJSON(plan)
	if err != nil {
		return commandOutcome(err), true
	}
	result, err := guardedComponent(ctx, "__capture-component", cwd, body)
	if err != nil {
		return commandOutcome(err), true
	}
	if f := result.Error; f != nil {
		message := "Error: " + f.Message
		switch f.Code {
		case "COMPONENT_FAILED", "TASK_TIMEOUT":
			message = fmt.Sprintf("Error: Command failed: %s %s\n%s", program, strings.Join(args, " "), result.Diagnostic)
		case "TASK_LOG_LIMIT":
			stream, _, _ := strings.Cut(f.Message, " ")
			message = "RangeError [ERR_CHILD_PROCESS_STDIO_MAXBUFFER]: " + stream + " maxBuffer length exceeded"
		}
		return commandError("INTERNAL_ERROR", message, 6), true
	}
	raw := bytes.TrimSpace(result.Captured)
	if !json.Valid(result.Captured) {
		var parsed json.RawMessage
		err = nodeValue(ctx, "engine result", []string{filepath.Join(dist, "http-clock-reader.js"), "--parse"}, bytes.NewReader(result.Captured), &parsed)
		if err != nil {
			return commandOutcome(err), true
		}
		raw = parsed
	}
	return output(strings.ReplaceAll(a.Path, " ", "."), runtimeWireValue(raw), pretty), true
}
