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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unicode/utf8"
)

type configNext struct {
	Kind string   `json:"kind"`
	Argv []string `json:"argv"`
}

type inspectedConfig struct {
	sourceSHA256 string
	config       httpConfig
	Profile      json.RawMessage `json:"profile"`
	Suite        *httpSuite      `json:"suite"`
}
type httpBinaryInspection struct {
	Binary   json.RawMessage `json:"binary"`
	Identity json.RawMessage `json:"identity"`
	Executed bool            `json:"executed"`
	Scope    string          `json:"scope"`
}

type generatedConfig struct {
	Profile  json.RawMessage `json:"profile"`
	File     string          `json:"file"`
	Written  bool            `json:"written"`
	Executed bool            `json:"executed"`
	Accepted bool            `json:"performanceAccepted"`
}

// Node resolves relative configuration paths against the physical working
// directory while retaining any symlinks explicitly named in the argument.
func configAbs(name string) (string, error) {
	if needsDriveContext(name) {
		return "", errProtocolCompatibility
	}
	if filepath.IsAbs(name) {
		return filepath.Clean(name), nil
	}
	cwd, err := filepath.Abs(".")
	if err != nil {
		return "", err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, name), nil
}

func jsonInputFileError(op, path string, err error) error {
	fault := artifactIO(op, path, err)
	if fault.Code == "UNKNOWN" {
		return errProtocolCompatibility
	}
	return invalidConfig("INPUT_UNREADABLE", fmt.Sprintf("Cannot read JSON: %s: %s", path, loaderFileDiagnostic(fault)))
}

// Public JSON inputs keep the caller's spelling in diagnostics. Parse schema
// details at the owning command so historical UTF-16 documents reach its v1 reader.
func publicJSONFile(path string, maxBytes int64) (json.RawMessage, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, jsonInputFileError("stat", path, err)
	}
	if info.Size() > maxBytes {
		return nil, invalidConfig("INPUT_TOO_LARGE", fmt.Sprintf("File exceeds %d bytes", maxBytes))
	}
	if !info.Mode().IsRegular() {
		return nil, errProtocolCompatibility
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(b)) > maxBytes || !utf8.Valid(b) {
		return nil, errProtocolCompatibility
	}
	if !json.Valid(b) {
		if message := jsonDiagnostic(b); message != "" {
			return nil, invalidConfig("INPUT_UNREADABLE", "Cannot read JSON: "+path+": SyntaxError: "+message)
		}
		return nil, errProtocolCompatibility
	}
	return b, nil
}

func configFile(path string, maxBytes int64) (json.RawMessage, error) {
	raw, err := publicJSONFile(path, maxBytes)
	if err == nil && escapedSurrogate.Match(raw) {
		return nil, errProtocolCompatibility
	}
	return raw, err
}

func publicPlanFile(path string) (json.RawMessage, error) {
	raw, err := publicJSONFile(path, 8<<20)
	return bytes.TrimSpace(raw), err
}

// Known filesystem and size failures already have the published CLI diagnostic.
func publicPlanReadError(err error) (int, bool) {
	var p *configProblem
	if !errors.As(err, &p) {
		return 0, false
	}
	return commandOutcome(p), true
}

func installedConfigContracts(dist string) map[string]json.RawMessage {
	var c struct{ Contracts map[string]json.RawMessage }
	raw, err := os.ReadFile(filepath.Join(dist, "command-catalog.json"))
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return nil
	}
	return c.Contracts
}

func normalizeConfig(contracts map[string]json.RawMessage, name string, raw json.RawMessage) (json.RawMessage, error) {
	r, ok := readConfigRule(contracts[name])
	if !ok {
		return nil, errProtocolCompatibility
	}
	v, ok := r.normalize(bytes.TrimSpace(raw), r.Defs, 0)
	if !ok {
		return nil, errProtocolCompatibility
	}
	return v, nil
}

func normalizeConfigFile(contracts map[string]json.RawMessage, name string, raw json.RawMessage, file string) (json.RawMessage, error) {
	wire, err := normalizeConfig(contracts, name, raw)
	if errors.Is(err, errProtocolCompatibility) {
		return nil, schemaDiagnostic(file, raw, contracts, name)
	}
	return wire, err
}

func configSuite(dist string) (*httpSuite, error) {
	return configSuiteFor(dist, "")
}

// Resolve installed bundles by exact digest, never by a user-supplied path.
func httpSuiteDir(root, digest string) string {
	if digest == "23ccedd3cec1ae3c58a0a847019255a213ff70e6f7aa6c116217e97ccf492c23" {
		return filepath.Join(root, "benchmarks", "http-serving-v0.1-draft.1")
	}
	return filepath.Join(root, "benchmarks", "http-serving-v0.1")
}

