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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
)

// Only inventory fields cross this boundary. A mapping may have arbitrary
// properties; the caller keeps the original row and uses the returned index.
type loaderMappingRow struct {
	Label, Path json.RawMessage
	Compression string
}
type loaderPlanShard struct {
	Category, SHA256, Bytes string
	ID, Label, Path         json.RawMessage
	Compressed              bool
	File                    *struct{ SHA256, Bytes string }
}
type loaderPlanInput struct {
	ConfigJSON string
	Prepared   string
	Mappings   map[string][]loaderMappingRow
	Shards     []loaderPlanShard
}
type shardBinding struct {
	Index     int    `json:"index"`
	RequestID string `json:"requestId,omitempty"`
	Error     string `json:"error,omitempty"`
}
type mappingKey struct{ category, label, path string }

func bindLoaderShards(r io.Reader, w io.Writer) error {
	var in loaderPlanInput
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return err
	}
	bindings, err := bindLoaderInventory(in)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(bindings)
}

func bindLoaderInventory(in loaderPlanInput) ([]shardBinding, error) {
	byInput := map[mappingKey]int{}
	for category, rows := range in.Mappings {
		for i, row := range rows {
			k := mappingKey{category, string(row.Label), string(row.Path)}
			if _, exists := byInput[k]; exists {
				byInput[k] = -1
			} else {
				byInput[k] = i
			}
		}
	}
	bindings := make([]shardBinding, len(in.Shards))
	// The canonical v1 config is identical across shards. Keep raw JSON
	// string tokens so JS escape spelling and lone UTF-16 surrogates survive.
	prefix := append([]byte(`{"config":`), in.ConfigJSON...)
	prepared, err := jsJSON(in.Prepared)
	if err != nil {
		return nil, err
	}
	prefix = append(prefix, `,"prepared":`...)
	prefix = append(prefix, prepared...)
	prefix = append(prefix, `,"shard":`...)
	for i, s := range in.Shards {
		b := &bindings[i]
		idx, ok := byInput[mappingKey{s.Category, string(s.Label), string(s.Path)}]
		if !ok || idx < 0 || s.File == nil || s.File.SHA256 != s.SHA256 || s.File.Bytes != s.Bytes {
			b.Error = "Shard/mapping/file inventory mismatch"
			continue
		}
		if (in.Mappings[s.Category][idx].Compression == "GZIP") != s.Compressed {
			b.Error = "Compression requires matching frozen expanded content identity"
			continue
		}
		h := sha256.New()
		h.Write(prefix)
		h.Write(s.ID)
		h.Write([]byte{'}'})
		b.Index = idx
		b.RequestID = "load-" + hex.EncodeToString(h.Sum(nil)[:16])
	}
	return bindings, nil
}
