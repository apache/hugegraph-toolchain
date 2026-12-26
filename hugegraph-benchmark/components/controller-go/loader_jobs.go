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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const loaderPlanOrder = "vertices-before-edges; reconcile each submitted shard"

type frozenLoaderComponent struct {
	ProtocolVersion int              `json:"protocolVersion"`
	Kind            string           `json:"kind"`
	Role            string           `json:"role"`
	ID              string           `json:"id"`
	Version         string           `json:"version"`
	Command         []string         `json:"command"`
	TrackedFiles    []controllerFile `json:"trackedFiles"`
	Capabilities    struct {
		Scale      string   `json:"scale"`
		Serializer string   `json:"serializer"`
		Operations []string `json:"operations"`
		Checkpoint string   `json:"checkpoint"`
	} `json:"capabilities"`
}

func (m frozenLoaderComponent) valid() bool {
	c := m.Capabilities
	if m.ProtocolVersion != 1 || m.Kind != "sf100-component" || m.ID == "" || m.Version == "" ||
		!slices.Contains([]string{"converter", "loader", "driver"}, m.Role) ||
		!slices.Contains([]string{"1", "10", "100"}, c.Scale) || c.Serializer != "CsvBasic" || c.Operations == nil ||
		!slices.Contains([]string{"immutable-shard", "reconcile-before-retry", "restart-from-restored-state"}, c.Checkpoint) ||
		len(m.Command) == 0 || slices.Contains(m.Command, "") || len(m.TrackedFiles) == 0 {
		return false
	}
	for _, f := range m.TrackedFiles {
		if f.Path == "" || !digestPattern.MatchString(f.SHA256) {
			return false
		}
	}
	return true
}

