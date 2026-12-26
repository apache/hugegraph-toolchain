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
	"path/filepath"
)

// Native jobs have already passed the v1 collation check. Mapping extensions
// retain their source key order, while strings and numbers use JSON.stringify
// spelling. Ambiguous duplicate extension keys use the v1 reader before mkdir.
func writeMappingValue(out *bytes.Buffer, in *json.Decoder) error {
	tok, err := in.Token()
	if err != nil {
		return err
	}
	delim, container := tok.(json.Delim)
	if !container {
		b, err := jsJSON(tok)
		if err != nil {
			return err
		}
		out.Write(b)
		return nil
	}
	out.WriteByte(byte(delim))
	seen := map[string]bool{}
	for first := true; in.More(); first = false {
		if !first {
			out.WriteByte(',')
		}
		if delim == '{' {
			k, err := in.Token()
			if err != nil {
				return err
			}
			key := k.(string)
			if seen[key] {
				return errProtocolCompatibility
			}
			seen[key] = true
			b, _ := jsJSON(key)
			out.Write(b)
			out.WriteByte(':')
		}
		if err := writeMappingValue(out, in); err != nil {
			return err
		}
	}
	end, err := in.Token()
	if err != nil {
		return err
	}
	out.WriteByte(byte(end.(json.Delim)))
	return nil
}

type loaderFileRow struct {
	Label string `json:"label"`
	Input struct {
		Type        string `json:"type"`
		Path        string `json:"path"`
		Format      string `json:"format"`
		Compression string `json:"compression,omitempty"`
	} `json:"input"`
}

func renderLoaderRow(raw json.RawMessage, inputRoot string) (json.RawMessage, error) {
	var row loaderFileRow
	if err := json.Unmarshal(raw, &row); err != nil {
		return nil, err
	}
	if inputRoot != "" {
		row.Input.Path = filepath.Join(inputRoot, row.Input.Path)
	}
	base, err := jsJSON(row)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Write(base[:len(base)-1])
	in := json.NewDecoder(bytes.NewReader(raw))
	if _, err := in.Token(); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for in.More() {
		k, err := in.Token()
		if err != nil {
			return nil, err
		}
		key := k.(string)
		if seen[key] {
			return nil, errProtocolCompatibility
		}
		seen[key] = true
		if key == "label" || key == "input" {
			var skip json.RawMessage
			if err := in.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		name, _ := jsJSON(key)
		out.WriteByte(',')
		out.Write(name)
		out.WriteByte(':')
		if err := writeMappingValue(&out, in); err != nil {
			return nil, err
		}
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}
func absoluteLoaderMapping(raw json.RawMessage, inputRoot string) (json.RawMessage, error) {
	var m struct {
		Vertices []json.RawMessage `json:"vertices"`
		Edges    []json.RawMessage `json:"edges"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if len(m.Vertices)+len(m.Edges) != 1 {
		return nil, errors.New("invalid single-shard mapping")
	}
	for _, rows := range [][]json.RawMessage{m.Vertices, m.Edges} {
		for i, row := range rows {
			v, err := renderLoaderRow(row, inputRoot)
			if err != nil {
				return nil, err
			}
			rows[i] = v
		}
	}
	return jsJSON(m)
}
