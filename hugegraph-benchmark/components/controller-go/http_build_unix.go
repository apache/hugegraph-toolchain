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
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Share inventory and identity checks with engine registration. Keep the
// compiler's home, cache, telemetry and temporary files off the caller's HOME.
type goCompiler struct {
	path, root, out, config, telemetry string
	version, actual, stage             string
	env, flags                         []string
	inventory                          sourceInventory
	identity                           json.RawMessage
}

var toolchainVersion = regexp.MustCompile(`^go version (go[0-9.]+) (linux|darwin)/(amd64|arm64)$`)

func (b *goCompiler) invoke(ctx context.Context, cwd string, args []string, ms, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	plan := processPlan{Command: append([]string{b.path}, args...), Cwd: cwd, Environment: b.env, TimeoutMs: ms, TerminateGraceMs: 5000, MaxLogBytes: limit}
	body, err := jsJSON(plan)
	if err != nil {
		return nil, err
	}
	result, err := guardedComponent(ctx, "__capture-component", cwd, body)
	if err != nil {
		return nil, err
	}
	if f := result.Error; f != nil {
		if f.Code == "COMPONENT_FAILED" || f.Code == "TASK_TIMEOUT" {
			return nil, fmt.Errorf("Command failed: %s %s\n%s", b.path, strings.Join(args, " "), result.Diagnostic)
		}
		return nil, errors.New(f.Message)
	}
	return result.Captured, ctx.Err()
}

