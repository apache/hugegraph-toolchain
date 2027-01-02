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
	"os"
	"path/filepath"
)

// Both the replaceable task state and immutable import receipts must be
// completely written and synced before their new directory entry is visible.
func writeSyncedTemp(dir string, src io.Reader) (string, error) {
	f, err := os.CreateTemp(dir, ".hgbench-*.tmp")
	if err != nil {
		return "", err
	}
	if _, err = io.Copy(f, src); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func syncBytes(path string, body []byte) error {
	dir := filepath.Dir(path)
	tmp, err := writeSyncedTemp(dir, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// A directory entry is durable once its parent has been synced. This also
// handles another writer creating the same missing directory concurrently.
func makeCheckpointDirectory(dir string) error {
	info, err := os.Stat(dir)
	if err == nil && info.IsDir() {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(dir, 0700)
	}
	parent := filepath.Dir(dir)
	if err := makeCheckpointDirectory(parent); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDirectory(parent)
}

func publishCheckpoint(path string, src io.Reader) int {
	// A dead parent can close the pipe after a short write. Only a complete
	// newline-terminated v1 document may acquire the immutable checkpoint name.
	body, err := io.ReadAll(src)
	if err != nil || len(body) < 2 || body[len(body)-1] != '\n' || !json.Valid(body) {
		return commandError("INTERNAL_ERROR", "Incomplete or invalid checkpoint document", 6)
	}
	created, fault := linkCheckpoint(path, body)
	if fault != nil {
		return commandError(fault.Code, fault.Message, fault.ExitCode)
	}
	fmt.Fprintln(os.Stdout, created)
	return 0
}

func checkpointFault(code, message string, status int) *workflowFault {
	return &workflowFault{Code: code, Message: message, ExitCode: status}
}

// Publish the supplied bytes exactly once, even when two controllers seal
// the same request concurrently. Existing contents are never replaced.
func linkCheckpoint(path string, body []byte) (bool, *workflowFault) {
	dir := filepath.Dir(path)
	switch filepath.Base(path) {
	case "request.json":
		if err := makeCheckpointDirectory(dir); err != nil {
			return false, checkpointFault("INTERNAL_ERROR", err.Error(), 6)
		}
	case "receipt.json":
	default:
		return false, checkpointFault("CLI_USAGE", "Invalid checkpoint file", 2)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return false, checkpointFault("INTERNAL_ERROR", err.Error(), 6)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, checkpointFault("CHECKPOINT_CONFLICT", "Checkpoint directory must not be a symbolic link", 5)
	}
	tmp, err := writeSyncedTemp(dir, bytes.NewReader(body))
	if err != nil {
		return false, checkpointFault("INTERNAL_ERROR", err.Error(), 6)
	}
	defer os.Remove(tmp)
	err = os.Link(tmp, path)
	created := err == nil
	if !created {
		if !errors.Is(err, os.ErrExist) {
			return false, checkpointFault("INTERNAL_ERROR", err.Error(), 6)
		}
		info, err = os.Lstat(path)
		if err != nil {
			return false, checkpointFault("INTERNAL_ERROR", err.Error(), 6)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, checkpointFault("CHECKPOINT_CONFLICT", "Checkpoint is a symbolic link", 5)
		}
	}
	if err := syncDirectory(dir); err != nil {
		return false, checkpointFault("INTERNAL_ERROR", err.Error(), 6)
	}
	return created, nil
}
