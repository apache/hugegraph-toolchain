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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The v1 job digest predates the Go controller. Preserve the original schema
// diagnostics and ICU collation for documents outside the native reader.
const loaderContextCompatibility = 78

var loaderHost = regexp.MustCompile(`^https?://[a-zA-Z0-9.-]+$`)
var loaderGraphName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)
var loaderToken = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
var protocolCount = regexp.MustCompile(`^(0|[1-9][0-9]{0,19})$`)
var protocolBudget = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

func loaderFields(v any, required, optional string) (map[string]any, bool) {
	return objectFields(v, strings.Fields(required), strings.Fields(optional))
}
func checksumFields(v map[string]any, names string) bool {
	for _, k := range strings.Fields(names) {
		if !matchesString(digestPattern, v[k]) {
			return false
		}
	}
	return true
}
func stringArray(v any, minimum int) bool {
	a, ok := v.([]any)
	if !ok || len(a) < minimum {
		return false
	}
	for _, s := range a {
		if !loaderString(s) {
			return false
		}
	}
	return true
}
func nonemptyString(v any) bool { s, _ := v.(string); return s != "" }

func validLoaderConfig(v any) bool {
	c, ok := loaderFields(v,
		"schemaVersion planDigest datasetDigest mappingDigest componentManifest componentSha256 target "+
			"schemaAlreadyApplied batchSize batchThreads parserThreads heapMiB timeoutSeconds processTimeoutMs maxLogBytes",
		"checkVertex tokenEnv")
	if !ok || c["schemaVersion"] != 1.0 ||
		!checksumFields(c, "planDigest datasetDigest mappingDigest componentSha256") ||
		!nonemptyString(c["componentManifest"]) || c["schemaAlreadyApplied"] != true {
		return false
	}
	for _, k := range []string{"batchSize", "batchThreads", "parserThreads", "heapMiB", "timeoutSeconds"} {
		if !withinInt(c[k], 1, maxJSSafeInteger) {
			return false
		}
	}
	if !withinInt(c["processTimeoutMs"], 1, 86400000) || !withinInt(c["maxLogBytes"], 1, 64<<20) {
		return false
	}
	if x, set := c["checkVertex"]; set {
		if _, ok := x.(bool); !ok {
			return false
		}
	}
	if x, set := c["tokenEnv"]; set && !matchesString(loaderToken, x) {
		return false
	}
	t, ok := loaderFields(c["target"], "host port graph epoch topologyDigest", "graphSpace")
	if !ok || !matchesString(loaderHost, t["host"]) || !withinInt(t["port"], 1, 65535) ||
		!matchesString(loaderGraphName, t["graph"]) || !nonemptyString(t["epoch"]) ||
		!matchesString(digestPattern, t["topologyDigest"]) {
		return false
	}
	space, set := t["graphSpace"]
	return !set || matchesString(loaderGraphName, space)
}
func validLoaderRuntime(v any) bool {
	r, ok := loaderFields(v, "command files", "")
	files, got := r["files"].([]any)
	if !ok || !stringArray(r["command"], 1) || !got || len(files) == 0 {
		return false
	}
	for _, item := range files {
		f, ok := loaderFields(item, "path sha256", "")
		if !ok || !loaderString(f["path"]) || !matchesString(digestPattern, f["sha256"]) {
			return false
		}
	}
	return true
}
func loaderRowInput(row map[string]any) (map[string]any, bool) {
	in, ok := loaderFields(row["input"], "type path format", "compression")
	if !loaderString(row["label"]) || !ok || in["type"] != "file" || in["format"] != "JSON" || !loaderString(in["path"]) {
		return nil, false
	}
	if c, set := in["compression"]; set && c != "NONE" && c != "GZIP" {
		return nil, false
	}
	return in, true
}

func loaderMappings(v any) ([]map[string]any, bool) {
	m, ok := loaderFields(v, "vertices edges", "")
	if !ok {
		return nil, false
	}
	var inputs []map[string]any
	for _, category := range []string{"vertices", "edges"} {
		rows, ok := m[category].([]any)
		if !ok {
			return nil, false
		}
		for _, val := range rows {
			row, _ := val.(map[string]any)
			in, ok := loaderRowInput(row)
			if !ok {
				return nil, false
			}
			inputs = append(inputs, in)
		}
	}
	return inputs, true
}

type checkedLoaderJob struct {
	Raw             json.RawMessage `json:"job"`
	RequestDigest   string          `json:"requestDigest"`
	Launch          *loaderLaunch   `json:"launch,omitempty"`
	config, runtime map[string]any
	prerequisites   any
	request         wireRequest
	inputRoot       string
	inputs          []protocolArtifact
	prepared        preparedBinding
}
type loaderJobFault struct {
	Code, Message string
	Exit          int
}

