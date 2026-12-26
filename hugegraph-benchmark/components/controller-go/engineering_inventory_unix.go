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
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Keep the aggregate evidence budget and the independent current A/A
// rebuild budget separate. Both count the two output locks themselves.
func engineeringInventory(ctx context.Context, root string, limit int64, currentAA bool) (gateInventory, error) {
	result := gateInventory{files: []presetFile{}}
	prefix, depth := "ENGINEERING_OUTPUT_", 20
	if currentAA {
		prefix, depth = "CURRENT_AA_OUTPUT_", 24
	}
	members := 0
	buf := make([]byte, 64<<10)
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if path == root {
			if !d.IsDir() {
				return evIssue(prefix + "TYPE")
			}
			return nil
		}
		members++
		if currentAA && members > 32768 {
			return evIssue(prefix + "MEMBERS")
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if strings.Count(name, "/") >= depth {
				return evIssue(prefix + "DEPTH")
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if currentAA && !info.Mode().IsRegular() {
			return evIssue(prefix + "TYPE")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return evIssue(prefix + "SYMLINK")
		}
		if !info.Mode().IsRegular() || (!currentAA && len(result.files) >= 20000) || info.Size() > limit-result.bytes {
			return evIssue(prefix + "BYTES")
		}
		sha, err := confirmationFileHash(ctx, path, info.Size(), buf)
		if err != nil {
			return evIssue(prefix + "CHANGED")
		}
		result.files = append(result.files, presetFile{name, int(info.Size()), sha})
		result.bytes += info.Size()
		return nil
	})
	if err == nil {
		slices.SortFunc(result.files, func(a, b presetFile) int { return compareProtocolNames(a.Path, b.Path) })
	}
	return result, err
}
func engineeringEncode(v any) ([]byte, error) {
	// Key order is part of the portable v1 index. This also covers nested
	// typed records and raw messages copied from the original evidence.
	data, err := jsJSON(v)
	if err != nil {
		return nil, err
	}
	obj := evDecode(data)
	if obj == nil {
		return nil, evIssue("ENGINEERING_OUTPUT_VALUE")
	}
	return jsJSONLine(obj, true)
}
