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
	"cmp"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The component emits Python JSON. Public command output has always passed
// through JSON.parse/stringify, including JS number precision and key order.
func runtimeWireValue(raw json.RawMessage) json.RawMessage {
	switch raw[0] {
	case '{':
		state, _ := readGraphState(raw)
		fields := make([]graphStateField, 0, len(state.fields))
		seen := map[string]int{}
		ranks := map[string]uint64{}
		for _, f := range state.fields {
			key := runtimeWireValue(f.key)
			id := string(key)
			if i, ok := seen[id]; ok {
				fields[i].value = f.value
				continue
			}
			var name string
			_ = json.Unmarshal(key, &name)
			ranks[id] = configIndex(name)
			seen[id] = len(fields)
			fields = append(fields, graphStateField{key: key, value: f.value})
		}
		slices.SortStableFunc(fields, func(a, b graphStateField) int { return cmp.Compare(ranks[string(a.key)], ranks[string(b.key)]) })
		for i := range fields {
			fields[i].value = runtimeWireValue(fields[i].value)
		}
		state.fields = fields
		return state.wire()
	case '[':
		var values []json.RawMessage
		_ = json.Unmarshal(raw, &values)
		for i := range values {
			values[i] = runtimeWireValue(values[i])
		}
		return joinConfigArray(values)
	case '"':
		var str string
		_ = json.Unmarshal(raw, &str)
		if strings.ContainsRune(str, utf8.RuneError) && escapedSurrogate.Match(raw) {
			return raw
		}
		b, _ := jsJSON(str)
		return b
	case 't', 'f', 'n':
		return raw
	default:
		n, _ := strconv.ParseFloat(string(raw), 64)
		if math.IsInf(n, 0) {
			return json.RawMessage("null")
		}
		if n == 0 {
			return json.RawMessage("0")
		}
		b, _ := jsJSON(n)
		return b
	}
}

func runtimeReply(stdout, stderr []byte, exit int) (json.RawMessage, error) {
	protocol := func(message string) error { return checkpointFault("HTTP_RUNTIME_PROTOCOL", message, 6) }
	raw := bytes.TrimSpace(stdout)
	if !json.Valid(raw) {
		return nil, protocol("Runtime component did not return bounded JSON")
	}
	if raw[0] != '{' {
		return nil, protocol("Runtime component returned invalid envelope")
	}
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, err
	}
	if exit != 0 || string(reply["ok"]) != "true" {
		if exit != 2 && exit != 3 {
			exit = 6
		}
		fault := checkpointFault("HTTP_RUNTIME_FAILED", "Runtime provenance failed; inspect preserved proof and cleanup state", exit)
		fault.Details = reply["error"]
		if len(fault.Details) == 0 || string(fault.Details) == "null" {
			fault.Details, _ = jsJSON(map[string]json.RawMessage{"diagnostic": diagnosticPrefix(stderr, 2048)})
		}
		return nil, fault
	}
	data := reply["data"]
	if len(data) == 0 || data[0] != '{' {
		return nil, protocol("Runtime component returned invalid data")
	}
	return data, nil
}

func runRuntimeComponent(parent context.Context, dist string, args []string, timeout, grace time.Duration) (json.RawMessage, error) {
	argv := append([]string{"-B", filepath.Join(filepath.Dir(dist), "components", "http", "runtime-provenance.py")}, args...)
	stdout, stderr, status, err := runtimeComponent.run(parent, componentPython(), argv, timeout, grace+3*time.Second)
	if err != nil {
		return nil, err
	}
	return runtimeReply(stdout, stderr, status)
}

func httpRuntimeCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	kind, ok := strings.CutPrefix(a.Path, "http runtime ")
	if !ok {
		return 0, false
	}
	if program, set := os.LookupEnv("HGBENCH_PYTHON"); set && program == "" {
		return 0, false
	}
	args := []string{kind}
	timeout, grace := 30*time.Second, 10*time.Second
	var proof string
	switch kind {
	case "describe":
	case "stop", "verify":
		path, err := configAbs(a.Args[0].(string))
		if err != nil {
			return 0, false
		}
		args = append(args, "--proof", path)
	case "probe":
		file := a.Args[0].(string)
		raw, err := configFile(file, 65536)
		if err != nil {
			return configCommandResult("http.runtime.probe", nil, nil, err, pretty, false)
		}
		spec, err := normalizeConfig(contracts, "http-runtime-provenance-spec", raw)
		var checked struct {
			Budgets struct{ WallMs, CleanupMs, HandshakeMs, MaxRawBytes, MaxEvidenceBytes int }
		}
		decoded := err == nil && json.Unmarshal(spec, &checked) == nil
		b := checked.Budgets
		if !decoded || b.HandshakeMs*3 > b.WallMs || b.MaxRawBytes >= b.MaxEvidenceBytes {
			problem := runtimeSpecProblem(file, raw, contracts["http-runtime-provenance-spec"])
			if problem == errProtocolCompatibility {
				return 0, false
			}
			return commandOutcome(problem), true
		}
		opts := a.optionValues()
		specPath, e1 := configAbs(file)
		runtimePath, e2 := configAbs(opts["runtime"].(string))
		out, e3 := configAbs(opts["out"].(string))
		if e1 != nil || e2 != nil || e3 != nil {
			return 0, false
		}
		args = append(args, "--spec", specPath, "--runtime", runtimePath, "--out", out)
		timeout = time.Duration(b.WallMs+b.CleanupMs+5000) * time.Millisecond
		grace = time.Duration(b.CleanupMs) * time.Millisecond
		proof = out
	default:
		return 0, false
	}
	return runGroupedCommand(httpComponentRequest{Args: args, TimeoutMs: int(timeout.Milliseconds()), CleanupMs: int(grace.Milliseconds()), Public: true, Pretty: pretty, Proof: proof})
}
