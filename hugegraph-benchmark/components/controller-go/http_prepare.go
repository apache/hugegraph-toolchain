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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type httpPrepareRequest struct {
	Profile                     json.RawMessage
	File, Directory, Node       string
	SuiteFiles                  []string
	BundleSHA                   string
	TimeoutMs, TerminateGraceMs int
	ProbeTraceBytes             *int64
	InPlace, InspectGo          bool
	Go                          *httpRegistration
}
type httpRegistration struct {
	Registration json.RawMessage `json:"registration"`
	TrackedFiles []string        `json:"trackedFiles"`
}
type httpPrepared struct {
	Directory       string          `json:"directory"`
	TaskPlan        string          `json:"taskPlan"`
	PlanDigest      string          `json:"planDigest"`
	Frozen          json.RawMessage `json:"frozen,omitempty"`
	OutputDirectory string          `json:"outputDirectory"`
	Engine          string          `json:"engine,omitempty"`
	Executed        bool            `json:"executed"`
	Accepted        bool            `json:"performanceAccepted"`
}
type httpPrepareReply struct {
	Handled  bool              `json:"handled"`
	Data     *httpPrepared     `json:"data,omitempty"`
	Task     json.RawMessage   `json:"finishTask,omitempty"`
	Expected map[string]string `json:"expected,omitempty"`
	File     *artifactFault    `json:"file,omitempty"`
	Error    *configProblem    `json:"error,omitempty"`
	Message  string            `json:"message,omitempty"`
}

func prepareProblem(err error) httpPrepareReply {
	var p *configProblem
	if errors.As(err, &p) {
		return httpPrepareReply{Handled: true, Error: p}
	}
	var file *os.PathError
	if errors.As(err, &file) {
		return httpPrepareReply{Handled: true, File: artifactIO(file.Op, file.Path, file.Err)}
	}
	return httpPrepareReply{Handled: true, Message: err.Error()}
}

var nodeMeasurementPrograms = []string{"node-probe-host.mjs", "runner.mjs", "trace-writer.mjs", "direct-phase-clock.mjs", "runner-sanity.mjs", "phase-clock-reference.py", "clock-correlation.mjs", "common.mjs"}

var httpWorkflowPrograms = []string{"workflow.mjs", "runner.mjs", "trace-writer.mjs", "direct-phase-clock.mjs", "runner-sanity.mjs", "phase-clock-reference.py", "clock-correlation.mjs", "analyzer.mjs", "graph-validation.mjs", "report-view.mjs", "build-info.mjs", "common.mjs", "suite-evidence.mjs", "probe.mjs"}

type httpAttachment struct {
	Path  string `json:"path"`
	SHA   string `json:"sha256"`
	Bytes int64  `json:"bytes"`
}

func hashHTTPAttachment(ctx context.Context, path string) (httpAttachment, error) {
	var a httpAttachment
	file, err := openEvidenceInput(path)
	if err != nil {
		return a, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return a, err
	}
	const max = 8 << 20
	invalid := func() error {
		return invalidConfig("HTTP_TARGET_EVIDENCE", "Target evidence must be a regular file <=8 MiB")
	}
	if !info.Mode().IsRegular() || info.Size() > max {
		return a, invalid()
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(cancellableFileReader{ctx, file}, max+1))
	if err != nil {
		return a, err
	}
	if n > max {
		return a, invalid()
	}
	if n != info.Size() {
		return a, invalidConfig("HTTP_SNAPSHOT_CHANGED", "Input changed during snapshot preparation: "+path)
	}
	return httpAttachment{path, hex.EncodeToString(hash.Sum(nil)), n}, nil
}