func inspectLoaderJob(raw json.RawMessage, normalize bool) (*checkedLoaderJob, *loaderJobFault) {
	// nil,nil means the original schema/canonical reader must handle this input.
	var v any
	if escapedSurrogate.Match(raw) || json.Unmarshal(raw, &v) != nil {
		return nil, nil
	}
	var request wireRequest
	job, ok := loaderFields(v, "schemaVersion kind request config runtime inputRoot mapping prerequisites digest", "encoding")
	_, requestShape := decodeProtocol(job["request"], &request)
	if !ok || (job["schemaVersion"] != 1.0 && job["schemaVersion"] != 2.0) || job["kind"] != "sf100-loader-job" ||
		!requestShape || !request.hasSchema() || request.Stage != "load" || request.Target == nil || request.Shard == nil || request.Repetition != nil || !validLoaderConfig(job["config"]) || !validLoaderRuntime(job["runtime"]) ||
		!loaderString(job["inputRoot"]) || !stringArray(job["prerequisites"], 0) ||
		!matchesString(digestPattern, job["digest"]) {
		return nil, nil
	}
	encoding, compressed := job["encoding"]
	if compressed && (job["schemaVersion"] != 2.0 || !validShardEncoding(encoding)) {
		return nil, nil
	}
	mapped, ok := loaderMappings(job["mapping"])
	if !ok {
		return nil, nil
	}
	frozen := job["digest"]
	delete(job, "digest")
	wire, standard := protocolJSON(job)
	if !standard {
		var ok bool
		wire, ok = orderedConfigValue(job, true)
		if !ok {
			return nil, nil
		}
	}
	dg, err := valueDigest(wire)
	if err != nil {
		return nil, nil
	}
	if dg != frozen {
		// A host-specific collation can differ. Only the original v1 reader
		// may admit that job, and must verify its digest independently.
		if !standard {
			return nil, nil
		}
		return nil, &loaderJobFault{"LOADER_JOB_CHANGED", "Loader job digest mismatch", 5}
	}
	req := job["request"].(map[string]any)
	cfg := job["config"].(map[string]any)
	result := &checkedLoaderJob{Raw: raw, request: request, inputRoot: job["inputRoot"].(string), config: cfg, runtime: job["runtime"].(map[string]any), prerequisites: job["prerequisites"]}
	if err := request.validate(); err != nil {
		return nil, &loaderJobFault{"SF100_PROTOCOL_INVALID", err.Error(), 2}
	}
	for _, a := range request.Inputs {
		result.inputs = append(result.inputs, a.protocolArtifact)
	}
	target := req["target"].(map[string]any)
	ct := cfg["target"].(map[string]any)
	targetDigest, _ := valueDigest(ct)
	if target["targetDigest"] != targetDigest {
		return nil, &loaderJobFault{"LOADER_JOB_INVALID", "Load job target/request mismatch", 2}
	}
	ids := req["identity"].(map[string]any)
	if ids["planDigest"] != cfg["planDigest"] || ids["datasetDigest"] != cfg["datasetDigest"] ||
		ids["mappingDigest"] != cfg["mappingDigest"] || ids["componentDigest"] != cfg["componentSha256"] ||
		target["epoch"] != ct["epoch"] {
		return nil, &loaderJobFault{"LOADER_JOB_INVALID", "Job identity differs from request", 2}
	}
	first := result.inputs[0]
	if len(mapped) != 1 || mapped[0]["path"] != first.Path {
		return nil, &loaderJobFault{"LOADER_JOB_INVALID", "Job mapping must reference exactly the requested JSONL shard", 2}
	}
	if (mapped[0]["compression"] == "GZIP") != compressed {
		return nil, &loaderJobFault{"LOADER_JOB_INVALID", "Compression and expanded content identity differ", 2}
	}
	shard := req["shard"].(map[string]any)
	result.prepared = preparedBinding{
		MappingDigest: cfg["mappingDigest"].(string), ID: shard["id"].(string),
		Path: first.Path, Bytes: first.Bytes, SHA256: first.SHA256, Records: shard["records"].(string), Encoding: encoding,
	}
	if normalize {
		// Scan consumers use strict JSON. Match the JS reader's normalization
		// of numbers and duplicate keys before sending the verified document.
		job["digest"] = frozen
		result.Raw, err = jsJSON(job)
		if err != nil {
			return nil, nil
		}
	}
	result.RequestDigest, _ = valueDigest(req)
	return result, nil
}

func readCheckedLoader(path string, normalize bool) (*checkedLoaderJob, *loaderJobFault) {
	raw, err := loaderJSONInput(path, loaderMetadataLimit)
	if err != nil {
		var problem *configProblem
		if errors.As(err, &problem) {
			return nil, &loaderJobFault{problem.Code, problem.Message, problem.ExitCode}
		}
		return nil, nil
	}
	return inspectLoaderJob(raw, normalize)
}

func loaderContextCommand(args []string, verifyInputs bool, w io.Writer) int {
	job, fault := readCheckedLoader(args[0], verifyInputs)
	if fault != nil {
		return commandError(fault.Code, fault.Message, fault.Exit)
	}
	if job == nil {
		return loaderContextCompatibility
	}
	if verifyInputs {
		var problem string
		if len(args) > 1 && args[1] != "" {
			manifest, ok := loaderMetadata(args[1])
			if !ok {
				return loaderContextCompatibility
			}
			var handled bool
			handled, problem = checkPreparedManifest(manifest, job.prepared)
			if !handled {
				return loaderContextCompatibility
			}
		}
		if job.inputRoot == "" {
			return loaderContextCompatibility
		}
		base, err := filepath.Abs(job.inputRoot)
		if err != nil {
			return commandError("INPUT_UNREADABLE", err.Error(), 2)
		}
		if f := verifyArtifactSet(context.Background(), base, job.inputs); f != nil {
			return commandError("SF100_PROTOCOL_INVALID", f.Message, 2)
		}
		if problem != "" {
			return commandError("LOADER_CONTEXT", problem, 2)
		}
	}
	if !verifyInputs && len(args) > 1 {
		p, err := job.launch(args[1])
		if err != nil {
			return loaderContextCompatibility
		}
		job.Launch = &p
	}

	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(job); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}
