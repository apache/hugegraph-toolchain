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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func realComponentPath(path string) (string, error) {
	if strings.ContainsRune(path, 0) {
		return "", errProtocolCompatibility
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		f := artifactIO("realpath", path, err)
		if f.Code == "UNKNOWN" {
			return "", errProtocolCompatibility
		}
		return "", presetFileError{f}
	}
	return real, nil
}

func resolveFixtureComponent(ctx context.Context, candidate string) (fixtureComponent, error) {
	var c fixtureComponent
	path, err := realComponentPath(candidate)
	if err != nil {
		return c, err
	}
	raw, err := configFile(path, 8<<20)
	if err != nil {
		return c, err
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || !validFixtureManifest(obj) || json.Unmarshal(raw, &c.Manifest) != nil {
		return c, errProtocolCompatibility
	}
	c.Path = path
	dir := filepath.Dir(path)
	name := c.Manifest.Command[0]
	if strings.ContainsRune(name, 0) {
		return c, errProtocolCompatibility
	}
	program, err := resolveProgram(dir, name)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) && name != "$NODE" {
			return c, checkpointFault("COMPONENT_UNAVAILABLE", "Executable not found: "+name, 3)
		}
		return c, errProtocolCompatibility
	}
	c.Command = []string{program}
	for _, arg := range c.Manifest.Command[1:] {
		if strings.ContainsRune(arg, 0) {
			return c, errProtocolCompatibility
		}
		if strings.HasPrefix(arg, "./") {
			arg = filepath.Join(dir, arg)
		}
		c.Command = append(c.Command, arg)
	}
	seen := map[string]bool{path: true, program: true}
	for _, file := range c.Manifest.Tracked {
		real, err := realComponentPath(fromDir(dir, file))
		if err != nil {
			return c, err
		}
		seen[real] = true
	}
	paths := make([]string, 0, len(seen))
	for file := range seen {
		paths = append(paths, file)
	}
	sortJSPaths(paths)
	sum := sha256.Sum256(raw)
	manifestDigest := hex.EncodeToString(sum[:])
	for _, file := range paths {
		digest := manifestDigest
		if file != path {
			digest, _, err = fileDigestContext(ctx, file)
			if err != nil {
				if ctx.Err() != nil {
					return c, ctx.Err()
				}
				var e *os.PathError
				if errors.As(err, &e) && e.Op == "open" && filesystemCode(e.Err) != "UNKNOWN" {
					return c, presetFileError{artifactIO(e.Op, file, e.Err)}
				}
				return c, errProtocolCompatibility
			}
		}
		c.Files = append(c.Files, controllerFile{file, digest})
	}
	return c, nil
}

func fixtureComponentSDK() int {
	in := json.NewDecoder(os.Stdin)
	var req struct{ Path string }
	if in.Decode(&req) != nil || !filepath.IsAbs(req.Path) {
		return commandError("INTERNAL_ERROR", "Invalid component resolution request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	c, err := resolveFixtureComponent(ctx, req.Path)
	var file presetFileError
	switch {
	case errors.Is(err, errProtocolCompatibility):
		return output("components.resolve", map[string]bool{"compatibility": true}, false)
	case errors.As(err, &file):
		return output("components.resolve", map[string]any{"file": file.fault}, false)
	case err != nil:
		return commandOutcome(err)
	default:
		return output("components.resolve", map[string]any{"component": c}, false)
	}
}

func nativeFixtureDocument(ctx context.Context, path json.RawMessage) (json.RawMessage, error) {
	var selected string
	if unpairedJSONSurrogate(path) || json.Unmarshal(path, &selected) != nil || !filepath.IsAbs(selected) {
		return nil, errProtocolCompatibility
	}
	c, err := resolveFixtureComponent(ctx, selected)
	if err != nil {
		return nil, err
	}
	return jsJSON(c)
}