func (b *goCompiler) compile(ctx context.Context) error {
	cache, tmp := filepath.Join(b.out, "cache"), filepath.Join(b.out, "tmp")
	for _, d := range []string{cache, tmp} {
		if err := os.Mkdir(d, 0700); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(b.telemetry, 0700); err != nil {
		return err
	}
	if err := publishWorkflowBytes(ctx, filepath.Join(b.telemetry, "mode"), []byte("off\n")); err != nil {
		return err
	}
	b.env = []string{
		"PATH=" + filepath.Dir(b.path) + ":/usr/bin:/bin", "HOME=" + b.out, "XDG_CONFIG_HOME=" + b.config,
		"GOENV=off", "LANG=C", "LC_ALL=C", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off",
		"CGO_ENABLED=0", "GOMAXPROCS=2", "GOCACHE=" + cache, "GOTMPDIR=" + tmp,
	}
	b.stage = "toolchain-version"
	source := filepath.Join(b.root, "components/http-go")
	raw, err := b.invoke(ctx, source, []string{"version"}, 10000, 65536)
	if err != nil {
		return err
	}
	b.actual = strings.TrimSpace(string(raw))
	version := toolchainVersion.FindStringSubmatch(b.actual)
	if version == nil || version[1] != b.version {
		return errors.New("Build requires the explicitly installed pinned Go toolchain; no automatic download")
	}
	b.stage = "compile"
	if _, err = b.invoke(ctx, source, b.flags, 300000, 1<<20); err != nil {
		return err
	}
	after, err := httpSources(ctx, b.root)
	if err != nil {
		return err
	}
	if after.SHA != b.inventory.SHA {
		return errors.New("Sources changed during build")
	}
	b.stage = "identity"
	binary := filepath.Join(b.out, "hgbench-http-go")
	sum, _, err := fileDigestContext(ctx, binary)
	if err != nil {
		return err
	}
	spec := map[string]any{"path": binary, "sha256": sum, "sourceSha256": b.inventory.SHA, "goVersion": version[1], "goos": version[2], "goarch": version[3]}
	probe, err := probeHTTPBinary(ctx, binary, spec)
	if errors.Is(err, errProtocolCompatibility) {
		return errors.New("Unexpected Go executor binary")
	}
	if err != nil {
		return err
	}
	b.identity = probe.Identity
	names, err := os.ReadDir(b.telemetry)
	if err != nil {
		return err
	}
	if len(names) != 1 || names[0].Name() != "mode" {
		return errors.New("Go telemetry wrote unexpected data despite off mode")
	}
	b.stage = "completed"
	return nil
}

func buildHTTPExecutor(ctx context.Context, root, goPath, out string) (json.RawMessage, error) {
	program, err := filepath.EvalSymlinks(goPath)
	if err != nil {
		return nil, err
	}
	sources, err := httpSources(ctx, root)
	if err != nil {
		return nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(out))
	if err != nil {
		return nil, err
	}
	source, err := filepath.EvalSymlinks(filepath.Join(root, "components/http-go"))
	if err != nil {
		return nil, err
	}
	resolved := filepath.Join(parent, filepath.Base(out))
	if resolved == source || strings.HasPrefix(resolved, source+string(os.PathSeparator)) {
		return nil, errors.New("Build output must be outside the Go source directory")
	}
	lockFile := filepath.Join(root, "release/http-go-toolchain.json")
	raw, err := configFile(lockFile, 1<<20)
	if err != nil {
		return nil, err
	}
	var lock struct{ Version string }
	if json.Unmarshal(raw, &lock) != nil || lock.Version == "" {
		return nil, errors.New("Invalid Go toolchain lock")
	}
	lockSHA, _, err := fileDigestContext(ctx, lockFile)
	if err != nil {
		return nil, err
	}
	compilerSHA, _, err := fileDigestContext(ctx, program)
	if err != nil {
		return nil, err
	}
	if err = os.Mkdir(out, 0700); err != nil {
		return nil, err
	}
	owned, err := os.Lstat(out)
	if err != nil {
		return nil, err
	}
	config := filepath.Join(out, "config")
	if runtime.GOOS == "darwin" {
		config = filepath.Join(out, "Library", "Application Support")
	}
	binary := filepath.Join(out, "hgbench-http-go")
	b := goCompiler{path: program, root: root, out: out, config: config, telemetry: filepath.Join(config, "go", "telemetry"),
		version: lock.Version, stage: "environment", inventory: sources,
		flags: []string{"build", "-trimpath", "-buildvcs=false", "-ldflags=-X=main.sourceSHA256=" + sources.SHA, "-o", binary, "./cmd/hgbench-http-go"}}
	start := time.Now()
	problem := b.compile(ctx)
	if current, e := os.Lstat(out); e != nil || !current.IsDir() || !os.SameFile(owned, current) {
		return nil, errors.New("Build directory changed")
	}
	for _, d := range []string{filepath.Join(out, "cache"), filepath.Join(out, "tmp"), config} {
		if err = os.RemoveAll(d); err != nil {
			problem = errors.Join(problem, err)
		}
	}
	var version, failure any
	if b.actual != "" {
		version = b.actual
	}
	if problem == nil {
		if after, _, e := fileDigestContext(ctx, program); e != nil || after != compilerSHA {
			problem = errors.New("Go toolchain changed during build")
		}
		if after, _, e := fileDigestContext(ctx, lockFile); e != nil || after != lockSHA {
			problem = errors.New("Go toolchain lock changed during build")
		}
		if problem != nil {
			b.stage = "identity"
		}
	}
	if problem != nil {
		failure = limitedMessage(problem.Error(), 2000)
	}
	tool := orderedObjectJSON(map[string]any{"path": program, "sha256": compilerSHA, "version": version, "lockSha256": lockSHA}, "path sha256 version lockSha256")
	receipt := orderedObjectJSON(map[string]any{
		"schemaVersion": 1, "kind": "http-go-build", "sources": sources, "toolchain": tool, "flags": b.flags, "stage": b.stage,
		"telemetryMode": "off", "identity": b.identity, "error": failure, "elapsedMs": time.Since(start).Milliseconds(), "performanceAccepted": false,
	}, "schemaVersion kind sources toolchain flags stage telemetryMode identity error elapsedMs performanceAccepted")
	dest := filepath.Join(out, "build.json")
	if _, err = publishHTTPReceipt(context.Background(), dest, receipt); err != nil {
		return nil, err
	}
	if problem != nil {
		return nil, problem
	}
	return orderedObjectJSON(map[string]any{"directory": out, "binary": binary, "identity": b.identity, "buildReceipt": dest, "performanceAccepted": false},
		"directory binary identity buildReceipt performanceAccepted"), nil
}
