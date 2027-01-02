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
	"os"
)

func fixtureDigest(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func verifyFixtureFiles(ctx context.Context, components [][]controllerFile) error {
	for _, files := range components {
		for _, file := range files {
			digest, _, err := fileDigestContext(ctx, file.Path)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return checkpointFault("COMPONENT_UNAVAILABLE", "Tracked file is unavailable: "+file.Path, 3)
			}
			if digest != file.SHA256 {
				return checkpointFault("COMPONENT_CHANGED", "Tracked file changed: "+file.Path+"; compile a new plan", 5)
			}
		}
	}
	return nil
}

// verifyPlan also accepts in-memory JS objects. Defer only non-string or
// non-array filesystem arguments to its runtime before reading any file.
func fixtureFileGroups(content []byte) ([][]controllerFile, bool) {
	var plan map[string]json.RawMessage
	if json.Unmarshal(content, &plan) != nil {
		return nil, false
	}
	var groups [][]controllerFile
	for _, role := range []string{"executor", "analyzer"} {
		var component map[string]json.RawMessage
		if json.Unmarshal(plan[role], &component) != nil {
			return nil, false
		}
		entries := component["files"]
		var rows []map[string]json.RawMessage
		if len(entries) == 0 || entries[0] != '[' || json.Unmarshal(entries, &rows) != nil {
			return nil, false
		}
		files := make([]controllerFile, 0, len(rows))
		for _, row := range rows {
			var file controllerFile
			path, hash := row["path"], row["sha256"]
			if len(path) == 0 || path[0] != '"' || unpairedJSONSurrogate(path) || json.Unmarshal(path, &file.Path) != nil ||
				len(hash) == 0 || hash[0] != '"' || json.Unmarshal(hash, &file.SHA256) != nil {
				return nil, false
			}
			files = append(files, file)
		}
		groups = append(groups, files)
	}
	return groups, true
}

func verifyFixtureSDK() int {
	in := json.NewDecoder(os.Stdin)
	var req struct {
		Canonical string
		Digest    *string
	}
	if in.Decode(&req) != nil {
		return commandError("INTERNAL_ERROR", "Invalid fixture verification request", 6)
	}
	content := []byte(req.Canonical)
	if req.Digest == nil || fixtureDigest(content) != *req.Digest {
		return commandError("PLAN_DIGEST_MISMATCH", "Frozen plan was modified", 5)
	}
	groups, ok := fixtureFileGroups(content)
	if !ok {
		return output("plan.verify", map[string]bool{"compatibility": true}, false)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	if err := verifyFixtureFiles(ctx, groups); err != nil {
		return commandOutcome(err)
	}
	return output("plan.verify", map[string]bool{"verified": true}, false)
}
