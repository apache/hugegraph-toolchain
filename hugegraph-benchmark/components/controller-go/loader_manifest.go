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
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"unicode/utf8"
)

const loaderMetadataLimit = 32 << 20
const maxJSSafeInteger = 9007199254740991

var loaderCount = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

func loaderString(v any) bool { _, ok := v.(string); return ok }
func matchesString(pattern *regexp.Regexp, v any) bool {
	s, ok := v.(string)
	return ok && pattern.MatchString(s)
}

func loaderMetadata(path string) (json.RawMessage, bool) {
	return readProtocolMetadata(path, loaderMetadataLimit)
}

func readProtocolMetadata(path string, limit int) (json.RawMessage, bool) {
	raw, err := loaderJSONInput(path, limit)
	return raw, err == nil
}

func loaderJSONInput(path string, limit int) (json.RawMessage, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, jsonInputFileError("stat", path, err)
	}
	f, err := openEvidenceInput(resolved)
	if err != nil {
		return nil, jsonInputFileError("open", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errProtocolCompatibility
	}
	if info.Size() > int64(limit) {
		return nil, invalidConfig("INPUT_TOO_LARGE", fmt.Sprintf("File exceeds %d bytes", limit))
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(raw) > limit || escapedSurrogate.Match(raw) || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, errProtocolCompatibility
	}
	return raw, nil
}

func validShardEncoding(v any) bool {
	e, ok := objectFields(v, []string{"compression", "uncompressedBytes", "uncompressedSha256"}, nil)
	return ok && e["compression"] == "gzip" && matchesString(loaderCount, e["uncompressedBytes"]) && matchesString(digestPattern, e["uncompressedSha256"])
}

type preparedBinding struct {
	MappingDigest, ID, Path, Bytes, SHA256, Records string
	Encoding                                        any
}

type preparedShard struct {
	ID, Category, Label, Records string
	File                         protocolArtifact
	Encoding                     map[string]any
}
type preparedInventory struct {
	Scale, MappingDigest string
	Files                map[string]protocolArtifact
	Shards               []preparedShard
}

// Only contract fields enter the inventory and schema/converter digest.
// Preserve manifest order, including the first match when checking an old job.
func parsePreparedManifest(raw json.RawMessage) (*preparedInventory, bool) {
	var manifest map[string]any
	if json.Unmarshal(raw, &manifest) != nil {
		return nil, false
	}
	version := manifest["schemaVersion"]
	source, _ := manifest["sourceAsset"].(map[string]any)
	files, ok := manifest["files"].(map[string]any)
	shards, got := manifest["shards"].([]any)
	if (version != 1.0 && version != 2.0) || manifest["scope"] != "sharded-loader-input" ||
		!matchesString(digestPattern, manifest["sourceConverterSha256"]) || source["role"] != "initial" ||
		(source["scale"] != "1" && source["scale"] != "10" && source["scale"] != "100") ||
		!matchesString(digestPattern, source["sha256"]) || !ok || !got || len(shards) == 0 {
		return nil, false
	}
	mapping := map[string]any{"converter": manifest["sourceConverterSha256"]}
	inv := &preparedInventory{Scale: source["scale"].(string), Files: make(map[string]protocolArtifact, len(files)), Shards: make([]preparedShard, 0, len(shards))}
	for name, val := range files {
		fact, _ := val.(map[string]any)
		if name == "__proto__" || !matchesString(digestPattern, fact["sha256"]) ||
			!(matchesString(loaderCount, fact["bytes"]) || withinInt(fact["bytes"], 0, maxJSSafeInteger)) {
			return nil, false
		}
		size, ok := fact["bytes"].(string)
		if !ok {
			size = strconv.FormatInt(int64(fact["bytes"].(float64)), 10)
		}
		inv.Files[name] = protocolArtifact{name, fact["sha256"].(string), size}
		if name == "schema.groovy" {
			size := fact["bytes"]
			if n, ok := size.(float64); ok && n == 0 {
				size = 0
			}
			mapping["schema"] = map[string]any{"bytes": size, "sha256": fact["sha256"]}
		}
	}
	for _, val := range shards {
		s, _ := val.(map[string]any)
		if !loaderString(s["id"]) || (s["category"] != "vertices" && s["category"] != "edges") ||
			!loaderString(s["label"]) || !loaderString(s["path"]) || !matchesString(loaderCount, s["records"]) ||
			!matchesString(loaderCount, s["bytes"]) || !matchesString(digestPattern, s["sha256"]) {
			return nil, false
		}
		if encoding, present := s["encoding"]; present && (version != 2.0 || !validShardEncoding(encoding)) {
			return nil, false
		}
		enc, _ := s["encoding"].(map[string]any)
		inv.Shards = append(inv.Shards, preparedShard{
			ID: s["id"].(string), Category: s["category"].(string), Label: s["label"].(string),
			Records: s["records"].(string), File: protocolArtifact{s["path"].(string), s["sha256"].(string), s["bytes"].(string)}, Encoding: enc,
		})
	}
	var err error
	inv.MappingDigest, err = valueDigest(mapping)
	return inv, err == nil
}

func checkPreparedManifest(raw json.RawMessage, b preparedBinding) (handled bool, problem string) {
	inv, ok := parsePreparedManifest(raw)
	if !ok {
		return false, ""
	}
	if inv.MappingDigest != b.MappingDigest {
		return true, "Prepared manifest mapping differs from the frozen Loader target"
	}
	for _, shard := range inv.Shards {
		if shard.ID != b.ID {
			continue
		}
		left, _ := jsJSON(shard.Encoding)
		right, _ := jsJSON(b.Encoding)
		if shard.File == (protocolArtifact{b.Path, b.SHA256, b.Bytes}) && shard.Records == b.Records && bytes.Equal(left, right) {
			return true, ""
		}
		break
	}
	return true, "Loader job does not belong to this prepared manifest"
}
