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
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Each state file is opened once. SDK readers receive the selected JSON as
// text so the JS caller can retain negative zero, large exponents and UTF-16.
type graphStatusRecord struct {
	Name    string         `json:"name"`
	State   string         `json:"state,omitempty"`
	Source  *[]byte        `json:"source,omitempty"`
	File    *artifactFault `json:"file,omitempty"`
	Problem string         `json:"problem,omitempty"`
}

func readGraphStatusFile(out, name string) (graphStatusRecord, bool) {
	const limit = 8 << 20
	const invalid = "Use bounded regular state files"
	path := filepath.Join(out, name)
	row := graphStatusRecord{Name: name}
	leaf, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return row, false
	}
	if err != nil {
		row.File = artifactIO("lstat", path, err)
		return row, true
	}
	if !leaf.Mode().IsRegular() || leaf.Size() > limit {
		row.Problem = invalid
		return row, true
	}
	f, err := openEvidenceInput(path)
	if err != nil {
		row.File = artifactIO("open", path, err)
		return row, true
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		row.File = artifactIO("fstat", path, err)
		return row, true
	}
	if !info.Mode().IsRegular() || !os.SameFile(leaf, info) || info.Size() > limit {
		row.Problem = invalid
		return row, true
	}
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		row.File = artifactIO("read", path, err)
		return row, true
	}
	if len(body) > limit {
		row.Problem = invalid
		return row, true
	}
	original := body
	if !utf8.Valid(body) {
		body = []byte(graphUTF8(string(body)))
	}
	raw := bytes.TrimSpace(body)
	if !json.Valid(body) || bytes.Equal(raw, []byte("null")) {
		// Preserve the captured bytes for the SDK and for deeper historical
		// documents that require the compatibility reader.
		row.Source = &original
	} else {
		row.State = string(graphStatusState(raw))
	}
	return row, true
}

func graphStatusState(raw []byte) json.RawMessage {
	// Property access on a non-null JSON primitive or array yields undefined.
	if raw[0] != '{' {
		return json.RawMessage("{}")
	}
	var src map[string]json.RawMessage
	_ = json.Unmarshal(raw, &src)
	if scale := src["scaleFactor"]; scale == nil || string(scale) == "null" {
		var id map[string]json.RawMessage
		_ = json.Unmarshal(src["identity"], &id)
		src["scaleFactor"] = id["scaleFactor"]
	}
	state := newGraphState()
	for _, key := range []string{"kind", "stage", "status", "scaleFactor", "completedShards", "current", "coverage", "activeTask", "failure", "incomplete"} {
		if value := src[key]; value != nil {
			if key == "current" {
				key = "currentShard"
			}
			state.set(key, value)
		}
	}
	return state.wire()
}

// SDK callers parse the selected original number and string tokens. A public
// CLI round trip also applies JSON.stringify's number and property ordering.
func formatGraphStatus(dist string, row graphStatusRecord) (json.RawMessage, error) {
	if row.File != nil {
		return nil, errors.New(loaderFileDiagnostic(row.File))
	}
	if row.Problem != "" {
		return nil, invalidConfig("GRAPH_STATUS", row.Problem)
	}
	raw, action := row.State, "--format-status"
	if row.Source != nil {
		raw, action = string(*row.Source), "--project-status"
		if message := jsonDiagnostic([]byte(raw)); message != "" {
			return nil, errors.New("SyntaxError: " + message)
		}
		if strings.TrimSpace(raw) == "null" && json.Valid([]byte(raw)) {
			return nil, errors.New("TypeError: Cannot read properties of null (reading 'kind')")
		}
	} else {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if data, err := replayJSONValue(dec, []byte(raw), 0); err == nil {
			return data, nil
		}
	}
	var state json.RawMessage
	// An 8 MiB state can expand to 24 MiB after Node's UTF-8 replacement.
	err := boundedNodeValue(context.Background(), "", "graph status JSON", []string{filepath.Join(dist, "graph-project.js"), action}, strings.NewReader(raw), &state, 32<<20)
	return state, err
}

const graphStatusScope = "Local progress records only; no target queries, scans or process launches"

func graphStatusCommand(dist, directory string, pretty, sdk bool) int {
	out, err := filepath.Abs(directory)
	if err != nil {
		return commandOutcome(err)
	}
	states := newGraphState()
	var rows []graphStatusRecord
	for _, name := range []string{"prepare-state.json", "state.json", "dataset/prepare-state.json", "import/state.json", "quick/state.json", "standard/state.json"} {
		row, found := readGraphStatusFile(out, name)
		if !found {
			continue
		}
		if sdk {
			rows = append(rows, row)
			if row.File != nil || row.Problem != "" {
				break
			}
			continue
		}
		state, err := formatGraphStatus(dist, row)
		if err != nil {
			return commandOutcome(err)
		}
		states.set(name, state)
	}
	if len(rows) == 0 && len(states.indices) == 0 {
		return usageError("GRAPH_STATUS", "No graph preparation, import or measurement state was found")
	}
	if sdk {
		return output("graph.status", map[string]any{"rows": rows, "scope": graphStatusScope}, false)
	}
	data := struct {
		Directory string          `json:"directory"`
		States    json.RawMessage `json:"states"`
		Scope     string          `json:"scope"`
	}{out, states.wire(), graphStatusScope}
	return output("graph.status", data, pretty)
}
