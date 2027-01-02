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
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
)

type checkpointResult struct {
	RequestPath          string  `json:"requestPath"`
	ReceiptPath          *string `json:"receiptPath"`
	Reused               bool    `json:"reused"`
	RequestDigest        string  `json:"requestDigest"`
	State                string  `json:"state"`
	ComponentStatus      string  `json:"componentStatus,omitempty"`
	Effect               string  `json:"effect,omitempty"`
	Executed             bool    `json:"executed"`
	LiveDatabaseVerified bool    `json:"liveDatabaseVerified"`
}

func storeCheckpoint(ctx context.Context, path string, doc any) (bool, error) {
	raw, err := jsJSON(doc)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	created, fault := linkCheckpoint(path, append(raw, '\n'))
	if fault != nil {
		return false, fault
	}
	if created {
		return true, nil
	}

	// A release may have written the same v1 document in a different order.
	// Never rewrite it to obtain today's layout.
	prior, ok := readProtocolMetadata(path, 8<<20)
	if !ok {
		return false, errProtocolCompatibility
	}
	if !bytes.Equal(bytes.TrimSpace(prior), raw) {
		var saved, wanted any
		if json.Unmarshal(prior, &saved) != nil {
			return false, errProtocolCompatibility
		}
		if err := json.Unmarshal(raw, &wanted); err != nil {
			return false, err
		}
		if !reflect.DeepEqual(saved, wanted) {
			return false, checkpointFault("CHECKPOINT_CONFLICT", "Immutable request or receipt differs from the saved checkpoint", 5)
		}
	}
	return false, nil
}

func (e *protocolExchange) verifyIntent(requestPath string) error {
	for _, p := range []string{filepath.Dir(requestPath), requestPath} {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return checkpointFault("CHECKPOINT_MISSING", "Record the dispatch intent before sealing its receipt", 3)
		}
		if err != nil {
			return errProtocolCompatibility
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return checkpointFault("CHECKPOINT_CONFLICT", "Saved intent must not be a symbolic link", 5)
		}
	}
	saved, err := readExchange(requestPath, "")
	if err != nil {
		return err
	}
	if saved.Digest != e.Digest {
		return checkpointFault("CHECKPOINT_CONFLICT", "Request differs from recorded dispatch intent", 5)
	}
	return nil
}

func (files protocolFiles) checkpoint(ctx context.Context, root string) (checkpointResult, error) {
	var result checkpointResult
	e, err := readExchange(files.Request, "")
	if err != nil {
		return result, err
	}
	dir, err := filepath.Abs(filepath.Join(root, "sf100-checkpoints", e.Request.RequestID))
	if err != nil {
		return result, errProtocolCompatibility
	}
	result.RequestPath = filepath.Join(dir, "request.json")
	result.RequestDigest = e.Digest
	path := result.RequestPath
	var doc any = &e.Request
	result.State = "dispatch-intent-recorded"
	if files.Receipt != "" {
		if files.ArtifactRoot == "" {
			return result, checkpointFault("ARTIFACT_ROOT_REQUIRED", "Sealing a receipt requires --artifact-root", 2)
		}
		if err := e.verifyIntent(result.RequestPath); err != nil {
			return result, err
		}
		if err := e.readReceipt(files.Receipt); err != nil {
			return result, err
		}
		if err := verifyExchangeFiles(ctx, files.ArtifactRoot, e.Artifacts); err != nil {
			return result, err
		}
		path = filepath.Join(dir, "receipt.json")
		doc = e.Receipt
		result.State = "receipt-sealed"
		result.ReceiptPath = &path
		result.ComponentStatus = e.Receipt.Status
		result.Effect = e.Receipt.Effect
	} else if files.ArtifactRoot != "" {
		return result, checkpointFault("CLI_USAGE", "--artifact-root is only used when sealing a receipt", 2)
	}
	created, err := storeCheckpoint(ctx, path, doc)
	result.Reused = !created
	return result, err
}
