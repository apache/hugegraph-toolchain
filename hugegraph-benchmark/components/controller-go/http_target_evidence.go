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
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// Bind the operator's declarations and graph reference to the files already
// hashed in this inventory. Paths inside the declarations belong to the
// original deployment; only target/<index>.json is opened during replay.
func (r *runEvidenceReader) target(ctx context.Context) error {
	if err := r.loadProfile(ctx); err != nil {
		return err
	}
	_, target, err := r.object(ctx, "target-evidence.json", 8<<20)
	if err != nil {
		return err
	}
	files, ok := target["files"].([]any)
	if target["schemaVersion"] != 1.0 || target["kind"] != "operator-supplied-target-evidence" || !ok || len(files) > 32 {
		return errors.New("Target evidence declaration differs from profile")
	}
	declared := evidenceChild(r.profile, "target")
	if declared == nil {
		return errProtocolCompatibility
	}
	paths := make([]any, 0, len(files))
	for _, v := range files {
		f, ok := v.(map[string]any)
		if !ok {
			return errProtocolCompatibility
		}
		paths = append(paths, f["path"])
	}
	if !reflect.DeepEqual(paths, declared["evidenceFiles"]) {
		return errors.New("Target evidence declaration differs from profile")
	}
	for k := range r.inventory.unfinished {
		if strings.HasPrefix(k, "target/") {
			return errProtocolCompatibility
		}
	}
	count := 0
	for k := range r.inventory.members {
		if strings.HasPrefix(k, "target/") {
			count++
		}
	}
	if count != len(files) {
		return errors.New("Target attachment inventory differs")
	}
	for i := range files {
		if _, ok := r.inventory.members[fmt.Sprintf("target/%d.json", i)]; !ok {
			return errors.New("Target attachment inventory differs")
		}
	}
	var bytes int64
	indices := map[string]string{}
	for i, v := range files {
		f := v.(map[string]any)
		name := fmt.Sprintf("target/%d.json", i)
		fact := r.inventory.members[name]
		if !nonemptyString(f["path"]) || !withinInt(f["bytes"], 0, 8<<20) || !matchesString(digestPattern, f["sha256"]) || f["sha256"] != fact.SHA256 || f["bytes"] != float64(fact.Bytes) {
			return errors.New("Target attachment identity differs")
		}
		bytes += fact.Bytes
		if _, seen := indices[fact.SHA256]; !seen {
			indices[fact.SHA256] = name
		}
	}
	if bytes > 32<<20 {
		return errors.New("Target attachment budget exceeded")
	}
	cases, ok := r.profile["cases"].([]any)
	if !ok {
		return errProtocolCompatibility
	}
	graph := evidenceChild(r.profile, "graph")
	if jsTruthy(r.profile["graph"]) {
		if graph == nil {
			return errProtocolCompatibility
		}
		if r.profile["schemaVersion"] != 2.0 || evidenceChild(r.profile, "executor")["engine"] != "go-http-v1" || jsTruthy(r.profile["benchmark"]) {
			return errors.New("Invalid graph execution binding")
		}
	}
	for _, v := range cases {
		c, ok := v.(map[string]any)
		if !ok {
			return errProtocolCompatibility
		}
		if graph != nil {
			pool, ok := c["requestPool"].([]any)
			if !ok && jsTruthy(c["requestPool"]) {
				return errProtocolCompatibility
			}
			if len(pool) == 0 {
				return errors.New("Invalid graph execution binding")
			}
		} else if jsTruthy(c["requestPool"]) {
			return errors.New("Unbound graph parameter pool")
		}
	}
	if graph == nil {
		return nil
	}
	ref := evidenceChild(graph, "reference")
	if ref == nil {
		return errProtocolCompatibility
	}
	refDigest, _ := ref["artifactSha256"].(string)
	reference, ok := indices[refDigest]
	if !ok {
		return errors.New("Missing original independent graph reference export")
	}
	if jsTruthy(graph["imported"]) {
		imported := evidenceChild(graph, "imported")
		if imported == nil {
			return errProtocolCompatibility
		}
		digest, _ := imported["artifactSha256"].(string)
		snapshot, ok := indices[digest]
		if !ok {
			return errors.New("Missing original graph import snapshot")
		}
		_, actual, err := r.object(ctx, snapshot, 1<<20)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(actual, imported["snapshot"]) {
			return errors.New("Graph import snapshot differs from frozen target attachment")
		}
	}
	_, original, err := r.object(ctx, reference, 3<<20)
	if err != nil {
		return err
	}
	dataset, actualPresent := original["dataset"]
	expected, expectedPresent := graph["dataset"]
	if original["kind"] != "graph-query-reference" || original["origin"] != "independent-csv" || actualPresent != expectedPresent || !reflect.DeepEqual(dataset, expected) {
		return errors.New("Original graph reference identity differs")
	}
	return nil
}