func prepareHTTPSnapshot(ctx context.Context, dist string, req httpPrepareRequest, expected map[string]string) httpPrepareReply {
	var p struct {
		Name          string
		MaxTraceBytes int64
		Target        struct{ EvidenceFiles []string }
		Graph         *struct {
			Reference struct{ ArtifactSHA256 string }
		}
	}
	if json.Unmarshal(req.Profile, &p) != nil || p.Target.EvidenceFiles == nil || (!req.InspectGo && req.Go == nil && !filepath.IsAbs(req.Node)) {
		return httpPrepareReply{}
	}
	profile, err := readGraphState(req.Profile)
	if err != nil {
		return httpPrepareReply{}
	}
	target, err := readGraphState(profile.get("target"))
	if err != nil {
		return httpPrepareReply{}
	}
	file, err := configAbs(req.File)
	if err != nil {
		return httpPrepareReply{}
	}
	dir, err := configAbs(req.Directory)
	if err != nil {
		return httpPrepareReply{}
	}
	root := filepath.Dir(dist)
	component := filepath.Join(root, "components", "http")
	for _, name := range req.SuiteFiles {
		if !filepath.IsLocal(name) {
			return httpPrepareReply{}
		}
	}
	if req.InspectGo {
		req.Go, err = registerHTTPPlan(ctx, root, file, profile)
		if errors.Is(err, errProtocolCompatibility) {
			return httpPrepareReply{}
		}
		if err != nil {
			return prepareProblem(err)
		}
		req.Profile = profile.wire()
	}
	paths := make([]string, 0, len(p.Target.EvidenceFiles))
	attachments := make([]httpAttachment, 0, len(p.Target.EvidenceFiles))
	if expected == nil {
		expected = map[string]string{}
	}
	var total int64
	graphBound := p.Graph == nil
	for _, name := range p.Target.EvidenceFiles {
		path, err := resolveLoaderPath(filepath.Dir(file), name)
		if err != nil {
			// Windows drive-relative paths are resolved by the SDK. The Unix
			// registration path cannot encounter this compatibility case.
			return httpPrepareReply{}
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return httpPrepareReply{Handled: true, File: artifactIO("realpath", path, err)}
		}
		a, err := hashHTTPAttachment(ctx, real)
		if err != nil {
			return prepareProblem(err)
		}
		paths = append(paths, real)
		attachments = append(attachments, a)
		expected[real] = a.SHA
		total += a.Bytes
		if p.Graph != nil && p.Graph.Reference.ArtifactSHA256 == a.SHA {
			graphBound = true
		}
	}
	if !graphBound {
		return prepareProblem(invalidConfig("GRAPH_REFERENCE_CHANGED", "Original independent reference export is missing or changed; no task was dispatched"))
	}
	if total > 32<<20 {
		return prepareProblem(invalidConfig("HTTP_TARGET_EVIDENCE", "Combined target evidence exceeds 32 MiB"))
	}
	target.set("evidenceFiles", paths)
	profile.set("target", target.wire())
	evidence, err := jsJSON(struct {
		Version     int              `json:"schemaVersion"`
		Kind        string           `json:"kind"`
		Files       []httpAttachment `json:"files"`
		Attestation string           `json:"attestation"`
	}{1, "operator-supplied-target-evidence", attachments, "File identity only; deployment and measurement-window verification remain required"})
	if err != nil {
		return prepareProblem(err)
	}
	spec := httpSnapshot{Profile: profile.wire(), TargetEvidence: evidence, SuiteDir: filepath.Join(root, "benchmarks", "http-serving-v0.1"), SuiteFiles: req.SuiteFiles, InPlace: req.InPlace}
	tracked := make([]string, 0, 32)
	command := []string{req.Node, filepath.Join(component, "workflow.mjs"), "--plan", dir}
	_, nativeWorkflow := stockControllerRuntime()
	if req.Go != nil || nativeWorkflow {
		controller, err := os.Executable()
		if err != nil {
			return prepareProblem(err)
		}
		layout := "planned-output"
		if req.InPlace {
			layout = "in-place"
		}
		if req.ProbeTraceBytes != nil {
			if req.Go == nil || !req.InPlace || p.Graph == nil || *req.ProbeTraceBytes != p.MaxTraceBytes {
				return prepareProblem(invalidConfig("GRAPH_INITIALIZATION", "Initialization trace budget or registered graph profile differs"))
			}
			layout = "initialize"
		}
		command = []string{controller, "__http-workflow", dir, layout}
		if req.Go == nil {
			command = append(command, req.Node)
			tracked = append(tracked, req.Node, filepath.Join(dist, "native-controller.js"))
			for _, name := range nodeMeasurementPrograms {
				tracked = append(tracked, filepath.Join(component, name))
			}
		}
	} else {
		if req.ProbeTraceBytes != nil {
			return prepareProblem(invalidConfig("GRAPH_INITIALIZATION", "Initialization trace budget or registered graph profile differs"))
		}
		for _, name := range httpWorkflowPrograms {
			tracked = append(tracked, filepath.Join(component, name))
		}
		controller, err := os.Executable()
		if err != nil {
			return prepareProblem(err)
		}
		tracked = append(tracked, filepath.Join(dist, "native-controller.js"), controller)
		if req.InPlace {
			command = append(command, "--layout", "in-place")
		}
	}
	for _, name := range req.SuiteFiles {
		tracked = append(tracked, filepath.Join(dir, "benchmark", name))
	}
	tracked = append(tracked, filepath.Join(dir, "profile.json"), filepath.Join(dir, "target-evidence.json"))
	tracked = append(tracked, paths...)
	if req.Go != nil {
		spec.Registration = req.Go.Registration
		tracked = append(tracked, filepath.Join(dir, "executor.json"))
		tracked = append(tracked, req.Go.TrackedFiles...)
	}
	spec.Task, err = jsJSON(taskPlanDocument{1, "component-task", p.Name, command, root, tracked, "database", req.TimeoutMs, req.TerminateGraceMs, 1048576})
	if err != nil {
		return prepareProblem(err)
	}
	suiteFacts, err := httpSuiteFreezeFacts(spec.SuiteDir, req.BundleSHA)
	if err != nil {
		return prepareProblem(err)
	}
	if req.Go != nil {
		if err := httpGoFreezeFacts(req.Profile, req.Go.Registration, root, expected); err != nil {
			return prepareProblem(err)
		}
	}
	if err := ctx.Err(); err != nil {
		return prepareProblem(err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return httpPrepareReply{Handled: true, File: artifactIO("mkdir", filepath.Dir(dir), err)}
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return httpPrepareReply{Handled: true, File: artifactIO("mkdir", dir, err)}
	}
	// This attempt now owns dir. From here on, never re-enter preparation.
	if req.BundleSHA != "" {
		physical, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return prepareProblem(err)
		}
		for name, sha := range suiteFacts {
			expected[filepath.Join(physical, "benchmark", name)] = sha
		}
	}
	frozen, err := spec.freeze(ctx, dir, expected)
	if err != nil {
		return prepareProblem(err)
	}
	out := filepath.Join(dir, "output")
	if req.InPlace {
		out = dir
	}
	data := httpPrepared{Directory: dir, TaskPlan: filepath.Join(dir, "task.json"), Frozen: frozen, OutputDirectory: out}
	if req.Go != nil {
		data.Engine = "go-http-v1"
	}
	reply := httpPrepareReply{Handled: true, Data: &data}
	if frozen == nil {
		reply.Task = spec.Task
		reply.Expected = expected
		return reply
	}
	var id struct{ Digest string }
	if json.Unmarshal(frozen, &id) != nil || !digestPattern.MatchString(id.Digest) {
		return prepareProblem(errors.New("Invalid frozen HTTP task digest"))
	}
	data.PlanDigest = id.Digest
	return reply
}

