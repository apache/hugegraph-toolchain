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
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	"unicode/utf16"
)

// The protocol clips child diagnostics by JavaScript string length. Preserve
// even a final half-surrogate when the original UTF-16 limit splits a pair.
func diagnosticPrefix(raw []byte, limit int) json.RawMessage {
	units := utf16.Encode([]rune(string(raw)))
	if len(units) <= limit {
		v, _ := json.Marshal(string(raw))
		return v
	}
	units = units[:limit]
	last := units[len(units)-1]
	if last >= 0xd800 && last <= 0xdbff {
		v, _ := json.Marshal(string(utf16.Decode(units[:len(units)-1])))
		return append(v[:len(v)-1], fmt.Sprintf(`\u%04x"`, last)...)
	}
	v, _ := json.Marshal(string(utf16.Decode(units)))
	return v
}

func specificationFailure(exit int, details map[string]json.RawMessage) int {
	wire, _ := json.Marshal(details)
	return detailedCommandError("SPEC_CHECK_FAILED", "Cannot verify the local specification; requires Python 3.9+ and intact bundled files", exit, false, wire)
}

func specificationCommand(dist, action, id, command string, requireRelease, pretty bool) int {
	program, set := os.LookupEnv("HGBENCH_PYTHON")
	if !set {
		program = "python3"
	} else if program == "" {
		raw, _ := json.Marshal("The argument 'file' cannot be empty. Received ''")
		return specificationFailure(2, map[string]json.RawMessage{"diagnostic": raw})
	}
	args := []string{filepath.Join(filepath.Dir(dist), "benchmarks", "ldbc-snb-interactive-v1", "verify.py"), action}
	if id != "" {
		args = append(args, "--id", id)
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	stdout, stderr, err := adapterOutput(ctx, program, args, 2<<20, syscall.SIGTERM)
	if err != nil {
		exit := 2
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			exit = 3
		}
		return specificationFailure(exit, map[string]json.RawMessage{"componentOutput": diagnosticPrefix(stdout, 4096), "diagnostic": diagnosticPrefix(stderr, 1024)})
	}
	var fields map[string]json.RawMessage
	var version float64
	var op string
	if json.Unmarshal(stdout, &fields) != nil || json.Unmarshal(fields["schemaVersion"], &version) != nil || version != 1 ||
		!bytes.Equal(fields["ok"], []byte("true")) || json.Unmarshal(fields["command"], &op) != nil || op != action {
		message := "Unexpected specification component response"
		if !json.Valid(stdout) || bytes.Equal(bytes.TrimSpace(stdout), []byte("null")) {
			// Only reproduce a runtime-specific parse diagnostic here. Send the
			// captured output; the Python component has already run exactly once.
			var reply struct{ Diagnostic string }
			if code := nodeAction(parent, "specification", []string{filepath.Join(dist, "benchmark-spec.js"), "--response-diagnostic"}, bytes.NewReader(stdout), &reply); code != 0 {
				return code
			}
			message = reply.Diagnostic
		}
		diagnostic, _ := json.Marshal(message)
		return specificationFailure(2, map[string]json.RawMessage{"diagnostic": diagnostic})
	}
	if requireRelease {
		return detailedCommandError("SPEC_RELEASE_NOT_READY", "Real release prerequisites remain; inspect releaseGates", 3, false, fields["data"])
	}
	if fields["data"] == nil {
		// JSON.stringify omits an undefined component result.
		enc := json.NewEncoder(os.Stdout)
		if pretty {
			enc.SetIndent("", "  ")
		}
		_ = enc.Encode(struct {
			SchemaVersion int    `json:"schemaVersion"`
			OK            bool   `json:"ok"`
			Command       string `json:"command"`
			Next          []any  `json:"nextActions"`
		}{1, true, command, []any{}})
		return 0
	}
	return output(command, fields["data"], pretty)
}
