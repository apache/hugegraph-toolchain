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
	"fmt"
	"maps"
	"reflect"
	"regexp"
)

var processNonce = regexp.MustCompile(`^[a-f0-9]{32}$`)

func validateObservedGoBinary(identity, spec map[string]any) string {
	if !matchesString(digestPattern, spec["sourceSha256"]) {
		return "unregistered source digest"
	}
	for _, key := range []string{"sha256", "goVersion", "goos", "goarch"} {
		if _, ok := spec[key].(string); !ok {
			return evidenceCompatibility
		}
	}
	if !evidenceFields(identity, map[string]any{
		"schemaVersion": 1.0, "kind": "hgbench-http-go-identity", "engine": "go-http-v1", "requestSchemaVersion": 2.0, "rawSchemaVersion": 2.0,
		"binarySha256": spec["sha256"], "sourceSha256": spec["sourceSha256"], "goVersion": spec["goVersion"], "goos": spec["goos"], "goarch": spec["goarch"],
	}) || !evidenceFields(evidenceChild(identity, "buildSettings"), map[string]any{"CGO_ENABLED": "0", "-trimpath": "true"}) {
		return "binary protocol/build identity differs"
	}
	return ""
}

// Both releases must bind the exact marker bytes retained for the same stage.
// The independent host observation is a separate part of performance acceptance.
func (r *runEvidenceReader) gates(ctx context.Context, name string, run, executor map[string]any) (string, error) {
	return checkIdentityGates(name, run, executor, func(path string, limit int64) (json.RawMessage, map[string]any, error) {
		return r.object(ctx, path, limit)
	})
}

func checkIdentityGates(name string, run, executor map[string]any, read func(string, int64) (json.RawMessage, map[string]any, error)) (string, error) {
	if !jsTruthy(run["processIdentityAfter"]) {
		return "declared live identity gate missing", nil
	}
	for _, stage := range []string{"ready", "finished"} {
		base := name + ".identity/" + stage
		raw, m, err := read(base+".json", 65536)
		if err != nil {
			return "", err
		}
		_, release, err := read(base+"-release.json", 4096)
		if err != nil {
			return "", err
		}
		if !evidenceFields(m, map[string]any{"schemaVersion": 1.0, "kind": "http-go-live-process-marker", "id": run["id"], "stage": stage, "performanceAccepted": false}) {
			return "identity marker differs", nil
		}
		if !matchesString(processNonce, m["nonce"]) {
			if _, coerced := m["nonce"].([]any); coerced {
				return evidenceCompatibility, nil
			}
			return "identity marker differs", nil
		}
		if code := validateObservedGoBinary(evidenceChild(m, "binary"), evidenceChild(executor, "binary")); code != "" {
			return code, nil
		}
		expected := evidenceChild(run, "phaseClock")
		if expected == nil {
			return evidenceCompatibility, nil
		}
		if stage == "finished" {
			expected = maps.Clone(expected)
			expected["process"] = run["processIdentityAfter"]
		}
		if !reflect.DeepEqual(m["clock"], expected) {
			return "identity gate clock differs from run", nil
		}
		if !evidenceFields(release, map[string]any{"schemaVersion": 1.0, "kind": "http-go-live-process-release", "id": run["id"], "stage": stage, "nonce": m["nonce"], "markerSha256": fmt.Sprintf("%x", sha256.Sum256(raw))}) {
			return "identity gate release differs", nil
		}
	}
	return "", nil
}
