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
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// A confirmed response admits the next transition. If the process or its
// transport disappears after schema-dispatched, the marker remains on disk.
const emptyGraphQuery = "if(g.V().hasNext() || g.E().hasNext() || g.getGraph().schema().getVertexLabels().size()>0 || g.getGraph().schema().getEdgeLabels().size()>0 || g.getGraph().schema().getPropertyKeys().size()>0) throw new IllegalStateException('Use a new empty benchmark graph'); 'hgbench-empty-v1'"

type graphSchemaPlan struct {
	Stage, SchemaPath, SchemaDigest string
}

func (p graphSchemaPlan) prepare(save func(string) error, query func(string, string) error) error {
	switch p.Stage {
	case "schema-dispatched":
		return planFault("GRAPH_SCHEMA_UNKNOWN", "Prior schema write outcome is unknown; inspect the graph before continuing")
	case "new":
	default:
		return nil
	}
	if err := save("new"); err != nil {
		return err
	}
	if err := query(emptyGraphQuery, "hgbench-empty-v1"); err != nil {
		return err
	}
	schema, err := os.ReadFile(p.SchemaPath)
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(schema)) != p.SchemaDigest {
		return planFault("GRAPH_SCHEMA", "Schema bytes differ from the prepared manifest")
	}
	if err := save("schema-dispatched"); err != nil {
		return err
	}
	if err := query("def graph=g.getGraph(); def schema=graph.schema();\n"+string(schema)+"\n'hgbench-schema-v1'", "hgbench-schema-v1"); err != nil {
		return err
	}
	return save("loading")
}

// The control pipe is also the lifetime of in-flight HTTP requests. The sole
// reader observes disconnects even when the workflow is waiting on the server.
func graphSchemaSchedule(r io.Reader, w io.Writer) error {
	in, out := json.NewDecoder(r), json.NewEncoder(w)
	out.SetEscapeHTML(false)
	var plan struct {
		graphSchemaPlan
		HTTP *graphHTTPSettings
	}
	if err := in.Decode(&plan); err != nil {
		return err
	}
	type acknowledgement struct {
		OK        bool
		TimeoutMs int
	}
	acks := make(chan acknowledgement)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for {
			var ack acknowledgement
			if err := in.Decode(&ack); err != nil {
				return
			}
			select {
			case acks <- ack:
			case <-ctx.Done():
				return
			}
		}
	}()
	var timeout time.Duration
	ask := func(step any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := out.Encode(step); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ack := <-acks:
			if !ack.OK {
				return errors.New("Missing graph preparation acknowledgement")
			}
			timeout = time.Duration(ack.TimeoutMs) * time.Millisecond
			return nil
		}
	}
	query := func(gremlin, expected string) error {
		return ask(map[string]any{"action": "query", "gremlin": []byte(gremlin), "expected": expected})
	}
	if plan.HTTP != nil {
		client, err := plan.HTTP.client()
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
		query = func(gremlin, expected string) error {
			if timeout < time.Millisecond || timeout > 180*time.Second {
				return errors.New("Invalid graph preparation timeout")
			}
			deadline, stop := context.WithTimeout(ctx, timeout)
			defer stop()
			err := plan.HTTP.request(deadline, client, gremlin, expected, func(body []byte) error {
				if body == nil {
					body = []byte{}
				}
				return ask(map[string]any{"action": "invalid-response", "body": body, "expected": expected})
			})
			if errors.Is(err, context.DeadlineExceeded) {
				return graphFetchError("TimeoutError: The operation was aborted due to timeout")
			}
			return err
		}
	}
	err := plan.prepare(func(stage string) error { return ask(map[string]string{"action": "persist", "stage": stage}) }, query)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return io.EOF
		}
		var f *workflowFault
		if errors.As(err, &f) {
			return out.Encode(map[string]any{"action": "error", "code": f.Code, "message": f.Message, "exitCode": f.ExitCode})
		}
		var path *os.PathError
		if errors.As(err, &path) {
			return out.Encode(map[string]any{"action": "file-error", "fault": artifactIO(path.Op, path.Path, path.Err)})
		}
		return err
	}
	return out.Encode(map[string]string{"action": "done"})
}
