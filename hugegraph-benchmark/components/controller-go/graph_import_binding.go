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
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

type graphImportBinding struct {
	LeaseID                                          string
	OwnerPID                                         int
	TuningFields                                     json.RawMessage
	Out, SourceDigest, MappingDigest                 string
	Existing                                         bool
	Scale                                            int
	Runtime                                          loaderRuntime
	Target, Tuning, Minimum, Alias, AuthorizationEnv json.RawMessage
}

type graphSourceIdentity struct {
	Source    string          `json:"source"`
	Target    json.RawMessage `json:"target"`
	Alias     json.RawMessage `json:"alias,omitempty"`
	Tuning    json.RawMessage `json:"tuning"`
	Minimum   json.RawMessage `json:"minimum"`
	Component string          `json:"component"`
	Auth      json.RawMessage `json:"authorizationEnv"`
}

func newGraphState() *graphState { return &graphState{indices: map[string]int{}} }

// The Loader configuration binds the published manifest bytes, whereas the
// import identity binds its canonical contents. Preserve both v1 digests.
func (p graphImportBinding) freeze(digest func(json.RawMessage) (string, error), prior func() (json.RawMessage, string, error), publish func(string, json.RawMessage) error) (json.RawMessage, error) {
	component := frozenLoaderComponent{ProtocolVersion: 1, Kind: "sf100-component", Role: "loader", ID: "graph-loader", Version: "local-installation-console-v1", Command: p.Runtime.Command, TrackedFiles: p.Runtime.TrackedFiles}
	component.Capabilities.Scale = strconv.Itoa(p.Scale)
	component.Capabilities.Serializer = "CsvBasic"
	component.Capabilities.Operations = []string{}
	component.Capabilities.Checkpoint = "reconcile-before-retry"
	manifest, err := jsJSON(component)
	if err != nil {
		return nil, err
	}
	contentDigest, err := digest(manifest)
	if err != nil {
		return nil, err
	}
	identity, err := jsJSON(graphSourceIdentity{p.SourceDigest, p.Target, p.Alias, p.Tuning, p.Minimum, contentDigest, p.AuthorizationEnv})
	if err != nil {
		return nil, err
	}
	identityDigest, err := digest(identity)
	if err != nil {
		return nil, err
	}
	var state json.RawMessage
	if p.Existing {
		var was string
		state, was, err = prior()
		if err != nil {
			return nil, err
		}
		var saved map[string]json.RawMessage
		if err := json.Unmarshal(state, &saved); err != nil {
			return nil, err
		}
		if was == "" {
			was, err = digest(saved["identity"])
			if err != nil {
				return nil, err
			}
		}
		if was != identityDigest {
			return nil, planFault("GRAPH_IMPORT_CHANGED", "Source, target, Loader or options changed; do not replay this import")
		}
		var stage string
		_ = json.Unmarshal(saved["stage"], &stage)
		if stage == "schema-dispatched" {
			return nil, planFault("GRAPH_SCHEMA_UNKNOWN", "Prior schema write outcome is unknown; inspect the graph before continuing")
		}
	} else {
		s := newGraphState()
		s.set("schemaVersion", 1)
		s.set("kind", "graph-import")
		s.set("identity", json.RawMessage(identity))
		s.set("stage", "new")
		s.set("completedShards", 0)
		s.set("current", nil)
		s.set("acknowledgements", []string{})
		state = s.wire()
	}
	path := filepath.Join(p.Out, "component.json")
	if err := publish("component.json", manifest); err != nil {
		return nil, err
	}
	fileSHA, _, err := fileDigest(path)
	if err != nil {
		return nil, err
	}
	target, err := readGraphState(p.Target)
	if err != nil {
		return nil, err
	}
	topology, err := digest(p.Target)
	if err != nil {
		return nil, err
	}
	bound := newGraphState()
	for _, key := range []string{"host", "port", "graph", "graphSpace"} {
		bound.set(key, target.get(key))
	}
	bound.set("epoch", "graph-"+identityDigest[:24])
	bound.set("topologyDigest", topology)
	cfg := newGraphState()
	cfg.set("schemaVersion", 1)
	cfg.set("planDigest", identityDigest)
	cfg.set("datasetDigest", p.SourceDigest)
	cfg.set("mappingDigest", p.MappingDigest)
	cfg.set("componentManifest", path)
	cfg.set("componentSha256", fileSHA)
	cfg.set("target", bound.wire())
	cfg.set("schemaAlreadyApplied", true)
	// Object spread keeps insertion order, including SDK tuning overrides.
	tuningWire := p.Tuning
	if p.TuningFields != nil {
		tuningWire = p.TuningFields
	}
	tuning, err := readGraphState(tuningWire)
	if err != nil {
		return nil, err
	}
	for _, f := range tuning.fields {
		var key string
		if err := json.Unmarshal(f.key, &key); err != nil {
			return nil, err
		}
		if i, ok := cfg.indices[key]; ok {
			cfg.fields[i].value = f.value
		} else {
			cfg.indices[key] = len(cfg.fields)
			cfg.fields = append(cfg.fields, f)
		}
	}
	cfg.set("checkVertex", false)
	if len(p.AuthorizationEnv) > 0 && string(p.AuthorizationEnv) != "null" && string(p.AuthorizationEnv) != `""` {
		cfg.set("tokenEnv", p.AuthorizationEnv)
	}
	if err := publish("loader.json", cfg.wire()); err != nil {
		return nil, err
	}
	return state, nil
}

