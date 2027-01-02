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
	"io"
	"maps"
	"slices"
)

const graphInventory = "inventory.expected.json"

type graphSchemaPlan struct {
	Stage, InventoryPath, InventoryDigest string
}

// Only the prepared, digest-bound mapping determines the writes. Keep server
// paths fixed and send user schema names only as JSON fields.
type schemaRequest struct {
	Path string         `json:"path"`
	Body map[string]any `json:"body,omitempty"`
}
type schemaTransport func(schemaRequest) ([]byte, error)

func (p graphSchemaPlan) creates() ([]schemaRequest, error) {
	raw, ok := readProtocolMetadata(p.InventoryPath, graphReplyLimit)
	if !ok || fmt.Sprintf("%x", sha256.Sum256(raw)) != p.InventoryDigest {
		return nil, planFault("GRAPH_SCHEMA", "Missing or changed inventory.expected.json; check the prepared dataset")
	}
	var inventory struct {
		SchemaVersion int
		Schema        map[string]map[string]map[string]any
	}
	invalid := planFault("GRAPH_SCHEMA", "Invalid SNB schema inventory")
	if json.Unmarshal(raw, &inventory) != nil || inventory.SchemaVersion != 1 || len(inventory.Schema["indexLabels"]) != 0 {
		return nil, invalid
	}
	var steps []schemaRequest
	for _, group := range []struct {
		key, path string
		fields    map[string]string
	}{
		{"propertyKeys", "propertykeys", map[string]string{"dataType": "data_type", "cardinality": "cardinality"}},
		{"vertexLabels", "vertexlabels", map[string]string{
			"idStrategy": "id_strategy", "properties": "properties", "nullableKeys": "nullable_keys",
		}},
		{"edgeLabels", "edgelabels", map[string]string{
			"sourceLabel": "source_label", "targetLabel": "target_label", "frequency": "frequency",
			"properties": "properties", "sortKeys": "sort_keys", "nullableKeys": "nullable_keys",
		}},
	} {
		defs := inventory.Schema[group.key]
		if len(defs) == 0 {
			return nil, invalid
		}
		for _, name := range slices.Sorted(maps.Keys(defs)) {
			if name == "" {
				return nil, invalid
			}
			body := map[string]any{"name": name}
			for key, field := range group.fields {
				value := defs[name][key]
				if value == nil {
					return nil, invalid
				}
				body[field] = value
			}
			steps = append(steps, schemaRequest{"/schema/" + group.path, body})
		}
	}
	return steps, nil
}

func checkEmptyGraph(send schemaTransport) error {
	for _, read := range []struct {
		path string
		keys []string
	}{
		{"/schema", []string{"propertykeys", "vertexlabels", "edgelabels", "indexlabels"}},
		{"/graph/vertices?limit=1", []string{"vertices"}},
		{"/graph/edges?limit=1", []string{"edges"}},
	} {
		raw, err := send(schemaRequest{Path: read.path})
		if err != nil {
			return err
		}
		var reply map[string]json.RawMessage
		if json.Unmarshal(raw, &reply) != nil {
			return unexpectedGraphReply()
		}
		for _, key := range read.keys {
			var rows []json.RawMessage
			if json.Unmarshal(reply[key], &rows) != nil || rows == nil {
				return unexpectedGraphReply()
			}
			if len(rows) > 0 {
				return planFault("GRAPH_TARGET", "Use a new empty benchmark graph; found "+key)
			}
		}
	}
	return nil
}

// A partial or ambiguous write leaves schema-dispatched on disk. Never replay it.
func (p graphSchemaPlan) prepare(save func(string) error, send schemaTransport) error {
	switch p.Stage {
	case "schema-dispatched":
		return planFault("GRAPH_SCHEMA_UNKNOWN", "Prior schema write outcome is unknown; inspect the graph before continuing")
	case "new":
	default:
		return nil
	}
	steps, err := p.creates()
	if err != nil {
		return err
	}
	if err := save("new"); err != nil {
		return err
	}
	if err := checkEmptyGraph(send); err != nil {
		return err
	}
	if err := save("schema-dispatched"); err != nil {
		return err
	}
	for _, op := range steps {
		raw, err := send(op)
		if err != nil {
			return err
		}
		var reply struct {
			Name        string
			PropertyKey *struct{ Name string } `json:"property_key"`
			TaskID      *int64                 `json:"task_id"`
		}
		if json.Unmarshal(raw, &reply) != nil {
			return unexpectedGraphReply()
		}
		// HugeGraph returns a task envelope for property keys. A nonzero
		// task ID does not prove the schema is ready for dependent labels.
		if reply.PropertyKey != nil || reply.TaskID != nil {
			if op.Path != "/schema/propertykeys" || reply.PropertyKey == nil || reply.TaskID == nil || *reply.TaskID != 0 {
				return unexpectedGraphReply()
			}
			reply.Name = reply.PropertyKey.Name
		}
		if reply.Name != op.Body["name"] {
			return unexpectedGraphReply()
		}
	}
	return save("loading")
}

// Compatibility SDKs own the caller's transport and cancellation signal.
func graphSchemaSchedule(r io.Reader, w io.Writer) error {
	in, out := json.NewDecoder(r), json.NewEncoder(w)
	var plan graphSchemaPlan
	if err := in.Decode(&plan); err != nil {
		return err
	}
	ask := func(step any) ([]byte, error) {
		if err := out.Encode(step); err != nil {
			return nil, err
		}
		var ack struct {
			OK    bool
			Reply []byte
		}
		if err := in.Decode(&ack); err != nil {
			return nil, err
		}
		if !ack.OK {
			return nil, errors.New("Missing graph preparation acknowledgement")
		}
		return ack.Reply, nil
	}
	err := plan.prepare(func(stage string) error {
		_, err := ask(map[string]string{"action": "persist", "stage": stage})
		return err
	}, func(op schemaRequest) ([]byte, error) {
		return ask(map[string]any{"action": "schema-request", "request": op})
	})
	if err != nil {
		var f *workflowFault
		if errors.As(err, &f) {
			return out.Encode(map[string]any{"action": "error", "code": f.Code, "message": f.Message, "exitCode": f.ExitCode})
		}
		return err
	}
	return out.Encode(map[string]string{"action": "done"})
}
