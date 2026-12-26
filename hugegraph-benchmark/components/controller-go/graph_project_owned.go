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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

type projectWorker struct {
	embedded bool
	root     string
	dist     string
	inputs   *graphProjectInputs
	config   struct {
		GraphURL, TraversalSource   string
		MinimumEdgeCoverage, Loader json.RawMessage
	}
	lease string
}

type projectFallback func(context.Context, projectStep, any) error

// The scheduler and the process owning the lease observe the same stage
// receipt. A fallback performs only the declined step, never the whole plan.
func (w *projectWorker) run(connected, parent context.Context, fallback projectFallback) (data json.RawMessage, resultErr error) {
	p := w.inputs.Plan
	if p.DryRun {
		return runGraphProjectPlan(p, graphProjectSteps{})
	}
	if p.BudgetMs < 1000 || p.BudgetMs > 604800000 || json.Unmarshal(w.inputs.Config, &w.config) != nil {
		return nil, fmt.Errorf("Invalid bound graph project")
	}
	start := time.Now()
	p.StartedAtMs = start.UnixMilli()
	p.Workspace = &w.inputs.graphProjectSources
	p.sdkIdentity = p.sdkIdentity || escapedSurrogate.Match(w.inputs.Config)
	ctx, cancel := context.WithDeadline(parent, start.Add(time.Duration(p.BudgetMs)*time.Millisecond))
	defer cancel()
	defer func() {
		if err := w.release(); err != nil {
			resultErr = err
		}
	}()
	steps := graphProjectSteps{call: func(step projectStep, reply any) error {
		if err := connected.Err(); err != nil {
			return err
		}
		if w.embedded {
			// Keep the caller's fetch transport, signal exceptions and runtime
			// hooks for component I/O. Go owns each admission and receipt.
			switch step.Action {
			case "workspace-file-error", "project-expired", "import-by-acknowledgements", "prepare-dataset", "measure", "finish":
				return fallback(ctx, step, reply)
			}
		}
		value, err := w.perform(ctx, step)
		var file *os.PathError
		if w.embedded && step.Action == "prepare-graph-profile" && errors.As(err, &file) {
			return fallback(ctx, projectStep{Action: "workspace-file-error", Fault: artifactIO(file.Op, file.Path, file.Err)}, reply)
		}
		if errors.Is(err, errProtocolCompatibility) {
			return fallback(ctx, step, reply)
		}
		if err != nil {
			return err
		}
		raw, ok := value.(json.RawMessage)
		if !ok {
			raw, err = jsJSON(value)
			if err != nil {
				return err
			}
		}
		if dst, ok := reply.(*json.RawMessage); ok {
			*dst = raw
			return nil
		}
		return json.Unmarshal(raw, reply)
	}}
	return runGraphProjectPlan(p, steps)
}
