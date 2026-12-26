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
	"slices"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
)

type presetFile struct {
	Path   string `json:"path"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Both publication and verification hash the same raw bytes. Directory entries
// are consumed in batches so the entry cap also bounds the traversal itself.
func presetInventory(ctx context.Context, root string) ([]presetFile, error) {
	return inventoryPlanFiles(ctx, root, 64<<20, false)
}

func capacityInventory(ctx context.Context, root string, cap int64) ([]presetFile, error) {
	return inventoryPlanFiles(ctx, root, cap, true)
}

func inventoryPlanFiles(ctx context.Context, root string, cap int64, capacity bool) ([]presetFile, error) {
	maxDepth, maxEntries := 12, 1000
	depthFault := checkpointFault("HTTP_PRESET_PLAN_BUDGET", "Preset plan directory depth exceeds twelve", 2)
	entryFault := checkpointFault("HTTP_PRESET_PLAN_BUDGET", "Preset plan exceeds 1000 file/directory entries", 2)
	if capacity {
		maxDepth, maxEntries = 16, 20000
		depthFault = checkpointFault("HTTP_CAPACITY_PLAN_BUDGET", "Capacity plan exceeds sixteen directory levels", 3)
		entryFault = checkpointFault("HTTP_CAPACITY_PLAN_BUDGET", "Capacity plan exceeds 20000 entries", 3)
	}
	files := []presetFile{}
	entries := 0
	var total int64
	var walk func(string, int) error
	walk = func(relative string, depth int) error {
		if depth > maxDepth {
			return depthFault
		}
		dir, err := os.OpenFile(filepath.Join(root, relative), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			return errProtocolCompatibility
		}
		defer dir.Close()
		for {
			names, err := dir.Readdirnames(32)
			if err != nil && err != io.EOF {
				return errProtocolCompatibility
			}
			for _, name := range names {
				if err := ctx.Err(); err != nil {
					return err
				}
				entries++
				if entries > maxEntries {
					return entryFault
				}
				if !utf8.ValidString(name) {
					return errProtocolCompatibility
				}
				rel := filepath.Join(relative, name)
				path := filepath.Join(root, rel)
				info, err := os.Lstat(path)
				if err != nil {
					return errProtocolCompatibility
				}
				if info.IsDir() {
					if err := walk(rel, depth+1); err != nil {
						return err
					}
					continue
				}
				if !info.Mode().IsRegular() {
					if capacity {
						f := checkpointFault("HTTP_CAPACITY_PLAN_CHANGED", "Plan contains a nonregular file", 3)
						f.Details, _ = jsJSON(map[string]string{"path": rel})
						return f
					}
					return checkpointFault("HTTP_PRESET_LOCK", "Preset plans contain regular files only", 2)
				}
				total += info.Size()
				if total > cap || info.Size() > 8<<20 {
					if capacity {
						f := checkpointFault("HTTP_CAPACITY_PLAN_BUDGET", "Capacity plan exceeds its byte cap", 3)
						f.Details = orderedObjectJSON(map[string]any{"cap": cap, "total": total, "path": rel}, "cap total path")
						return f
					}
					return checkpointFault("HTTP_PRESET_PLAN_BUDGET", "Preset plan exceeds its file/byte budget", 2)
				}
				raw, sum, err := presetInput(path)
				if err != nil {
					if capacity {
						return capacityReadError(err)
					}
					return err
				}
				files = append(files, presetFile{rel, len(raw), sum})
			}
			if err == io.EOF {
				return nil
			}
		}
	}
	if err := walk("", 0); err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b presetFile) int {
		return slices.Compare(utf16.Encode([]rune(a.Path)), utf16.Encode([]rune(b.Path)))
	})
	return files, nil
}

func presetInventorySDK() int {
	in := json.NewDecoder(os.Stdin)
	var root string
	if in.Decode(&root) != nil || !filepath.IsAbs(root) {
		return commandError("INTERNAL_ERROR", "Invalid preset directory", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	files, err := presetInventory(ctx, root)
	if errors.Is(err, errProtocolCompatibility) {
		return output("http.preset.inventory", nil, false)
	}
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.preset.inventory", files, false)
}

// The preset and capacity readers use the same bounded descriptor checks. Keep
// their public diagnostics distinct when a file changes during a read.
func capacityReadError(err error) error {
	var f *workflowFault
	if !errors.As(err, &f) {
		return err
	}
	switch f.Code {
	case "HTTP_PRESET_INPUT_TYPE":
		return &workflowFault{Code: "HTTP_CAPACITY_INPUT_TYPE", Message: "Use a bounded regular file", ExitCode: 3, Details: f.Details}
	case "HTTP_PRESET_INPUT_CHANGED":
		return &workflowFault{Code: "HTTP_CAPACITY_INPUT_CHANGED", Message: f.Message, ExitCode: 3, Details: f.Details}
	}
	return err
}

func capacityInventorySDK() int {
	in := json.NewDecoder(os.Stdin)
	var req struct {
		Root string
		Cap  int64
	}
	if in.Decode(&req) != nil || !filepath.IsAbs(req.Root) {
		return commandError("INTERNAL_ERROR", "Invalid capacity inventory request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	files, err := capacityInventory(ctx, req.Root, req.Cap)
	if errors.Is(err, errProtocolCompatibility) {
		return output("http.capacity.inventory", nil, false)
	}
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.capacity.inventory", files, false)
}
