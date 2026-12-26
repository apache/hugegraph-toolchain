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
	"errors"
	"path/filepath"
	"time"
)

func (p *throughputProgress) submitMeasurement(entry throughputStageEntry, budget *throughputLimits) (stageAcknowledgement, error) {
	var child stageAcknowledgement
	req := httpRunRequest{File: entry.ProfileFile, Options: map[string]any{
		"out": filepath.Join(p.directory, entry.Label), "root": p.taskRoot, "budgetMs": float64(budget.TimeoutMs),
	}}
	inspection, err := inspectHTTPRun(p.submissionContext, req, p.dist, p.contracts)
	if err != nil {
		return child, commandFault(err)
	}
	receipt, _, err := submitHTTPRun(p.submissionContext, inspection, p.dist, "", p.workDeadline, true)
	if receipt.Acknowledged {
		p.ownedTask = receipt.TaskID
	}
	if err != nil {
		return child, commandFault(err)
	}
	child.TaskID, child.RawDirectory = receipt.TaskID, receipt.RawDirectory
	return child, nil
}

// On a broken pipe leave a cancellation in the original worker's mailbox.
// A connected caller waits for cleanup before finalizing its attempt.
func (p *throughputProgress) stopOwnedTask(ctx context.Context) error {
	id := p.ownedTask
	if id == "" {
		return nil
	}
	state, ok := snapshot(p.taskRoot, id)
	if !ok {
		return errors.New("Cannot inspect submitted task " + id + "; query the original request")
	}
	if state["terminal"] != true {
		if err := requestTaskCancellation(p.taskRoot, id); err != nil {
			return err
		}
		if ctx.Err() == nil {
			if _, err := followTaskState(ctx, p.taskRoot, id, state, time.Time{}, 0, nil); err != nil && ctx.Err() == nil {
				return err
			}
		}
	}
	p.ownedTask = ""
	return nil
}
