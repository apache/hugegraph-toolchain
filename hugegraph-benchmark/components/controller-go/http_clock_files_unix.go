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

//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

func clockFault(message string) error { return errors.New("Error: HTTP_GO_CLOCK: " + message) }

// Read and hash the same descriptor. Opening nonblocking also allows a FIFO
// to fail the regular-file check without waiting on a writer.
func clockBytes(ctx context.Context, path string, maximum int64) ([]byte, error) {
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, presetFileError{artifactIO("open", path, err)}
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > maximum {
		return nil, clockFault("raw file bound/type differs")
	}
	raw, err := io.ReadAll(io.LimitReader(cancellableFileReader{ctx, f}, before.Size()+1))
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != before.Size() || !sameAckFile(before, after) {
		return nil, clockFault("raw changed while reading")
	}
	return raw, nil
}

func clockJSONBytes(ctx context.Context, dist, path string, maximum int64) ([]byte, error) {
	raw, err := clockBytes(ctx, path, maximum)
	if err != nil {
		return nil, err
	}
	return raw, clockJSONSyntax(ctx, dist, raw)
}

func clockJSONSyntax(ctx context.Context, dist string, raw []byte) error {
	if json.Valid(raw) {
		return nil
	}
	// Preserve JSON.parse errors for the bytes already read, without reopening a member.
	var ignored json.RawMessage
	return nodeValue(ctx, "clock evidence", []string{filepath.Join(dist, "http-clock-reader.js"), "--parse"}, bytes.NewReader(raw), &ignored)
}

func clockStringEqual(raw json.RawMessage, want string) bool {
	var value string
	return len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &value) == nil && value == want
}

func clockNumber(raw json.RawMessage, want float64) bool {
	if len(raw) == 0 {
		return false
	}
	n, err := strconv.ParseFloat(string(raw), 64)
	return err == nil && n == want
}

func clockProofFiles(ctx context.Context, dist, dir string, request map[string]any) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return presetFileError{artifactIO("scandir", dir, err)}
	}
	var names []string
	for _, file := range entries {
		names = append(names, file.Name())
	}
	if !slices.Equal(names, []string{"producer.py", "proof.json", "raw.lock.json", "stderr.txt"}) {
		return clockFault("raw inventory differs")
	}
	lock, err := clockJSONBytes(ctx, dist, filepath.Join(dir, "raw.lock.json"), 65536)
	if err != nil {
		return err
	}
	var header map[string]json.RawMessage
	var files []json.RawMessage
	if string(bytes.TrimSpace(lock)) == "null" {
		return errors.New("TypeError: Cannot read properties of null (reading 'schemaVersion')")
	}
	if json.Unmarshal(lock, &header) != nil || !clockNumber(header["schemaVersion"], 1) || !clockStringEqual(header["kind"], "http-go-clock-lock") || json.Unmarshal(header["files"], &files) != nil || len(files) != 3 {
		return clockFault("lock protocol differs")
	}
	rows := make([]map[string]json.RawMessage, 3)
	members := make([]string, 3)
	for i, row := range files {
		if string(row) == "null" {
			return errors.New("TypeError: Cannot read properties of null (reading 'path')")
		}
		_ = json.Unmarshal(row, &rows[i])
		_ = json.Unmarshal(rows[i]["path"], &members[i])
	}
	ordered := slices.Clone(members)
	slices.Sort(ordered)
	if !slices.Equal(ordered, []string{"producer.py", "proof.json", "stderr.txt"}) {
		return clockFault("lock members differ")
	}
	var producer string
	for i, name := range members {
		path := filepath.Join(dir, name)
		raw, err := clockBytes(ctx, path, 1<<20)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		digest := hex.EncodeToString(sum[:])
		if !clockNumber(rows[i]["bytes"], float64(len(raw))) || !clockStringEqual(rows[i]["sha256"], digest) {
			return clockFault("raw SHA/bytes differ")
		}
		switch name {
		case "proof.json":
			if err := clockJSONSyntax(ctx, dist, raw); err != nil {
				return err
			}
			request["proofBytes"] = raw
		case "producer.py":
			producer = digest
		case "stderr.txt":
			if len(raw) != 0 {
				return clockFault("probe stderr is nonempty")
			}
		}
	}
	path := filepath.Join(filepath.Dir(dist), "components", "http", "go-clock-probe.py")
	source, _, err := fileDigestContext(ctx, path)
	if err != nil {
		return presetFileError{artifactIO("open", path, err)}
	}
	request["source"], request["producer"] = source, producer
	sum := sha256.Sum256(lock)
	request["lockSha256"] = hex.EncodeToString(sum[:])
	return nil
}

func clockEvidenceFiles(ctx context.Context, dist string, req map[string]any) error {
	dir, err := configAbs(req["directory"].(string))
	if err != nil {
		return err
	}
	if a, ok := req["association"].(map[string]any); ok {
		for _, input := range []struct {
			option, key string
			limit       int64
		}{{"runFile", "runBytes", 1 << 20}, {"requestFile", "requestBytes", 4 << 20}} {
			path, err := configAbs(a[input.option].(string))
			if err != nil {
				return err
			}
			raw, err := clockJSONBytes(ctx, dist, path, input.limit)
			if err != nil {
				return err
			}
			req[input.key] = raw
		}
		return nil
	}
	return clockProofFiles(ctx, dist, dir, req)
}
