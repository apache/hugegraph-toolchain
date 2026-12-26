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
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

type presetProjectSource struct {
	Path   string `json:"path"`
	Raw    []byte `json:"raw"`
	SHA256 string `json:"sha256"`
	data   presetDocument
}
type presetProject struct {
	ProjectPath string                         `json:"projectPath"`
	ProjectRaw  []byte                         `json:"projectRaw"`
	Project     json.RawMessage                `json:"project"`
	Sources     map[string]presetProjectSource `json:"sources"`
	Target      json.RawMessage                `json:"target"`
	project     presetDocument
}

func presetProjectFileError(role, path, reason string) error {
	f := checkpointFault("HTTP_PRESET_PROJECT_FILE", "A saved project source is missing or invalid", 2)
	f.Details = orderedObjectJSON(map[string]any{"role": role, "path": path, "reason": reason, "suggestion": "Update this source reference in the project; no workload defaults were changed"}, "role path reason suggestion")
	return f
}
func readPresetProject(file string, contracts map[string]json.RawMessage) (*presetProject, error) {
	path, err := configAbs(file)
	if err != nil {
		return nil, err
	}
	raw, _, err := presetInput(path)
	if err != nil {
		if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
			f := checkpointFault("HTTP_PRESET_PROJECT_UNREADABLE", "Cannot read the saved HTTP project", 2)
			f.Details = orderedObjectJSON(map[string]any{"path": path, "suggestion": "Copy examples/http-project.json, then set its four source references once"}, "path suggestion")
			return nil, f
		}
		return nil, err
	}
	doc, err := presetObject(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	if err != nil {
		return nil, err
	}
	wire, err := normalizeConfig(contracts, "http-project", doc.raw)
	if err != nil {
		return nil, err
	}
	project, err := presetObject(wire)
	if err != nil {
		return nil, err
	}
	result := &presetProject{ProjectPath: path, ProjectRaw: raw, Project: wire, Sources: map[string]presetProjectSource{}, project: project}
	refs := project.values["sources"].(map[string]any)
	for _, role := range presetSourceRoles {
		ref, err := resolveLoaderPath(filepath.Dir(path), refs[role].(string))
		if err != nil {
			return nil, err
		}
		raw, sha, err := presetInput(ref)
		if err != nil {
			var f *workflowFault
			if errors.As(err, &f) {
				return nil, presetProjectFileError(role, ref, f.Code)
			}
			return nil, err
		}
		value, err := presetObject(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
		if err != nil {
			return nil, err
		}
		result.Sources[role] = presetProjectSource{ref, raw, sha, value}
	}
	target, err := normalizedPresetTarget(contracts, result.Sources["settings"].data.raw)
	if err != nil {
		return nil, err
	}
	result.Target = target.wire()
	runtime := result.Sources["runtime"].data.values
	for _, key := range []string{"driver", "collector", "supervisor"} {
		if _, ok := runtime[key].(map[string]any); !ok {
			return nil, errProtocolCompatibility
		}
	}
	if runtime["kind"] != "http-comparison-runtime" || (runtime["schemaVersion"] != 1.0 && runtime["schemaVersion"] != 2.0) {
		return nil, checkpointFault("HTTP_PRESET_PROJECT_RUNTIME", "Use an existing comparison runtime with explicit driver, collector and supervisor resources", 2)
	}
	if result.Sources["environment"].data.values["kind"] != "http-comparison-host-environment" {
		return nil, checkpointFault("HTTP_PRESET_PROJECT_EVIDENCE", "Use the original build inventory and host-environment evidence JSON files", 2)
	}
	if !validPresetExecutor(project.values, runtime) {
		return nil, checkpointFault("HTTP_PROJECT_EXECUTOR_MISMATCH", "Project engine, binary and CPU/RSS limits must match the saved comparison runtime", 2)
	}
	return result, nil
}

func presetProjectSDK(dist string) int {
	var file string
	if json.NewDecoder(os.Stdin).Decode(&file) != nil {
		return commandError("INTERNAL_ERROR", "Invalid preset project path", 6)
	}
	result, err := readPresetProject(file, installedConfigContracts(dist))
	if errors.Is(err, errProtocolCompatibility) {
		return output("http.preset.project", nil, false)
	}
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.preset.project", result, false)
}