func configSuiteFor(dist, digest string) (*httpSuite, error) {
	s, err := materializeHTTPSuite(httpSuiteDir(filepath.Dir(dist), digest))
	if err == nil || errors.Is(err, errProtocolCompatibility) {
		return s, err
	}
	return nil, suiteConfigProblem(err)
}
func suiteConfigProblem(err error) *configProblem {
	diag, _ := jsJSON(struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}{false, "Error: " + err.Error()})
	details, _ := jsJSON(map[string]any{"diagnostic": string(diag) + "\n"})
	return &configProblem{"HTTP_SUITE_INVALID", "HTTP suite integrity/answer verification failed", 2, details}
}

func inspectConfig(dist string, contracts map[string]json.RawMessage, file string, v1Only bool) (*inspectedConfig, error) {
	raw, err := configFile(file, 4<<20)
	if err != nil {
		return nil, err
	}
	return inspectConfigBytes(dist, contracts, raw, v1Only, file)
}

func inspectConfigBytes(dist string, contracts map[string]json.RawMessage, raw json.RawMessage, v1Only bool, file string) (*inspectedConfig, error) {
	var spec struct {
		Version int `json:"schemaVersion"`
	}
	diagnose := func() error {
		if v1Only {
			return schemaDiagnostic(file, raw, contracts, "http-profile")
		}
		return schemaDiagnostic(file, raw, contracts, "http-profile", "http-go-profile")
	}
	if json.Unmarshal(raw, &spec) != nil {
		return nil, diagnose()
	}
	name := "http-profile"
	if !v1Only && spec.Version == 2 {
		name = "http-go-profile"
	}
	wire, err := normalizeConfig(contracts, name, raw)
	if err != nil {
		return nil, diagnose()
	}
	var p httpConfig
	if json.Unmarshal(wire, &p) != nil {
		return nil, errProtocolCompatibility
	}
	if err = p.validate(wire, true); err != nil {
		return nil, err
	}
	result := &inspectedConfig{Profile: wire, config: p, sourceSHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
	if p.Benchmark != nil {
		result.Suite, err = configSuiteFor(dist, p.Benchmark.BundleSha256)
		if err == nil {
			err = p.verifySuite(result.Suite)
		}
	}
	return result, err
}

func generateConfig(dist string, contracts map[string]json.RawMessage, file, out string, dry bool) (*generatedConfig, error) {
	raw, err := configFile(file, 8<<20)
	if err != nil {
		return nil, err
	}
	settings, err := normalizeConfigFile(contracts, "http-suite-settings", raw, file)
	if err != nil {
		return nil, err
	}
	var op struct {
		CaseIDs         []string
		Purpose         string
		TraversalSource string
		ClockReference  *configClock
		Target          struct{ EvidenceFiles []string }
	}
	if json.Unmarshal(settings, &op) != nil || !configClockShape(op.ClockReference) {
		return nil, errProtocolCompatibility
	}
	s, err := configSuite(dist)
	if err != nil {
		return nil, err
	}
	selected := make(map[string]bool, len(op.CaseIDs))
	for _, id := range op.CaseIDs {
		if selected[id] {
			return nil, invalidConfig("HTTP_DUPLICATE_ID", "Case IDs must be unique")
		}
		selected[id] = true
	}
	known := map[string]suiteCase{}
	for _, c := range s.Cases {
		known[c.ID] = c
	}
	cases := make([]suiteCase, 0, len(selected))
	for _, id := range op.CaseIDs {
		c, ok := known[id]
		if !ok {
			return nil, invalidConfig("HTTP_SUITE_CASE_UNKNOWN", "Unknown HTTP case: "+id)
		}
		c.Body, err = httpCaseBody(c.Body, op.TraversalSource)
		if err != nil {
			return nil, err
		}
		cases = append(cases, c)
	}
	input, err := configAbs(file)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	for i, p := range op.Target.EvidenceFiles {
		path, err := resolveLoaderPath(filepath.Dir(input), p)
		if err != nil {
			return nil, err
		}
		op.Target.EvidenceFiles[i] = path
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(settings, &fields) != nil {
		return nil, errProtocolCompatibility
	}
	delete(fields, "caseIds")
	delete(fields, "purpose")
	delete(fields, "traversalSource")
	target, err := readGraphState(fields["target"])
	if err != nil {
		return nil, errProtocolCompatibility
	}
	target.set("evidenceFiles", op.Target.EvidenceFiles)
	fields["target"] = target.wire()
	fields["kind"] = json.RawMessage(`"http-benchmark-profile"`)
	fields["serviceChecks"] = json.RawMessage("true")
	fields["cases"], _ = jsJSON(cases)
	coverage := "subset"
	if len(selected) == len(s.Cases) {
		coverage = "full"
	}
	binding := map[string]any{"suiteId": s.ID, "version": s.Version, "bundleSha256": s.SHA, "caseIds": op.CaseIDs, "coverage": coverage, "purpose": op.Purpose}
	if op.TraversalSource != "" {
		binding["traversalSource"] = op.TraversalSource
	}
	fields["benchmark"], _ = jsJSON(binding)
	inputProfile, err := jsJSON(fields)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	wire, err := normalizeConfig(contracts, "http-profile", inputProfile)
	if err != nil {
		return nil, err
	}
	var p httpConfig
	if json.Unmarshal(wire, &p) != nil {
		return nil, errProtocolCompatibility
	}
	if err = p.validate(wire, false); err != nil {
		return nil, err
	}
	if err = p.verifySuite(s); err != nil {
		return nil, err
	}
	path, err := configAbs(out)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	if !dry {
		if err = publishConfig(path, wire); err != nil {
			return nil, err
		}
	}
	return &generatedConfig{Profile: wire, File: path, Written: !dry}, nil
}

// Publish a complete 0600 profile with create-only semantics, including when
// two generators race for one output. Compatibility fallback precedes publication.
func publishConfig(path string, wire json.RawMessage) error {
	err := publishNewHTTPConfig(path, wire)
	if errors.Is(err, os.ErrExist) {
		return &configProblem{Code: "HTTP_PROFILE_EXISTS", Message: "Output profile exists; choose a new path", ExitCode: 4}
	}
	if err != nil {
		return errProtocolCompatibility
	}
	return nil
}

func prettyHTTPDocument(wire json.RawMessage) ([]byte, error) {
	var body bytes.Buffer
	if err := json.Indent(&body, wire, "", "  "); err != nil {
		return nil, err
	}
	body.WriteByte('\n')
	return body.Bytes(), nil
}

func publishNewHTTPConfig(path string, wire json.RawMessage) error {
	body, err := prettyHTTPDocument(wire)
	if err != nil {
		return err
	}
	return publishNewHTTPFile(path, body)
}

func publishNewHTTPFile(path string, body []byte) error {
	if _, err := os.Lstat(path); err == nil {
		return syscall.EEXIST
	}
	tmp, err := writeSyncedTemp(filepath.Dir(path), bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Link(tmp, path)
}

func configCommand(dist string, contracts map[string]json.RawMessage, action string, args []string, dry, pretty, internal bool) (int, bool) {
	var data any
	var err error
	next := []any{}
	command := "http.validate"
	if action == "engine" && len(args) == 1 {
		command = "http.engine.inspect"
		data, err = inspectHTTPBinary(context.Background(), args[0])
	} else if action == "generate" && len(args) == 2 {
		command = "http.generate"
		var g *generatedConfig
		g, err = generateConfig(dist, contracts, args[0], args[1], dry)
		if err == nil {
			data = g
			source, _ := configAbs(args[0])
			if dry {
				next = append(next, configNext{"write", []string{"hgbench", "http", "generate", source, "--out", g.File}})
			} else {
				next = append(next, configNext{"read", []string{"hgbench", "http", "validate", g.File}})
			}
		}
	} else if len(args) == 1 && (action == "inspect" || action == "v1" || (internal && action == "inspect-source")) {
		var p *inspectedConfig
		p, err = inspectConfig(dist, contracts, args[0], action == "v1")
		if err == nil {
			if action == "inspect-source" {
				data = struct {
					*inspectedConfig
					InputSHA256 string `json:"inputSha256"`
				}{p, p.sourceSHA256}
			} else if internal {
				data = p
			} else {
				data = struct {
					Profile  json.RawMessage `json:"profile"`
					Executed bool            `json:"executed"`
				}{p.Profile, false}
			}
		}
	} else {
		return 6, true
	}
	return configCommandResult(command, data, next, err, pretty, internal)
}

// Source schema diagnostics are handled only when a native operation declined
// before publishing an output. Completed writes never return to an adapter.
func configCommandResult(command string, data any, next []any, err error, pretty, internal bool) (int, bool) {
	var problem *configProblem
	var file *artifactFault
	var pathError *os.PathError
	if (command == "http.engine.inspect" || command == "graph.prepare") && errors.As(err, &pathError) {
		file = artifactIO(pathError.Op, pathError.Path, pathError.Err)
	}
	handled := err == nil || errors.As(err, &problem) || file != nil
	if internal {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		reply := struct {
			Handled bool           `json:"handled"`
			Data    any            `json:"data,omitempty"`
			Error   *configProblem `json:"error,omitempty"`
			File    *artifactFault `json:"file,omitempty"`
		}{handled, data, problem, file}
		if enc.Encode(reply) != nil {
			return 6, true
		}
		return 0, true
	}
	if !handled {
		return 0, false
	}
	if file != nil {
		return commandError("INTERNAL_ERROR", loaderFileDiagnostic(file), 6), true
	}
	if problem != nil {
		return detailedCommandError(problem.Code, problem.Message, problem.ExitCode, false, problem.Details), true
	}
	return outputNext(command, data, pretty, next), true
}
