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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type generatorCall struct {
	Action, File, Out, Node string
	DryRun                  bool
}

// The registered contract validates the full request. Keep its ordered wire
// document in the plan; this view contains only fields used by the controller.
type generatorConfig struct {
	Name, Purpose string
	Binary        struct{ Goos, Path string }
	Runtime       struct{ HostPython, NodeRoot, Docker string }
	Timing        struct{ WarmupMs, DurationMs, RequestTimeoutMs, DrainMs int }
	Budget        struct {
		WallMs, CleanupReserveMs int
		MinFreeBytes             int64
		Mode                     string
	}
}

func (c generatorCall) fact(ctx context.Context, dist, step, path string, input []byte, dst any) error {
	var msg json.RawMessage
	err := nodeProgramValue(ctx, c.Node, "generator", []string{filepath.Join(dist, "http-generator.js"), step, path}, bytes.NewReader(input), &msg)
	if err != nil {
		return err
	}
	return decodeComponentFact(msg, dst)
}

func (r generatorConfig) check() error {
	unsafe := r.Binary.Goos != "linux" || !strings.HasPrefix(r.Binary.Path, "/")
	for _, root := range []string{"/source", "/node", "/evidence", "/study", "/proc", "/sys", "/dev", "/tmp"} {
		if r.Binary.Path == root || strings.HasPrefix(r.Binary.Path, root+"/") {
			unsafe = true
			break
		}
	}
	if unsafe {
		return checkpointFault("GENERATOR_BINARY", "Use an absolute registered Linux binary outside container mount roots", 2)
	}
	t, b := r.Timing, r.Budget
	if r.Purpose == "engineering-calibration" && (t.WarmupMs != 30000 || t.DurationMs != 60000 || t.RequestTimeoutMs != 5000 || t.DrainMs != 5000 || b.CleanupReserveMs != 100000 || b.MinFreeBytes < 80<<30) {
		return checkpointFault("GENERATOR_ENGINEERING_POLICY", "Engineering calibration requires frozen 30s/60s windows, request/drain 5s, cleanup 100s and disk floor 80GiB", 2)
	}
	if b.WallMs <= b.CleanupReserveMs {
		return checkpointFault("GENERATOR_BUDGET", "Deadline must exceed cleanup reserve", 2)
	}
	return nil
}

type generatorRuntimeFile struct {
	Role  string `json:"role"`
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	SHA   string `json:"sha256"`
}

