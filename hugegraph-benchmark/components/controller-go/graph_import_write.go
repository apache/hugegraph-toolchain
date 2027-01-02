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
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
)

type graphWriteShard struct {
	importShard
	ID, RequestDigest string
}
type graphWritePlan struct {
	Directory, LeaseID, SourceDigest string
	OwnerPID                         int
	State                            json.RawMessage
	Shards                           []graphWriteShard
	Target                           wireTarget
	Vertices, Edges                  int64
	Minimum                          json.Number
}

// Mutate just the fields owned by the graph importer. Older state documents
// may contain additional fields and their original key order is observable.
type graphStateField struct{ key, value json.RawMessage }
type graphState struct {
	fields  []graphStateField
	indices map[string]int
}

func readGraphState(raw json.RawMessage) (*graphState, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("Invalid graph import state")
	}
	s := &graphState{indices: map[string]int{}}
	for dec.More() {
		start := dec.InputOffset()
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key := bytes.TrimLeft(raw[start:dec.InputOffset()], ", \r\t\n")
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		s.indices[k.(string)] = len(s.fields)
		s.fields = append(s.fields, graphStateField{key, value})
	}
	return s, nil
}
func (s *graphState) get(key string) json.RawMessage {
	if i, ok := s.indices[key]; ok {
		return s.fields[i].value
	}
	return nil
}
func (s *graphState) set(key string, v any) {
	raw, _ := jsJSON(v)
	if i, ok := s.indices[key]; ok {
		s.fields[i].value = raw
		return
	}
	k, _ := jsJSON(key)
	s.indices[key] = len(s.fields)
	s.fields = append(s.fields, graphStateField{k, raw})
}
func (s *graphState) remove(key string) {
	index, ok := s.indices[key]
	if !ok {
		return
	}
	delete(s.indices, key)
	s.fields = append(s.fields[:index], s.fields[index+1:]...)
	for name, pos := range s.indices {
		if pos > index {
			s.indices[name] = pos - 1
		}
	}
}
func (s *graphState) wire() json.RawMessage {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, f := range s.fields {
		if i != 0 {
			out.WriteByte(',')
		}
		out.Write(f.key)
		out.WriteByte(':')
		out.Write(f.value)
	}
	out.WriteByte('}')
	return out.Bytes()
}

type graphWriteCounts struct {
	countReport
	Fraction float64 `json:"fraction"`
}

func graphFraction(c countReport) graphWriteCounts {
	a, _ := strconv.ParseFloat(c.Acknowledged, 64)
	e, _ := strconv.ParseFloat(c.Expected, 64)
	f := 0.0
	if e > 0 {
		f = a / e
	}
	return graphWriteCounts{c, f}
}

type graphWriteCoverage struct {
	Minimum          json.Number `json:"minimumEdgeCoverage"`
	Accepted         bool        `json:"accepted"`
	Required         []string    `json:"requiredEdgeLabels"`
	RequiredComplete bool        `json:"requiredLabelsComplete"`
	Full             bool        `json:"fullImport"`
	Basis            string      `json:"basis"`
	ContentVerified  bool        `json:"contentVerified"`
	DatasetVerified  bool        `json:"datasetVerified"`
	Counts           struct {
		Vertices graphWriteCounts `json:"vertices"`
		Edges    graphWriteCounts `json:"edges"`
	} `json:"counts"`
	Labels    []labelReport `json:"labels"`
	Completed int           `json:"completedShards"`
	Remaining int           `json:"remainingShards"`
}
type graphWriteSnapshot struct {
	Version          int           `json:"schemaVersion"`
	Kind             string        `json:"kind"`
	Source           string        `json:"sourceManifestSha256"`
	Prefix           string        `json:"acknowledgedPrefixSha256"`
	Vertices         int64         `json:"vertices"`
	Edges            int64         `json:"edges"`
	ExpectedVertices int64         `json:"expectedVertices"`
	ExpectedEdges    int64         `json:"expectedEdges"`
	Stopped          bool          `json:"writersStopped"`
	Basis            string        `json:"basis"`
	VertexVerified   bool          `json:"vertexContentVerified"`
	EdgeVerified     bool          `json:"edgeContentVerified"`
	Labels           []labelReport `json:"labels"`
}