func httpSuiteFreezeFacts(dir, sha string) (map[string]string, error) {
	if sha == "" {
		return nil, nil
	}
	raw, ok := readProtocolMetadata(filepath.Join(dir, "bundle.lock.json"), 2<<20)
	if !ok || fmt.Sprintf("%x", sha256.Sum256(raw)) != sha {
		return nil, invalidConfig("HTTP_SNAPSHOT_CHANGED", "HTTP suite lock changed during snapshot preparation")
	}
	var lock struct {
		Files []struct{ Path, SHA256 string }
	}
	if json.Unmarshal(raw, &lock) != nil {
		return nil, errors.New("Invalid HTTP suite lock")
	}
	facts := map[string]string{"bundle.lock.json": sha}
	for _, f := range lock.Files {
		if !filepath.IsLocal(f.Path) || !digestPattern.MatchString(f.SHA256) {
			return nil, errors.New("Invalid HTTP suite file")
		}
		facts[f.Path] = f.SHA256
	}
	return facts, nil
}

func httpGoFreezeFacts(profile, registration json.RawMessage, root string, expected map[string]string) error {
	var p struct {
		Executor struct{ Binary struct{ Path, SHA256 string } }
	}
	var reg struct {
		SourceFiles         []struct{ Path, SHA256 string }
		ToolchainLockSHA256 string
	}
	if json.Unmarshal(profile, &p) != nil || json.Unmarshal(registration, &reg) != nil {
		return errors.New("Invalid Go executor registration")
	}
	paths := map[string]string{p.Executor.Binary.Path: p.Executor.Binary.SHA256, filepath.Join(root, "release", "http-go-toolchain.json"): reg.ToolchainLockSHA256}
	for _, f := range reg.SourceFiles {
		if !filepath.IsLocal(f.Path) {
			return errors.New("Invalid Go executor source path")
		}
		paths[filepath.Join(root, "components", "http-go", f.Path)] = f.SHA256
	}
	for path, sha := range paths {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		if prior, found := expected[real]; found && prior != sha {
			return invalidConfig("HTTP_SNAPSHOT_CHANGED", "Conflicting snapshot inputs: "+path)
		}
		expected[real] = sha
	}
	return nil
}

func prepareHTTPProtocol(dist string) int {
	var req httpPrepareRequest
	var raw json.RawMessage
	if err := json.NewDecoder(os.Stdin).Decode(&raw); err != nil {
		return 6
	}
	reply := httpPrepareReply{}
	if !escapedSurrogate.Match(raw) && json.Unmarshal(raw, &req) == nil {
		reply = prepareHTTPSnapshot(context.Background(), dist, req, nil)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(reply); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}
