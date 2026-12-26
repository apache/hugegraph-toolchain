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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSchemaDispatchRequiresDurableIntentAndConfirmedReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.groovy")
	schema := []byte("g.schema()")
	if err := os.WriteFile(path, schema, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		stage, fail string
		steps       []string
		wantError   bool
	}{
		{"new", "", []string{"new", "hgbench-empty-v1", "schema-dispatched", "hgbench-schema-v1", "loading"}, false},
		{"new", "new", []string{"new"}, true},
		{"new", "hgbench-empty-v1", []string{"new", "hgbench-empty-v1"}, true},
		{"new", "digest", []string{"new", "hgbench-empty-v1"}, true},
		{"new", "schema-dispatched", []string{"new", "hgbench-empty-v1", "schema-dispatched"}, true},
		{"new", "hgbench-schema-v1", []string{"new", "hgbench-empty-v1", "schema-dispatched", "hgbench-schema-v1"}, true},
		{"schema-dispatched", "", nil, true},
		{"loading", "", nil, false},
	} {
		t.Run(tt.stage+"/"+tt.fail, func(t *testing.T) {
			plan := graphSchemaPlan{tt.stage, path, fmt.Sprintf("%x", sha256.Sum256(schema))}
			if tt.fail == "digest" {
				plan.SchemaDigest = ""
			}
			var calls []string
			call := func(step string) error {
				calls = append(calls, step)
				if step == tt.fail {
					return errors.New("injected failure")
				}
				return nil
			}
			err := plan.prepare(call, func(script, expected string) error {
				if expected == "hgbench-schema-v1" && !strings.Contains(script, string(schema)) {
					t.Fatal("missing bound schema")
				}
				return call(expected)
			})
			if (err != nil) != tt.wantError || !slices.Equal(calls, tt.steps) {
				t.Fatalf("calls=%v error=%v", calls, err)
			}
		})
	}
}