type graphWriteResult struct {
	Snapshot string             `json:"snapshot"`
	Coverage graphWriteCoverage `json:"coverage"`
}

func (p graphWritePlan) execute(guard func() error, load func(int) (json.RawMessage, error), write func(string, json.RawMessage) error) (graphWriteResult, error) {
	var result graphWriteResult
	state, err := readGraphState(p.State)
	if err != nil {
		return result, err
	}
	var acks []string
	var prefix int
	if json.Unmarshal(state.get("acknowledgements"), &acks) != nil || acks == nil || json.Unmarshal(state.get("completedShards"), &prefix) != nil || prefix != len(acks) || prefix > len(p.Shards) {
		return result, planFault("GRAPH_IMPORT_STATE", "Acknowledged prefix differs; inspect the original evidence")
	}
	in := coverageInput{Prefix: prefix, Minimum: p.Minimum, Required: []string{"person_knows_person"}}
	firstEdge := len(p.Shards)
	for i, s := range p.Shards {
		if s.Category == "edges" && firstEdge == len(p.Shards) {
			firstEdge = i
		}
		if s.Category == "vertices" && firstEdge < i {
			return result, errors.New("Error: Vertices must precede edges")
		}
		in.Shards = append(in.Shards, s.importShard)
	}
	if firstEdge == 0 || firstEdge == len(p.Shards) {
		return result, errors.New("Error: Vertices must precede edges")
	}
	facts, err := calculateImportCoverage(in)
	if err != nil {
		return result, err
	}
	if facts.Counts.Vertices.Expected != strconv.FormatInt(p.Vertices, 10) || facts.Counts.Edges.Expected != strconv.FormatInt(p.Edges, 10) {
		return result, errors.New("Error: Full job totals differ")
	}
	save := func(stage string) error { state.set("stage", stage); return write("state.json", state.wire()) }
	plan := importSchedule{len(p.Shards), prefix, firstEdge, facts.StopAt, "acknowledged-writes", "write-acknowledgements"}
	err = plan.run(func(action string, i int) error {
		if err := guard(); err != nil {
			return err
		}
		switch action {
		case "load":
			state.set("current", i)
			if err := save("load"); err != nil {
				return err
			}
			raw, err := load(i)
			if err != nil {
				return err
			}
			var ack loaderAck
			var obj map[string]any
			if json.Unmarshal(raw, &ack) != nil || json.Unmarshal(raw, &obj) != nil {
				return errors.New("Invalid Loader acknowledgement")
			}
			var target wireTarget
			_, sameTargetShape := decodeProtocol(obj["target"], &target)
			s := p.Shards[i]
			if ack.Kind != "sf100-write-acknowledgement" || ack.Effect != "acknowledged-writes" || obj["contentVerified"] != false ||
				obj["datasetVerified"] != false || obj["writeReplayed"] != false || ack.RequestDigest != s.RequestDigest ||
				ack.ShardID != s.ID || ack.Records != s.Records || !sameTargetShape || target != p.Target {
				return errors.New("Error: Loader acknowledgement is missing or belongs to another job")
			}
			digest, err := valueDigest(obj)
			if err != nil {
				return err
			}
			acks = append(acks, digest)
			state.set("acknowledgements", acks)
			state.set("completedShards", len(acks))
			state.set("current", nil)
			// Commit the checked prefix before cancellation can skip its progress event.
			if err := save("load"); err != nil {
				return err
			}
			if err := guard(); err != nil {
				return err
			}
			return save("acknowledged")
		case "defer-vertices":
			return save("vertex-content-deferred-to-final")
		case "write-acknowledgements":
			in.Prefix = len(acks)
			final, err := calculateImportCoverage(in)
			if err != nil {
				return err
			}
			if !final.Accepted {
				return errors.New("Error: Import coverage threshold was not reached")
			}
			coverage := graphWriteCoverage{Minimum: in.Minimum, Accepted: true, Required: in.Required, RequiredComplete: final.RequiredLabelsComplete, Full: final.FullImport, Basis: "acknowledged-source-records", Labels: final.Labels, Completed: len(acks), Remaining: len(p.Shards) - len(acks)}
			coverage.Counts.Vertices = graphFraction(final.Counts.Vertices)
			coverage.Counts.Edges = graphFraction(final.Counts.Edges)
			if err := save("import-accepted"); err != nil {
				return err
			}
			vertices, _ := strconv.ParseInt(final.Counts.Vertices.Acknowledged, 10, 64)
			edges, _ := strconv.ParseInt(final.Counts.Edges.Acknowledged, 10, 64)
			prefixDigest, _ := valueDigest(acks)
			snap := graphWriteSnapshot{Version: 1, Kind: "graph-import-snapshot", Source: p.SourceDigest, Prefix: prefixDigest,
				Vertices: vertices, Edges: edges, ExpectedVertices: p.Vertices, ExpectedEdges: p.Edges, Stopped: true, Basis: "loader-acknowledgements", Labels: final.Labels}
			body, err := jsJSON(snap)
			if err != nil {
				return err
			}
			if err := write("snapshot.json", body); err != nil {
				return err
			}
			result = graphWriteResult{filepath.Join(p.Directory, "snapshot.json"), coverage}
			state.set("snapshot", result.Snapshot)
			state.set("coverage", coverage)
			return save("completed")
		default:
			return fmt.Errorf("Unexpected graph import action %s", action)
		}
	})
	return result, err
}