func (r generatorConfig) runtimeFiles(ctx context.Context) ([]generatorRuntimeFile, error) {
	files := []generatorRuntimeFile{
		{Role: "node", Path: filepath.Join(r.Runtime.NodeRoot, "bin", "node")},
		{Role: "hostPython", Path: r.Runtime.HostPython},
		{Role: "docker", Path: r.Runtime.Docker},
	}
	for i := range files {
		f := &files[i]
		path, err := filepath.EvalSymlinks(f.Path)
		if err != nil {
			return nil, errProtocolCompatibility
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, errProtocolCompatibility
		}
		if !info.Mode().IsRegular() || info.Size() > 256<<20 {
			return nil, checkpointFault("GENERATOR_RUNTIME_FILE", "Runtime executable must be a regular file <=256MiB", 2)
		}
		f.Path, f.Bytes = path, info.Size()
		f.SHA, _, err = fileDigestContext(ctx, path)
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

type generatorArm struct {
	ID     string `json:"id"`
	Block  int    `json:"block"`
	CPUs   int    `json:"cpus"`
	Memory int64  `json:"memoryBytes"`
	Procs  int    `json:"gomaxprocs"`
}

func generatorArms() []generatorArm {
	arms := make([]generatorArm, 4)
	for i, cpus := range []int{4, 6, 6, 4} {
		arms[i] = generatorArm{fmt.Sprintf("a%d", i+1), i/2 + 1, cpus, 3 << 30, 4}
	}
	return arms
}

func (c generatorCall) plan(ctx context.Context, dist string, contracts map[string]json.RawMessage) (json.RawMessage, error) {
	raw, err := configFile(c.File, 65536)
	if err == nil {
		raw, err = normalizeConfig(contracts, "http-generator-calibration-request", raw)
	}
	if errors.Is(err, errProtocolCompatibility) {
		err = c.fact(ctx, dist, "--read-request", c.File, nil, &raw)
	}
	if err != nil {
		return nil, err
	}
	var r generatorConfig
	if err = json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if err = r.check(); err != nil {
		return nil, err
	}
	dir, err := configAbs(c.Out)
	if err != nil {
		return nil, err
	}
	fixed := 88 * (r.Timing.WarmupMs + r.Timing.DurationMs)
	arrivals := 88 * ((80*r.Timing.DurationMs + 999) / 1000)
	result := newGraphState()
	result.set("directory", dir)
	result.set("environmentKind", "http-generator-calibration")
	result.set("request", raw)
	result.set("fixedWindowMs", fixed)
	result.set("arms", 4)
	result.set("units", 88)
	result.set("plannedMeasurementArrivals", arrivals)
	result.set("executed", false)
	result.set("performanceAccepted", false)
	result.set("written", !c.DryRun)
	if c.DryRun {
		return result.wire(), nil
	}
	leaf := strings.TrimRight(c.Out, "/")
	if leaf == "" {
		return nil, errProtocolCompatibility
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return nil, errProtocolCompatibility
	}
	if filepath.Join(parent, filepath.Base(leaf)) != dir {
		return nil, checkpointFault("GENERATOR_OUTPUT", "Use a canonical new output path", 2)
	}
	runtimeFiles, err := r.runtimeFiles(ctx)
	if err != nil {
		return nil, err
	}
	suite, err := configSuite(dist)
	if err != nil {
		return nil, err
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return nil, presetFileError{artifactIO("mkdir", dir, err)}
	}
	// Preserve a partially written attempt on failure. External SDK adapters
	// retain their explicit scientific component contract.
	var files generatorInventories
	if nativeComponentEnabled(c.Node) {
		files, err = prepareGeneratorAssets(ctx, dist, dir, suite)
	} else {
		err = c.fact(ctx, dist, "--assets", dir, nil, &files)
	}
	if err != nil {
		return nil, err
	}
	if len(files.SourceInventory) == 0 || len(files.AssetsInventory) == 0 {
		return nil, errors.New("Missing generator file inventory")
	}
	root := filepath.Dir(dist)
	arms := generatorArms()
	plan := orderedObjectJSON(map[string]any{
		"schemaVersion": 1, "kind": "http-generator-calibration-plan", "environmentKind": "http-generator-calibration",
		"request": raw, "sourceRoot": root, "runtimeFiles": runtimeFiles,
		"user":            orderedObjectJSON(map[string]any{"uid": os.Getuid(), "gid": os.Getgid()}, "uid gid"),
		"sourceInventory": files.SourceInventory, "assetsInventory": files.AssetsInventory,
		"suite": orderedObjectJSON(map[string]any{"suiteId": suite.ID, "version": suite.Version, "bundleSha256": suite.SHA}, "suiteId version bundleSha256"),
		"arms":  arms, "cases": suite.Cases, "encodings": []string{"identity", "gzip"}, "ratePerSecond": 80, "maxInFlight": 64,
		"provider": map[string]any{"cpus": 1, "memoryBytes": 512 << 20}, "fixedWindowMs": fixed, "plannedMeasurementArrivals": arrivals, "performanceAccepted": false,
	}, "schemaVersion kind environmentKind request sourceRoot runtimeFiles user sourceInventory assetsInventory suite arms cases encodings ratePerSecond maxInFlight provider fixedWindowMs plannedMeasurementArrivals performanceAccepted")
	planPath, lockPath, worker := filepath.Join(dir, "plan.json"), filepath.Join(dir, "plan.lock.json"), filepath.Join(root, "components", "http", "generator-workflow.py")
	if err = writeSnapshotJSON(planPath, runtimeWireValue(plan)); err != nil {
		return nil, err
	}
	digest, _, err := fileDigestContext(ctx, planPath)
	if err != nil {
		return nil, err
	}
	lock := orderedObjectJSON(map[string]any{"schemaVersion": 1, "planSha256": digest}, "schemaVersion planSha256")
	if err = writeSnapshotJSON(lockPath, lock); err != nil {
		return nil, err
	}
	timeout := r.Budget.WallMs
	if r.Budget.Mode == "per-arm" {
		timeout *= len(arms)
	}
	task := taskPlanDocument{1, "component-task", r.Name, []string{r.Runtime.HostPython, "-B", worker, "--plan", dir}, dir, []string{planPath, lockPath, worker}, "filesystem", timeout, 30000, 1048576}
	err = publishWorkflowTask(ctx, dir, task, result)
	if errors.Is(err, errProtocolCompatibility) {
		var frozen json.RawMessage
		if err = c.fact(ctx, dist, "--task", filepath.Join(dir, "task.source.json"), nil, &frozen); err != nil {
			return nil, err
		}
		taskPath := filepath.Join(dir, "task.json")
		if err = writeSnapshotJSON(taskPath, frozen); err != nil {
			return nil, err
		}
		var header struct{ Digest string }
		if err = json.Unmarshal(frozen, &header); err != nil {
			return nil, err
		}
		result.set("taskPlan", taskPath)
		result.set("taskPlanDigest", header.Digest)
	} else if err != nil {
		return nil, err
	}
	err = writePresetBytes(filepath.Join(dir, "README.txt"), []byte("Fixed provider calibration, no HugeGraph. One execution per plan; cancellation/deadline preserve unfinished cells. No replacements.\n"))
	return result.wire(), err
}

func (c generatorCall) run(ctx context.Context, dist string, contracts map[string]json.RawMessage) (json.RawMessage, error) {
	if c.Node == "" {
		c.Node = os.Getenv("HGBENCH_NODE")
	}
	if c.Node == "" {
		c.Node = "node"
	}
	if c.Action == "plan" {
		return c.plan(ctx, dist, contracts)
	}
	if c.Action != "verify" && c.Action != "report" {
		return nil, errors.New("Invalid generator action")
	}
	dir, err := configAbs(c.File)
	if err != nil {
		return nil, err
	}
	args := []string{filepath.Join(filepath.Dir(dist), "components", "http", "generator-evidence.mjs"), c.Action, "--plan", dir}
	if c.Out != "" {
		out, err := configAbs(c.Out)
		if err != nil {
			return nil, err
		}
		args = append(args, "--out", out)
	}
	deadline, stop := context.WithTimeout(ctx, 300*time.Second)
	defer stop()
	if nativeComponentEnabled(c.Node) {
		result, err := c.verifyOrReport(deadline, dist, dir, contracts)
		if err != nil {
			diagnostic, _ := jsJSONLine(evRecord("kind message", "http-component-error", err.Error()), false)
			return nil, &workflowFault{Code: "GENERATOR_EVIDENCE", Message: "Generator evidence verification failed", ExitCode: 6, Details: evRecord("diagnostic", diagnosticPrefix(diagnostic, 2048))}
		}
		return runtimeWireValue(result), nil
	}
	stdout, stderr, err := adapterOutput(deadline, c.Node, args, 2<<20, syscall.SIGTERM)
	raw := bytes.TrimSpace(stdout)
	if err == nil && json.Valid(raw) {
		return runtimeWireValue(raw), nil
	}
	details, _ := jsJSON(map[string]json.RawMessage{"diagnostic": diagnosticPrefix(stderr, 2048)})
	if err == nil {
		// JSON.parse reports the syntax error even when the process itself succeeded.
		var parsed json.RawMessage
		if err = c.fact(ctx, dist, "--invalid-result", "", stdout, &parsed); err != nil {
			return nil, err
		}
		details = parsed
	}
	return nil, &workflowFault{Code: "GENERATOR_EVIDENCE", Message: "Generator evidence verification failed", ExitCode: 6, Details: details}
}

func generatorSDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var r generatorCall
	if in.Decode(&r) != nil {
		return commandError("INTERNAL_ERROR", "Invalid generator request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	raw, err := r.run(ctx, dist, installedConfigContracts(dist))
	return componentFactSDKResult("http.generator."+r.Action, raw, err)
}
func generatorCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	opts := a.optionValues()
	out, _ := opts["out"].(string)
	c := generatorCall{Action: strings.TrimPrefix(a.Path, "http generator "), File: a.Args[0].(string), Out: out, DryRun: opts["dryRun"] == true}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	data, err := c.run(ctx, dist, contracts)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandOutcome(err), true
	}
	next := []any{}
	if c.Action == "plan" && !c.DryRun {
		var receipt struct{ Directory, TaskPlan string }
		if err = json.Unmarshal(data, &receipt); err != nil {
			return commandOutcome(err), true
		}
		next = []any{nextCommand{"read", []string{"hgbench", "http", "generator", "verify", receipt.Directory}}, nextCommand{"execute", []string{"hgbench", "task", "run", "--plan", receipt.TaskPlan, "--detach"}}}
	}
	return outputNext("http.generator."+c.Action, data, pretty, next), true
}
