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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// Compatibility "job" is only returned before creating a file. "ack" can
// only ask the SDK to read evidence from the existing immutable attempt.
type graphShardReply struct {
	loaderAttemptReply
	Compatibility string     `json:"compatibility,omitempty"`
	Ack           *loaderAck `json:"ack,omitempty"`
}

type graphShardOperation struct {
	Index  int             `json:"index"`
	Job    json.RawMessage `json:"job"`
	Cached []string        `json:"cached"`
}

func graphImportShardProtocol(dir string) error {
	return loaderOperation(func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p graphShardOperation
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.Index < 0 || len(p.Job) == 0 {
			return nil, errors.New("Invalid graph import shard")
		}
		return p.run(ctx, dir), nil
	})
}

func (p graphShardOperation) run(ctx context.Context, dir string) (reply graphShardReply) {
	if len(p.Job) > loaderMetadataLimit || escapedSurrogate.Match(p.Job) || !utf8.Valid(p.Job) {
		reply.Compatibility = "job"
		return
	}
	job, fault := inspectLoaderJob(p.Job, false)
	if fault != nil {
		reply.Fault = checkpointFault(fault.Code, fault.Message, fault.Exit)
		return
	}
	if job == nil {
		reply.Compatibility = "job"
		return
	}
	attempt := filepath.Join(dir, fmt.Sprintf("shard-%06d", p.Index))
	params, err := nativeLoaderAttempt(job, attempt)
	if err != nil {
		reply.Compatibility = "job"
		return
	}
	params.Cached = p.Cached
	var mapping struct{ Mapping loaderPlanMapping }
	if err := json.Unmarshal(job.Raw, &mapping); err != nil {
		reply.Compatibility = "job"
		return
	}
	category := "edge"
	if len(mapping.Mapping.Vertices) > 0 {
		category = "vertex"
	}
	_, err = os.Lstat(attempt)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if ctx.Err() != nil {
			reply.Aborted = true
			return
		}
		path := filepath.Join(dir, fmt.Sprintf("job-%06d.json", p.Index))
		if err := writeSnapshotJSON(path, job.Raw); err != nil {
			reply.File = artifactIO("write", path, err)
			return
		}
		// The original job reader applies its 32 MiB limit to the published,
		// pretty-printed document. Enforce the same boundary before dispatch.
		stat, err := os.Stat(path)
		if err != nil {
			reply.File = artifactIO("stat", path, err)
			return
		}
		if stat.Size() > loaderMetadataLimit {
			reply.Fault = checkpointFault("INPUT_TOO_LARGE", fmt.Sprintf("File exceeds %d bytes", loaderMetadataLimit), 2)
			return
		}
		reply.loaderAttemptReply = params.execute(ctx, attempt)
		if reply.Result == nil || errors.Is(context.Cause(ctx), ownerDisconnected) {
			return
		}
		raw, err := jsJSON(reply.Result)
		path = filepath.Join(attempt, "process-result.json")
		if err == nil {
			err = writeSnapshotJSON(path, raw)
		}
		if err != nil {
			reply.File = artifactIO("write", path, err)
			return
		}
	case err != nil:
		reply.File = artifactIO("lstat", attempt, err)
		return
	}
	ack, err := acknowledgeAttempt(attempt, category, job.config["maxLogBytes"], params.Request)
	if errors.Is(err, errProtocolCompatibility) {
		reply.Compatibility = "ack"
		return
	}
	if err != nil {
		reply.Fault = checkpointFault("GRAPH_IMPORT_UNKNOWN", fmt.Sprintf("Shard %d has an unconfirmed write outcome. Inspect %s; automatic replay is disabled", p.Index, attempt), 4)
		return
	}
	path := filepath.Join(attempt, "ack.json")
	raw, err := jsJSON(ack)
	if err == nil {
		err = writeSnapshotJSON(path, raw)
	}
	if err != nil {
		reply.File = artifactIO("write", path, err)
		return
	}
	reply.Ack = &ack
	return
}