func exchangeGraphWrites(p graphWritePlan, in *json.Decoder, out *json.Encoder) error {
	call := func(action string, i int, reply any) error {
		if err := out.Encode(map[string]any{"action": action, "index": i}); err != nil {
			return err
		}
		return readWorkflowFrame(in, reply)
	}
	guard := func() error {
		var ack struct{ Ready bool }
		if err := call("ready", -1, &ack); err != nil {
			return err
		}
		if !ack.Ready {
			return errors.New("Error: Cancelled/deadline reached; do not retry writes")
		}
		return nil
	}
	load := func(i int) (json.RawMessage, error) {
		var ack json.RawMessage
		err := call("load", i, &ack)
		return ack, err
	}
	result, err := p.execute(guard, load, func(name string, body json.RawMessage) error {
		// The SDK owns the lease on filesystems without directory flock. It
		// also applies the existing snapshot schema before publication.
		if name == "snapshot.json" || p.LeaseID == "" {
			if err := out.Encode(struct {
				Action  string          `json:"action"`
				Name    string          `json:"name"`
				Body    json.RawMessage `json:"body"`
				Persist bool            `json:"persist"`
			}{"checkpoint", name, body, p.LeaseID == ""}); err != nil {
				return err
			}
			var ack struct{ Ready bool }
			if err := readWorkflowFrame(in, &ack); err != nil {
				return err
			}
			if !ack.Ready {
				return errors.New("Import checkpoint was not acknowledged")
			}
			if p.LeaseID == "" {
				return nil
			}
		}
		return writeLeasedImport(p.Directory, p.LeaseID, p.OwnerPID, name, body)
	})
	if err != nil {
		var f *workflowFault
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.As(err, &f) && f.fromAdapter {
			return err
		}
		if f == nil {
			f = checkpointFault("INTERNAL_ERROR", err.Error(), 6)
		}
		return out.Encode(map[string]any{"action": "error", "code": f.Code, "message": f.Message, "exitCode": f.ExitCode})
	}
	return out.Encode(map[string]any{"action": "done", "result": result})
}
