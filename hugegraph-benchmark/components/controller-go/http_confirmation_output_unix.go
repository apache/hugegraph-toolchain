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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A source reference may describe a missing execution. Resolve every existing
// ancestor before testing overlap with the proposed output.
func confirmationCanonical(path string) (string, error) {
	cursor, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var suffix []string
	for {
		physical, err := filepath.EvalSymlinks(cursor)
		if err == nil {
			slices.Reverse(suffix)
			return filepath.Join(append([]string{physical}, suffix...)...), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", presetFileError{artifactIO("realpath", cursor, err)}
		}
		parent := filepath.Dir(cursor)
		if parent == cursor {
			return "", confirmationFault("INPUT_PATH", orderedObjectJSON(map[string]any{"path": path}, "path"))
		}
		suffix = append(suffix, filepath.Base(cursor))
		cursor = parent
	}
}

func confirmationDestination(out string, protected, refs []string) (string, error) {
	requested, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(requested)
	physical, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", presetFileError{artifactIO("realpath", parent, err)}
	}
	dir := filepath.Join(physical, filepath.Base(requested))
	// Resolve all references before testing any overlap, as in the original planner.
	for _, ref := range refs {
		p, err := confirmationCanonical(ref)
		if err != nil {
			return "", err
		}
		protected = append(protected, p)
	}
	for _, p := range protected {
		if dir == p || strings.HasPrefix(dir, p+string(filepath.Separator)) || strings.HasPrefix(p, dir+string(filepath.Separator)) {
			return "", confirmationFault("OUTPUT_OVERLAP", orderedObjectJSON(map[string]any{"output": dir}, "output"))
		}
	}
	return dir, nil
}

func reserveConfirmation(dir string, preview bool) (string, error) {
	if preview {
		root, err := os.MkdirTemp("", "hgbench-confirmation-preview-")
		if err != nil {
			return "", presetFileError{artifactIO("mkdtemp", filepath.Join(os.TempDir(), "hgbench-confirmation-preview-XXXXXX"), err)}
		}
		return root, nil
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", checkpointFault("HTTP_CONFIRMATION_OUTPUT_EXISTS", "Use a new output directory with an existing parent", 4)
	}
	return dir, nil
}

func recordHTTPPlanFailure(root string, err error) error {
	fault := commandFault(err)
	var reason any = err.Error()
	if fault.Code != "INTERNAL_ERROR" {
		d := map[string]any{"code": fault.Code, "message": fault.Message}
		if len(fault.Details) > 0 {
			d["details"] = fault.Details
		}
		reason = orderedObjectJSON(d, "code message details")
	}
	record := orderedObjectJSON(map[string]any{"partialPreserved": true, "executed": false, "error": reason}, "partialPreserved executed error")
	return savePresetJSON(filepath.Join(root, "failure.json"), record)
}
