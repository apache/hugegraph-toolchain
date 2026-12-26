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
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
)

// Resume reads one acknowledgement per already-completed shard. The full log
// and shard checks were performed when that acknowledgement was produced.
type importPrefixEntry struct {
	Digest  string
	Request json.RawMessage
}

func verifyImportPrefix(directory string, r io.Reader, w io.Writer) int {
	var entries []importPrefixEntry
	if err := json.NewDecoder(r).Decode(&entries); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	checked, err := checkImportPrefix(directory, entries)
	if err != nil {
		return loaderPlanError(err)
	}
	if err := json.NewEncoder(w).Encode(checked); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	return 0
}
func checkImportPrefix(directory string, entries []importPrefixEntry) (int, error) {
	checked := 0
	for i, entry := range entries {
		path := filepath.Join(directory, fmt.Sprintf("shard-%06d", i), "ack.json")
		raw, ok := readProtocolMetadata(path, 8<<20)
		var ack, request map[string]any
		if !ok || escapedSurrogate.Match(entry.Request) || json.Unmarshal(raw, &ack) != nil || ack == nil ||
			json.Unmarshal(entry.Request, &request) != nil || !plainConfig(ack) || !plainConfig(request) {
			break
		}
		shard, ok := request["shard"].(map[string]any)
		records, okCount := shard["records"].(string)
		if !ok || !okCount {
			break
		}
		ad, err := valueDigest(ack)
		if err != nil {
			break
		}
		rd, err := valueDigest(request)
		if err != nil {
			break
		}
		if ad != entry.Digest || ack["requestDigest"] != rd || ack["records"] != records {
			return checked, planFault("GRAPH_IMPORT_STATE", "A committed acknowledgement changed; no write was replayed")
		}
		checked++
	}
	return checked, nil
}
