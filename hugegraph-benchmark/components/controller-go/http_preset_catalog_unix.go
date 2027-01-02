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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"unicode/utf8"
)

var httpPresetIDs = []string{"quick", "standard", "full"}

type httpPresetRow struct {
	Definition json.RawMessage `json:"definition"`
	SHA256     string          `json:"sha256"`
}
type httpPresetCatalog struct {
	Presets       []httpPresetRow `json:"presets"`
	CatalogSHA256 string          `json:"catalogSha256"`
}

func presetInput(path string) ([]byte, string, error) {
	raw, sum, err := readPhysicalPlanInput(path)
	if _, ok := err.(presetFileError); ok {
		return nil, "", errProtocolCompatibility
	}
	return raw, sum, err
}

func readPhysicalPlanInput(path string) ([]byte, string, error) {
	const limit = 8 << 20
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, "", presetFileError{artifactIO("open", path, err)}
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, "", presetFileError{artifactIO("fstat", path, err)}
	}
	if !before.Mode().IsRegular() || before.Size() > limit {
		fault := checkpointFault("HTTP_PRESET_INPUT_TYPE", "Use a bounded regular JSON file", 2)
		fault.Details, _ = jsJSON(struct {
			Path string `json:"path"`
			Cap  int    `json:"cap"`
		}{path, limit})
		return nil, "", fault
	}
	raw, err := io.ReadAll(io.LimitReader(f, before.Size()+1))
	after, statErr := f.Stat()
	if err != nil {
		return nil, "", presetFileError{artifactIO("read", path, err)}
	}
	if statErr != nil {
		return nil, "", presetFileError{artifactIO("fstat", path, statErr)}
	}
	if int64(len(raw)) != before.Size() || !sameAckFile(before, after) {
		fault := checkpointFault("HTTP_PRESET_INPUT_CHANGED", "Input changed while it was read", 2)
		fault.Details, _ = jsJSON(map[string]string{"path": path})
		return nil, "", fault
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}

func readHTTPPresetCatalog(dist string, contracts map[string]json.RawMessage) (httpPresetCatalog, error) {
	root := filepath.Join(filepath.Dir(dist), "presets", "http-v0.1.0")
	var result httpPresetCatalog
	raw, digest, err := presetInput(filepath.Join(root, "catalog.json"))
	if err != nil {
		return result, err
	}
	var catalog map[string]any
	if !utf8.Valid(raw) || json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), &catalog) != nil || len(catalog) != 4 || catalog["kind"] != "http-preset-catalog" || catalog["schemaVersion"] != 1.0 || catalog["version"] != "0.1.0" {
		return result, errProtocolCompatibility
	}
	files, _ := catalog["files"].([]any)
	if len(files) != len(httpPresetIDs) {
		return result, errProtocolCompatibility
	}
	expected := make([]string, len(httpPresetIDs))
	for i, id := range httpPresetIDs {
		entry, _ := files[i].(map[string]any)
		sha, _ := entry["sha256"].(string)
		if len(entry) != 3 || entry["id"] != id || entry["path"] != id+".json" || !digestPattern.MatchString(sha) {
			return result, errProtocolCompatibility
		}
		expected[i] = sha
	}
	result.CatalogSHA256 = digest
	for i, id := range httpPresetIDs {
		raw, actual, err := presetInput(filepath.Join(root, id+".json"))
		if err != nil {
			return result, err
		}
		if actual != expected[i] {
			fault := checkpointFault("HTTP_PRESET_CATALOG_CHANGED", "Versioned preset bytes differ from the catalog", 2)
			fault.Details, _ = jsJSON(map[string]string{"id": id})
			return result, fault
		}
		raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
		if !utf8.Valid(raw) || !json.Valid(raw) || escapedSurrogate.Match(raw) {
			return result, errProtocolCompatibility
		}
		definition, err := normalizeConfig(contracts, "http-preset-definition", raw)
		if err != nil {
			return result, errProtocolCompatibility
		}
		var fields map[string]any
		if json.Unmarshal(definition, &fields) != nil || fields["id"] != id || fields["version"] != catalog["version"] || fields["planImplemented"] != (fields["workload"] != nil && fields["analysis"] != nil && fields["lifecycleBudgets"] != nil && fields["blockIds"] != nil) {
			return result, errProtocolCompatibility
		}
		result.Presets = append(result.Presets, httpPresetRow{definition, actual})
	}
	return result, nil
}

func httpPresetCatalogSDK(dist string) int {
	data, err := readHTTPPresetCatalog(dist, installedConfigContracts(dist))
	if errors.Is(err, errProtocolCompatibility) {
		return output("http.preset.catalog", nil, false)
	}
	if err != nil {
		return commandOutcome(err)
	}
	return output("http.preset.catalog", data, false)
}

func httpPresetCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	if a.Path == "http preset report" {
		return presetReportCommand(a, dist, contracts, pretty)
	}
	if a.Path == "http preset plan" {
		return presetPlanCommand(a, dist, contracts, pretty)
	}
	if a.Path == "http preset verify" {
		return presetVerifyCommand(a, dist, contracts, pretty)
	}
	if a.Path != "http preset list" && a.Path != "http preset show" {
		return 0, false
	}
	data, err := readHTTPPresetCatalog(dist, contracts)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandOutcome(err), true
	}
	summaries := make([]json.RawMessage, 0, len(data.Presets))
	for i, entry := range data.Presets {
		definition, _ := readGraphState(entry.Definition)
		if a.Path == "http preset show" {
			if a.Args[0] != httpPresetIDs[i] {
				continue
			}
			definition.set("definitionSha256", entry.SHA256)
			definition.set("catalogSha256", data.CatalogSHA256)
			definition.set("executionReady", false)
			definition.set("statisticsAccepted", false)
			definition.set("performanceAccepted", false)
			return output("http.preset.show", definition.wire(), pretty), true
		}
		row := &graphState{indices: map[string]int{}}
		for _, key := range []string{"id", "version", "scope", "planImplemented", "realExecutionValidated", "engineeringTargetMilliseconds", "design"} {
			row.set(key, definition.get(key))
		}
		row.set("definitionSha256", entry.SHA256)
		row.set("executionReady", false)
		summaries = append(summaries, row.wire())
	}
	if a.Path == "http preset show" {
		fields := &graphState{indices: map[string]int{}}
		fields.set("requested", a.Args[0])
		fields.set("available", httpPresetIDs)
		fields.set("suggestion", "hgbench http preset list")
		return detailedCommandError("HTTP_PRESET_UNKNOWN", "Unknown HTTP preset", 2, false, fields.wire()), true
	}
	result := struct {
		Version             string            `json:"version"`
		DefaultPreset       string            `json:"defaultPreset"`
		Presets             []json.RawMessage `json:"presets"`
		PerformanceAccepted bool              `json:"performanceAccepted"`
	}{"0.1.0", "quick", summaries, false}
	return output("http.preset.list", result, pretty), true
}