func needsDriveContext(path string) bool {
	return runtime.GOOS == "windows" && !filepath.IsAbs(path) && (filepath.VolumeName(path) != "" || strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\`))
}

func resolveLoaderPath(base, path string) (string, error) {
	if needsDriveContext(path) {
		// Node resolves drive-relative and root-relative operands using drive context.
		return "", errProtocolCompatibility
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	return filepath.Join(base, path), nil
}

func planFault(code, message string) error {
	return &workflowFault{Code: code, Message: message, ExitCode: 2}
}

func readLoaderComponent(configPath string, config map[string]any, scale string) (frozenLoaderComponent, string, error) {
	var m frozenLoaderComponent
	path, err := resolveLoaderPath(filepath.Dir(configPath), config["componentManifest"].(string))
	if err != nil {
		return m, "", err
	}
	raw, ok := readProtocolMetadata(path, 8<<20)
	var obj any
	if !ok || json.Unmarshal(raw, &obj) != nil {
		return m, "", errProtocolCompatibility
	}
	if _, ok := decodeProtocol(obj, &m); !ok || !m.valid() {
		return m, "", errProtocolCompatibility
	}
	if m.Role != "loader" || m.Capabilities.Scale != scale || m.Capabilities.Checkpoint != "reconcile-before-retry" ||
		fmt.Sprintf("%x", sha256.Sum256(raw)) != config["componentSha256"] {
		return m, "", planFault("LOADER_COMPONENT_INVALID", "Loader manifest role, recovery policy or identity mismatch")
	}
	return m, path, nil
}

type plannedRuntime struct {
	Command []string         `json:"command"`
	Files   []controllerFile `json:"files"`
}

func (m frozenLoaderComponent) runtime(path, digest string) (plannedRuntime, error) {
	base := filepath.Dir(path)
	r := plannedRuntime{Command: slices.Clone(m.Command), Files: []controllerFile{{path, digest}}}
	if needsDriveContext(m.Command[0]) {
		return r, errProtocolCompatibility
	}
	if !filepath.IsAbs(m.Command[0]) && !strings.HasPrefix(m.Command[0], "./") {
		return r, planFault("LOADER_COMPONENT_INVALID", "Launcher must use an explicit absolute or ./ path, not PATH lookup")
	}
	for i, arg := range r.Command {
		if i == 0 || strings.HasPrefix(arg, "./") {
			resolved, err := resolveLoaderPath(base, arg)
			if err != nil {
				return r, err
			}
			r.Command[i] = resolved
		}
	}
	for _, f := range m.TrackedFiles {
		resolved, err := resolveLoaderPath(base, f.Path)
		if err != nil {
			return r, err
		}
		r.Files = append(r.Files, controllerFile{resolved, f.SHA256})
	}
	if !slices.ContainsFunc(r.Files, func(f controllerFile) bool { return f.Path == r.Command[0] }) {
		return r, planFault("LOADER_COMPONENT_INVALID", "Launcher must be tracked by SHA-256")
	}
	return r, nil
}

func orderedLoaderConfig(config map[string]any) json.RawMessage {
	obj := maps.Clone(config)
	obj["target"] = orderedObjectJSON(config["target"].(map[string]any), "host port graph graphSpace epoch topologyDigest")
	return orderedObjectJSON(obj, "schemaVersion planDigest datasetDigest mappingDigest componentManifest componentSha256 "+
		"target schemaAlreadyApplied batchSize batchThreads parserThreads checkVertex heapMiB timeoutSeconds "+
		"processTimeoutMs maxLogBytes tokenEnv")
}

type loaderPlanMapping struct {
	Vertices []json.RawMessage `json:"vertices"`
	Edges    []json.RawMessage `json:"edges"`
}

type planMappingIndex struct {
	rows      map[string][]json.RawMessage
	inventory map[string][]loaderMappingRow
}

func readPlanMappings(root string, inv *preparedInventory) (*planMappingIndex, error) {
	raw, ok := loaderMetadata(filepath.Join(root, "struct.json"))
	var fields map[string]json.RawMessage
	if !ok || json.Unmarshal(raw, &fields) != nil {
		return nil, errProtocolCompatibility
	}
	index := &planMappingIndex{map[string][]json.RawMessage{}, map[string][]loaderMappingRow{}}
	for _, category := range []string{"vertices", "edges"} {
		var rows []json.RawMessage
		if json.Unmarshal(fields[category], &rows) != nil || rows == nil {
			return nil, errProtocolCompatibility
		}
		index.rows[category] = rows
		for _, rawRow := range rows {
			var row map[string]any
			if json.Unmarshal(rawRow, &row) != nil {
				return nil, errProtocolCompatibility
			}
			in, ok := loaderRowInput(row)
			if !ok {
				return nil, errProtocolCompatibility
			}
			label, _ := jsJSON(row["label"])
			path, _ := jsJSON(in["path"])
			compression, _ := in["compression"].(string)
			index.inventory[category] = append(index.inventory[category], loaderMappingRow{label, path, compression})
		}
	}
	fact, ok := inv.Files["struct.json"]
	if !ok {
		return nil, planFault("LOADER_INPUT_INVALID", "Missing frozen struct.json identity")
	}
	if err := verifyExchangeFiles(context.Background(), root, []protocolArtifact{fact}); err != nil {
		if errors.Is(err, errProtocolCompatibility) {
			return nil, err
		}
		return nil, planFault("SF100_PROTOCOL_INVALID", err.Error())
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != fact.SHA256 {
		return nil, planFault("SF100_PROTOCOL_INVALID", "Artifact checksum mismatch: struct.json")
	}
	return index, nil
}

type plannedLoaderJob struct {
	Version       int               `json:"schemaVersion"`
	Kind          string            `json:"kind"`
	Request       wireRequest       `json:"request"`
	Config        json.RawMessage   `json:"config,omitempty"`
	Runtime       json.RawMessage   `json:"runtime,omitempty"`
	InputRoot     string            `json:"inputRoot,omitempty"`
	Mapping       loaderPlanMapping `json:"mapping"`
	Encoding      map[string]any    `json:"encoding,omitempty"`
	Prerequisites []string          `json:"prerequisites"`
	Digest        string            `json:"digest"`
}

func (inv *preparedInventory) bindings(mapping *planMappingIndex, cfg []byte, prepared string) ([]shardBinding, error) {
	args := loaderPlanInput{ConfigJSON: string(cfg), Prepared: prepared, Mappings: mapping.inventory}
	for _, s := range inv.Shards {
		id, _ := jsJSON(s.ID)
		path, _ := jsJSON(s.File.Path)
		label, _ := jsJSON(s.Label)
		row := loaderPlanShard{Category: s.Category, ID: id, Path: path, Label: label, SHA256: s.File.SHA256, Bytes: s.File.Bytes, Compressed: s.Encoding != nil}
		if f, ok := inv.Files[s.File.Path]; ok {
			row.File = &struct{ SHA256, Bytes string }{f.SHA256, f.Bytes}
		}
		args.Shards = append(args.Shards, row)
	}
	return bindLoaderInventory(args)
}

func planLoaderJobs(preparedPath, configPath, expectedDigest string) ([]plannedLoaderJob, error) {
	p, err := filepath.Abs(preparedPath)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	c, err := filepath.Abs(configPath)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	raw, err := loaderJSONInput(preparedPath, loaderMetadataLimit)
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if expectedDigest != "" && expectedDigest != digest {
		return nil, planFault("GRAPH_DATASET", "Prepared manifest/reference identity, scale or counts differ")
	}
	inv, ok := parsePreparedManifest(raw)
	if !ok {
		return nil, errProtocolCompatibility
	}
	var config map[string]any
	cfg, err := loaderJSONInput(configPath, 8<<20)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(cfg, &config) != nil || !validLoaderConfig(config) {
		return nil, errProtocolCompatibility
	}
	m, path, err := readLoaderComponent(c, config, inv.Scale)
	if err != nil {
		return nil, err
	}
	if config["mappingDigest"] != inv.MappingDigest {
		return nil, planFault("LOADER_MAPPING_MISMATCH", "mappingDigest must bind prepared schema metadata and sourceConverterSha256")
	}
	root := filepath.Dir(p)
	mapping, err := readPlanMappings(root, inv)
	if err != nil {
		return nil, err
	}
	ids, paths := map[string]bool{}, map[string]bool{}
	for _, s := range inv.Shards {
		if ids[s.ID] || paths[s.File.Path] {
			return nil, planFault("LOADER_INPUT_INVALID", "Duplicate shard ID/path")
		}
		ids[s.ID], paths[s.File.Path] = true, true
	}
	runtime, err := m.runtime(path, config["componentSha256"].(string))
	if err != nil {
		return nil, err
	}
	return inv.jobs(config, runtime, root, mapping, digest)
}

func (inv *preparedInventory) jobs(config map[string]any, runtime plannedRuntime, root string, mapping *planMappingIndex, preparedDigest string) ([]plannedLoaderJob, error) {
	canonicalConfig, _ := jsJSON(config)
	bindings, err := inv.bindings(mapping, canonicalConfig, preparedDigest)
	if err != nil {
		return nil, err
	}
	cfgWire := orderedLoaderConfig(config)
	runtimeWire, _ := jsJSON(runtime)
	target := config["target"].(map[string]any)
	targetDigest, _ := valueDigest(target)
	suite := "hgbench-graph-query-v0.1"
	if inv.Scale == "100" {
		suite = "hgbench-snb-interactive-v1-sf100"
	}
	base := wireRequest{
		Version: 1, Kind: "sf100-request", Suite: suite, AttemptID: "initial", Stage: "load",
		Target: &wireTarget{targetDigest, target["epoch"].(string)},
		Budget: strconv.FormatInt(int64(config["maxLogBytes"].(float64)), 10),
	}
	base.Identity.Plan = config["planDigest"].(string)
	base.Identity.Dataset = config["datasetDigest"].(string)
	base.Identity.Mapping = inv.MappingDigest
	base.Identity.Component = config["componentSha256"].(string)
	// Hash the shared config/runtime wire fragments directly. Re-encoding the
	// Loader installation for every shard scales poorly with real JAR inventories.
	common := map[string]json.RawMessage{"config": canonicalConfig, "runtime": runtimeWire}
	common["inputRoot"], _ = jsJSON(root)
	common["kind"] = json.RawMessage(`"sf100-loader-job"`)
	jobs := make([]plannedLoaderJob, 0, len(bindings))
	for i, b := range bindings {
		if b.Error != "" {
			return nil, planFault("LOADER_INPUT_INVALID", b.Error)
		}
		s := inv.Shards[i]
		row, err := renderLoaderRow(mapping.rows[s.Category][b.Index], "")
		if err != nil {
			return nil, err
		}
		req := base
		req.RequestID = b.RequestID
		req.Shard = &wireShard{s.ID, s.Records}
		req.Inputs = []namedProtocolArtifact{{s.File, "shard"}}
		if !req.hasSchema() {
			return nil, errProtocolCompatibility
		}
		if err := req.validate(); err != nil {
			return nil, planFault("SF100_PROTOCOL_INVALID", err.Error())
		}
		job := plannedLoaderJob{
			Version: 1, Kind: "sf100-loader-job", Request: req,
			Config: cfgWire, Runtime: runtimeWire, InputRoot: root, Encoding: s.Encoding,
			Mapping:       loaderPlanMapping{Vertices: []json.RawMessage{}, Edges: []json.RawMessage{}},
			Prerequisites: []string{"schema-applied", "target-epoch-confirmed"},
		}
		if s.Encoding != nil {
			job.Version = 2
		}
		if s.Category == "edges" {
			job.Mapping.Edges = append(job.Mapping.Edges, row)
			job.Prerequisites = []string{"all-vertices-reconciled", "schema-applied", "target-epoch-confirmed"}
		} else {
			job.Mapping.Vertices = append(job.Mapping.Vertices, row)
		}
		job.Digest, err = job.contentDigest(common)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (job *plannedLoaderJob) contentDigest(common map[string]json.RawMessage) (string, error) {
	parts := maps.Clone(common)
	parts["schemaVersion"], _ = jsJSON(job.Version)
	parts["prerequisites"], _ = jsJSON(job.Prerequisites)
	if job.Encoding != nil {
		parts["encoding"], _ = jsJSON(job.Encoding)
	}
	for key, value := range map[string]any{"request": job.Request, "mapping": job.Mapping} {
		wire, err := jsJSON(value)
		if err != nil {
			return "", err
		}
		var obj map[string]any
		if err := json.Unmarshal(wire, &obj); err != nil {
			return "", err
		}
		canonical, ok := protocolJSON(obj)
		if !ok {
			return "", errProtocolCompatibility
		}
		parts[key] = canonical
	}
	// These fixed top-level keys have the same v1 locale order and byte order.
	h := sha256.New()
	h.Write([]byte{'{'})
	for i, key := range slices.Sorted(maps.Keys(parts)) {
		if i > 0 {
			h.Write([]byte{','})
		}
		fmt.Fprintf(h, `"%s":`, key)
		h.Write(parts[key])
	}
	h.Write([]byte{'}'})
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func loaderPlanError(err error) int {
	if errors.Is(err, errProtocolCompatibility) {
		return loaderContextCompatibility
	}
	return commandOutcome(err)
}

func loaderJobsSDK(prepared, config, expectedDigest string) int {
	jobs, err := planLoaderJobs(prepared, config, expectedDigest)
	if err != nil {
		return loaderPlanError(err)
	}
	common := map[string]any{"config": jobs[0].Config, "runtime": jobs[0].Runtime, "inputRoot": jobs[0].InputRoot}
	for i := range jobs {
		jobs[i].Config = nil
		jobs[i].Runtime = nil
		jobs[i].InputRoot = ""
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"common": common, "order": loaderPlanOrder, "jobs": jobs}); err != nil {
		return loaderPlanError(err)
	}
	return 0
}

type publicLoaderPlan struct {
	Count     int               `json:"jobCount"`
	Executed  bool              `json:"executed"`
	Verified  bool              `json:"liveVerified"`
	Order     string            `json:"order"`
	Directory json.RawMessage   `json:"outputDirectory"`
	Jobs      []json.RawMessage `json:"jobs,omitempty"`
}

func loaderJobsCommand(a componentAction, pretty bool) int {
	opts := a.optionValues()
	jobs, err := planLoaderJobs(a.Args[0].(string), opts["config"].(string), "")
	if err != nil {
		return loaderPlanError(err)
	}
	reply := publicLoaderPlan{Count: len(jobs), Order: loaderPlanOrder}
	dir, _ := opts["out"].(string)
	if dir != "" {
		dir, err = filepath.Abs(dir)
		if err != nil || strings.ContainsRune(dir, 0) {
			return loaderContextCompatibility
		}
		if err := os.Mkdir(dir, 0777); err != nil {
			fault := artifactIO("mkdir", dir, err)
			if fault.Code == "UNKNOWN" {
				return loaderContextCompatibility
			}
			return commandError("INTERNAL_ERROR", loaderFileDiagnostic(fault), 6)
		}
		reply.Directory, _ = jsJSON(dir)
	}
	full := opts["detail"] == "full"
	if full || dir != "" {
		for i := range jobs {
			raw, err := jsJSON(&jobs[i])
			if err != nil {
				return loaderPlanError(err)
			}
			if dir != "" {
				dest := filepath.Join(dir, fmt.Sprintf("%06d.json", i))
				if err := writeSnapshotJSON(dest, raw); err != nil {
					return commandError("INTERNAL_ERROR", loaderFileDiagnostic(artifactIO("write", dest, err)), 6)
				}
			}
			if full {
				reply.Jobs = append(reply.Jobs, raw)
			}
		}
	}
	return output("benchmark.loader-plan", reply, pretty)
}
