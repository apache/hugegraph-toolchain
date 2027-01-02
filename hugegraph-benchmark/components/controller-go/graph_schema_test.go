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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const testInventory = `{"schemaVersion":1,"schema":{
 "propertyKeys":{"email":{"dataType":"TEXT","cardinality":"SET"}},
 "vertexLabels":{"person":{"idStrategy":"CUSTOMIZE_STRING","properties":["email"],"nullableKeys":["email"]}},
 "edgeLabels":{"knows":{"sourceLabel":"person","targetLabel":"person","properties":["edgeKey"],"nullableKeys":[],"frequency":"MULTIPLE","sortKeys":["edgeKey"]}},
 "indexLabels":{}}}`

func TestSchemaDispatchRequiresDurableIntentAndConfirmedReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), graphInventory)
	if err := os.WriteFile(path, []byte(testInventory), 0600); err != nil {
		t.Fatal(err)
	}
	steps := []string{"new", "/schema", "/graph/vertices?limit=1", "/graph/edges?limit=1", "schema-dispatched", "/schema/propertykeys", "/schema/vertexlabels", "/schema/edgelabels", "loading"}
	for i, fail := range append(slices.Clone(steps), "success", "digest", "wrong-name", "task-pending", "schema-dispatched-resume", "loaded") {
		t.Run(fail, func(t *testing.T) {
			plan := graphSchemaPlan{"new", path, fmt.Sprintf("%x", sha256.Sum256([]byte(testInventory)))}
			want := min(i+1, len(steps))
			switch fail {
			case "digest":
				plan.InventoryDigest = ""
				want = 0
			case "schema-dispatched-resume":
				plan.Stage = "schema-dispatched"
				want = 0
			case "loaded":
				plan.Stage = "loading"
				want = 0
			case "wrong-name", "task-pending":
				want = 6
			}
			var calls []string
			call := func(s string) error {
				calls = append(calls, s)
				if s == fail {
					return errors.New("injected failure")
				}
				return nil
			}
			err := plan.prepare(call, func(req schemaRequest) ([]byte, error) {
				if err := call(req.Path); err != nil {
					return nil, err
				}
				switch req.Path {
				case "/schema":
					return []byte(`{"propertykeys":[],"vertexlabels":[],"edgelabels":[],"indexlabels":[]}`), nil
				case "/graph/vertices?limit=1":
					return []byte(`{"vertices":[]}`), nil
				case "/graph/edges?limit=1":
					return []byte(`{"edges":[]}`), nil
				case "/schema/propertykeys":
					if req.Body["data_type"] != "TEXT" || req.Body["cardinality"] != "SET" {
						t.Fatal(req.Body)
					}
					if fail == "wrong-name" {
						return []byte(`{"name":"other"}`), nil
					}
					if fail == "task-pending" {
						return []byte(`{"property_key":{"name":"email"},"task_id":2}`), nil
					}
					return []byte(`{"property_key":{"name":"email"},"task_id":0}`), nil
				case "/schema/vertexlabels":
					if req.Body["id_strategy"] != "CUSTOMIZE_STRING" {
						t.Fatal(req.Body)
					}
				case "/schema/edgelabels":
					if req.Body["frequency"] != "MULTIPLE" || req.Body["source_label"] != "person" || req.Body["sort_keys"].([]any)[0] != "edgeKey" {
						t.Fatal(req.Body)
					}
				}
				return json.Marshal(req.Body)
			})
			if (err == nil) != (fail == "success" || fail == "loaded") || !slices.Equal(calls, steps[:want]) {
				t.Fatal(err, calls)
			}
		})
	}
}

func TestRejectPopulatedOrAmbiguousGraph(t *testing.T) {
	for _, raw := range []string{
		`{}`, `null`,
		`{"propertykeys":[],"vertexlabels":[],"edgelabels":[],"indexlabels":[{}]}`,
		`{"propertykeys":[],"vertexlabels":[],"edgelabels":[],"indexlabels":[],"vertices":null}`,
		`{"propertykeys":[],"vertexlabels":[],"edgelabels":[],"indexlabels":[],"vertices":[],"edges":[{}]}`,
	} {
		if checkEmptyGraph(func(schemaRequest) ([]byte, error) { return []byte(raw), nil }) == nil {
			t.Fatal(raw)
		}
	}
}
