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
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Bind the installed source inventory, the registered executable and the exact
// version receipt. Running "version" is the only executor action in this step.
type httpSourceMember struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	SHA   string `json:"sha256"`
}

type sourceInventory struct {
	Files []httpSourceMember `json:"files"`
	SHA   string             `json:"sourceSha256"`
	paths []string
}

func httpSources(ctx context.Context, root string) (sourceInventory, error) {
	sourceRoot := filepath.Join(root, "components", "http-go")
	var sources []string
	err := filepath.WalkDir(sourceRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && (strings.HasSuffix(d.Name(), ".go") || d.Name() == "go.mod") {
			sources = append(sources, path)
			if len(sources) > 64 {
				return invalidConfig("HTTP_GO_SOURCE_BUDGET", "Too many Go source members")
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return sourceInventory{}, err
	}
	sortJSPaths(sources)
	sourceFiles := make([]httpSourceMember, 0, len(sources))
	canonical := make([]map[string]any, 0, len(sources))
	var total int64
	for _, name := range sources {
		sha, size, err := fileDigestContext(ctx, name)
		if err != nil {
			return sourceInventory{}, err
		}
		total += size
		if total > 8<<20 {
			return sourceInventory{}, invalidConfig("HTTP_GO_SOURCE_BUDGET", "Go source budget exceeded")
		}
		relative := filepath.ToSlash(strings.TrimPrefix(name, sourceRoot+string(os.PathSeparator)))
		// Registration uses path/bytes/sha256 wire order for each member.
		sourceFiles = append(sourceFiles, httpSourceMember{relative, size, sha})
		canonical = append(canonical, map[string]any{"path": relative, "bytes": size, "sha256": sha})
	}
	sourceSHA, err := valueDigest(canonical)
	return sourceInventory{sourceFiles, sourceSHA, sources}, err
}

func registerHTTPPlan(ctx context.Context, root, file string, profile *graphState) (*httpRegistration, error) {
	executor, err := readGraphState(profile.get("executor"))
	if err != nil {
		return nil, errProtocolCompatibility
	}
	binary, err := readGraphState(executor.get("binary"))
	if err != nil {
		return nil, errProtocolCompatibility
	}
	var spec map[string]any
	if json.Unmarshal(binary.wire(), &spec) != nil {
		return nil, errProtocolCompatibility
	}
	path, ok := spec["path"].(string)
	if !ok {
		return nil, errProtocolCompatibility
	}
	inventory, err := httpSources(ctx, root)
	if err != nil {
		return nil, err
	}
	if inventory.SHA != spec["sourceSha256"] {
		return nil, invalidConfig("HTTP_GO_SOURCE_IDENTITY", "Registered binary source digest differs from this package")
	}
	binaryPath, err := absoluteReal(filepath.Dir(file), path)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	inspected, err := probeHTTPBinary(ctx, binaryPath, spec)
	if err != nil {
		return nil, err
	}
	lock := filepath.Join(root, "release", "http-go-toolchain.json")
	toolSHA, _, err := fileDigestContext(ctx, lock)
	if err != nil {
		return nil, err
	}
	reg, err := jsJSON(struct {
		Version  int                `json:"schemaVersion"`
		Kind     string             `json:"kind"`
		Identity json.RawMessage    `json:"identity"`
		Files    []httpSourceMember `json:"sourceFiles"`
		SHA      string             `json:"toolchainLockSha256"`
	}{1, "http-go-executor-registration", inspected.Identity, inventory.Files, toolSHA})
	if err != nil {
		return nil, err
	}
	binary.set("path", binaryPath)
	executor.set("binary", binary.wire())
	profile.set("executor", executor.wire())
	return &httpRegistration{reg, append(inventory.paths, binaryPath, lock)}, nil
}

// An unregistered executable produces its pinned profile spec. During task
// preparation the existing spec instead binds the binary before version runs.
func probeHTTPBinary(ctx context.Context, binaryPath string, spec map[string]any) (*httpBinaryInspection, error) {
	info, err := os.Lstat(binaryPath)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	failed := func(message string) error {
		return &configProblem{Code: "INTERNAL_ERROR", Message: "Error: HTTP_GO: " + message, ExitCode: 6}
	}
	if spec == nil {
		if !info.Mode().IsRegular() || info.Size() > 32<<20 {
			return nil, invalidConfig("HTTP_GO_BINARY", "Binary must be a regular executable <=32 MiB")
		}
		if info.Mode().Perm()&0111 == 0 {
			return nil, &configProblem{Code: "INTERNAL_ERROR", Message: "Error: spawn " + binaryPath + " EACCES", ExitCode: 6}
		}
	} else if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 32<<20 || info.Mode().Perm()&0111 == 0 {
		return nil, failed("invalid executable file")
	}
	sha, _, err := fileDigestContext(ctx, binaryPath)
	if err != nil {
		return nil, err
	}
	if spec != nil && sha != spec["sha256"] {
		return nil, failed("registered binary SHA differs")
	}
	// A custom version provider may rely on JS process/error conventions.
	// Decide before invoking it so a compatibility reader never repeats a probe.
	build, err := buildinfo.ReadFile(binaryPath)
	if err != nil || build.Path != "github.com/apache/hugegraph-toolchain/hugegraph-benchmark/components/http-go/cmd/hgbench-http-go" {
		return nil, errProtocolCompatibility
	}
	for _, setting := range build.Settings {
		if setting.Key == "GOOS" && setting.Value != runtime.GOOS || setting.Key == "GOARCH" && setting.Value != runtime.GOARCH {
			// Let the configured runtime handle foreign executables and its
			// usual interpreter/architecture diagnostic.
			return nil, errProtocolCompatibility
		}
	}
	versionCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	raw, stderr, err := adapterOutput(versionCtx, binaryPath, []string{"version"}, 65536, syscall.SIGTERM)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("Error: Command failed: %s version\n%s", binaryPath, stderr)
	}
	var identity map[string]any
	if json.Unmarshal(raw, &identity) != nil {
		return nil, failed("invalid executor version response")
	}
	var binary json.RawMessage
	if spec == nil {
		// Contract http-go-profile pins the supported Go toolchain.
		binary, err = jsJSON(struct {
			Path      string `json:"path"`
			SHA       string `json:"sha256"`
			Source    any    `json:"sourceSha256"`
			GoVersion string `json:"goVersion"`
			GOOS      any    `json:"goos"`
			GOARCH    any    `json:"goarch"`
		}{binaryPath, sha, identity["sourceSha256"], "go1.27.3", identity["goos"], identity["goarch"]})
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(binary, &spec); err != nil {
			return nil, err
		}
		// The public inspector binds the same executable before and after the version process.
		after, _, err := fileDigestContext(ctx, binaryPath)
		if err != nil {
			return nil, err
		}
		if after != sha {
			return nil, failed("registered binary SHA differs")
		}
	}
	if problem := validateObservedGoBinary(identity, spec); problem != "" {
		return nil, failed(problem)
	}
	if identity["bytes"] != float64(info.Size()) {
		return nil, failed("binary size differs")
	}
	return &httpBinaryInspection{binary, raw, false, "Component identity only; no target request or calibration"}, nil
}

func verifyThroughputExecutor(ctx context.Context, raw json.RawMessage) error {
	var spec map[string]any
	if json.Unmarshal(raw, &spec) != nil {
		return errProtocolCompatibility
	}
	path, ok := spec["path"].(string)
	if !ok || !filepath.IsAbs(path) {
		return errProtocolCompatibility
	}
	path, err := realComponentPath(path)
	if err == nil {
		_, err = probeHTTPBinary(ctx, path, spec)
	}
	var problem *configProblem
	if err == nil || errors.Is(err, errProtocolCompatibility) || errors.As(err, &problem) || ctx.Err() != nil {
		return err
	}
	return &configProblem{Code: "INTERNAL_ERROR", Message: err.Error(), ExitCode: 6}
}

// Decline nonstandard paths or executables before version runs. Errors after
// the probe are terminal for this invocation.
func inspectHTTPBinary(ctx context.Context, file string) (*httpBinaryInspection, error) {
	abs, err := configAbs(file)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	path, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if filesystemCode(err) == "UNKNOWN" {
			return nil, errProtocolCompatibility
		}
		return nil, &os.PathError{Op: "realpath", Path: abs, Err: err}
	}
	data, err := probeHTTPBinary(ctx, path, nil)
	var problem *configProblem
	if err != nil && !errors.Is(err, errProtocolCompatibility) && !errors.As(err, &problem) {
		return nil, &configProblem{Code: "INTERNAL_ERROR", Message: err.Error(), ExitCode: 6}
	}
	return data, err
}

func httpRegisterCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	opts := a.optionValues()
	limits := map[string]json.RawMessage{}
	for _, key := range []string{"gomaxprocs", "cpuQuotaCores", "maxRssBytes", "maxPendingBytes"} {
		n, ok := optionNumber(opts[key])
		if !ok {
			return 0, false
		}
		limits[key], _ = jsJSON(n)
	}
	if opts["hostIdentityGate"] == true {
		limits["hostIdentityGate"] = json.RawMessage("true")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	input, err := inspectConfig(dist, contracts, a.Args[0].(string), true)
	var binary *httpBinaryInspection
	if err == nil {
		binary, err = inspectHTTPBinary(ctx, opts["binary"].(string))
	}
	if err != nil {
		if errors.Is(err, errProtocolCompatibility) {
			return 0, false
		}
		_, problem := completeHTTPPreparation(ctx, dist, prepareProblem(err), false)
		return commandOutcome(problem), true
	}
	req := httpUpgrade{input.Profile, binary.Binary, limits, opts["out"].(string)}
	if ctx.Err() != nil {
		return commandError("INTERNAL_ERROR", "HTTP registration interrupted before publication", 6), true
	}
	r := upgradeHTTPProfile(contracts, req)
	if r.File != nil {
		return commandError("INTERNAL_ERROR", loaderFileDiagnostic(r.File), 6), true
	}
	if !r.Handled {
		// Only complete source-schema validation/publication. The binary
		// has already been inspected and must not be executed again.
		data, err := httpRunComponent(ctx, dist, "--finish-registration", req)
		if err != nil {
			return commandOutcome(err), true
		}
		return output("http.engine.register", data, pretty), true
	}
	return output("http.engine.register", r.Data, pretty), true
}