func graphBindingSchedule(r io.Reader, w io.Writer) error {
	in, out := json.NewDecoder(r), json.NewEncoder(w)
	out.SetEscapeHTML(false)
	var p graphImportBinding
	if err := in.Decode(&p); err != nil {
		return err
	}
	hash := func(raw json.RawMessage) (string, error) { return workflowValueDigest(in, out, raw) }
	prior := func() (json.RawMessage, string, error) {
		raw, ok := loaderMetadata(filepath.Join(p.Out, "state.json"))
		if ok && len(raw) > 0 {
			var v map[string]json.RawMessage
			if json.Unmarshal(raw, &v) == nil && v != nil {
				return raw, "", nil
			}
		}
		if err := out.Encode(map[string]string{"action": "read-state"}); err != nil {
			return nil, "", err
		}
		var reply struct {
			State          json.RawMessage
			IdentityDigest string
		}
		err := in.Decode(&reply)
		return reply.State, reply.IdentityDigest, err
	}
	publish := func(name string, raw json.RawMessage) error {
		if p.LeaseID != "" {
			return withImportLease(p.Out, p.LeaseID, p.OwnerPID, func() error { return writeSnapshotJSON(filepath.Join(p.Out, name), raw) })
		}
		if err := out.Encode(map[string]any{"action": "publish", "name": name, "value": raw}); err != nil {
			return err
		}
		var ack struct{ Published bool }
		if err := in.Decode(&ack); err != nil {
			return err
		}
		if !ack.Published {
			return errors.New("Missing graph configuration publication acknowledgement")
		}
		return nil
	}
	state, err := p.freeze(hash, prior, publish)
	if err != nil {
		var f *workflowFault
		if errors.As(err, &f) {
			return out.Encode(map[string]any{"action": "error", "code": f.Code, "message": f.Message, "exitCode": f.ExitCode})
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
			return err
		}
		var path *os.PathError
		if errors.As(err, &path) {
			return out.Encode(map[string]any{"action": "file-error", "fault": artifactIO(path.Op, path.Path, path.Err)})
		}
		return out.Encode(map[string]any{"action": "error", "code": "INTERNAL_ERROR", "message": err.Error(), "exitCode": 6})
	}
	return out.Encode(map[string]any{"action": "done", "result": state})
}
