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
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// The caller reserves a new directory and supplies validated v1 documents.
// Retain their wire bytes, including object order, JS numbers and UTF-16 escapes.
func writeSnapshotJSON(path string, raw json.RawMessage) error {
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, raw, "", "  "); err != nil {
		return err
	}
	formatted.WriteByte('\n')
	temp, err := writeSyncedTemp(filepath.Dir(path), &formatted)
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	return os.Rename(temp, path)
}

func copySuiteFile(ctx context.Context, source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, cancellableFileReader{ctx, in})
	closed := out.Close()
	if err != nil {
		return err
	}
	return closed
}

// Field order matches the v1 task file writer. Other programs may register the
// bytes of an exported plan as tracked input, in addition to its logical digest.
type taskPlanDocument struct {
	SchemaVersion int      `json:"schemaVersion"`
	Kind          string   `json:"kind"`
	Name          string   `json:"name"`
	Command       []string `json:"command"`
	Cwd           string   `json:"cwd"`
	TrackedFiles  []string `json:"trackedFiles"`
	Effect        string   `json:"effect"`
	TimeoutMs     int      `json:"timeoutMs"`
	GraceMs       int      `json:"terminateGraceMs"`
	LogBytes      int      `json:"maxLogBytes"`
}
type httpSnapshot struct {
	Profile, TargetEvidence, Registration, Task json.RawMessage
	SuiteDir                                    string
	SuiteFiles                                  []string
	InPlace                                     bool
}

func writeHTTPSnapshot(dir string, input io.Reader, output io.Writer) error {
	var spec httpSnapshot
	if err := json.NewDecoder(input).Decode(&spec); err != nil {
		return err
	}
	frozen, err := spec.freeze(context.Background(), dir, nil)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(output)
	enc.SetEscapeHTML(false)
	return enc.Encode(frozen)
}

func (spec httpSnapshot) freeze(ctx context.Context, dir string, expected map[string]string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spec.SuiteFiles != nil {
		benchmark := filepath.Join(dir, "benchmark")
		if err := os.Mkdir(benchmark, 0700); err != nil {
			return nil, err
		}
		for _, name := range spec.SuiteFiles {
			if !filepath.IsLocal(name) {
				return nil, fmt.Errorf("invalid benchmark asset path %q", name)
			}
			if err := copySuiteFile(ctx, filepath.Join(spec.SuiteDir, name), filepath.Join(benchmark, name)); err != nil {
				return nil, err
			}
		}
	}
	if err := writeSnapshotJSON(filepath.Join(dir, "profile.json"), spec.Profile); err != nil {
		return nil, err
	}
	if err := writeSnapshotJSON(filepath.Join(dir, "target-evidence.json"), spec.TargetEvidence); err != nil {
		return nil, err
	}
	if len(spec.Registration) > 0 {
		if err := writeSnapshotJSON(filepath.Join(dir, "executor.json"), spec.Registration); err != nil {
			return nil, err
		}
	}
	frozen, err := freezeHTTPSnapshot(ctx, spec.Task, dir)
	if err != nil {
		return nil, err
	}
	if frozen != nil && len(expected) > 0 {
		var result struct {
			Files []struct{ Path, SHA256 string }
		}
		if err := json.Unmarshal(frozen, &result); err != nil {
			return nil, err
		}
		for _, f := range result.Files {
			if want, ok := expected[f.Path]; ok {
				if f.SHA256 != want {
					return nil, invalidConfig("HTTP_SNAPSHOT_CHANGED", "Input changed during snapshot preparation: "+f.Path)
				}
				delete(expected, f.Path)
			}
		}
		if len(expected) != 0 {
			return nil, invalidConfig("HTTP_SNAPSHOT_CHANGED", "Frozen task does not cover the original snapshot inputs")
		}
	}
	// A null response only requests the existing v1 plan freezer. All assets
	// in this directory already belong to this attempt and must not be replayed.
	if frozen != nil && !spec.InPlace {
		if err = writeSnapshotJSON(filepath.Join(dir, "task.source.json"), spec.Task); err != nil {
			return nil, err
		}
		if err = writeSnapshotJSON(filepath.Join(dir, "task.json"), frozen); err != nil {
			return nil, err
		}
		const readme = "One execution per plan. Use hgbench task run/status/cancel. Never remove output/ to replay.\n"
		if err = os.WriteFile(filepath.Join(dir, "README.txt"), []byte(readme), 0600); err != nil {
			return nil, err
		}
	}
	return frozen, nil
}
