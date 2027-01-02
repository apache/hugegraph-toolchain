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
	"os"
	"path/filepath"
	"time"
)

type graphProjectSDKRequest struct {
	Root, Node string
	Input      *graphProjectRequest
}

func graphProjectSDKCommand(dist string) int {
	defer workloadSignals()()
	ctx, release := context.WithCancelCause(context.Background())
	defer release(context.Canceled)
	work, abort := context.WithCancel(ctx)
	defer abort()
	read := readWorkFrames(ctx, release, json.NewDecoder(os.Stdin), abort)
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	var req graphProjectSDKRequest
	if err := read(&req); err != nil {
		return 1
	}
	result, err := req.run(ctx, work, dist, out.Encode, read)
	return writeSDKResult(out, result, err)
}

func (r graphProjectSDKRequest) run(connected, work context.Context, dist string, send, read func(any) error) (json.RawMessage, error) {
	fact := func(step, dest any) error {
		_, err := exchangeWorkflowFact(send, read, step, dest)
		return err
	}

	var inputs *graphProjectInputs
	if r.Input != nil {
		bound, err := readGraphProjectInputs(dist, installedConfigContracts(dist), *r.Input)
		var config *configProblem
		if errors.As(err, &config) {
			return nil, config
		}
		if err == nil {
			inputs = bound
		}
	}
	sourceInputs := inputs == nil
	if sourceInputs {
		var raw json.RawMessage
		if err := fact(projectStep{Action: "project-inputs"}, &raw); err != nil {
			return nil, err
		}
		inputs = &graphProjectInputs{}
		if err := json.Unmarshal(raw, inputs); err != nil {
			return nil, err
		}
		inputs.Plan.sdkIdentity = inputs.Plan.sdkIdentity || escapedSurrogate.Match(raw)
	}
	w := projectWorker{dist: dist, root: r.Root, inputs: inputs, embedded: true}
	bound := false
	fallback := func(ctx context.Context, step projectStep, reply any) error {
		if !bound {
			end, _ := ctx.Deadline()
			bind := struct {
				Action   string              `json:"action"`
				Inputs   *graphProjectInputs `json:"inputs,omitempty"`
				BudgetMs int64               `json:"budgetMs"`
			}{Action: "project-bind", BudgetMs: max(0, time.Until(end).Milliseconds())}
			if !sourceInputs {
				bind.Inputs = inputs
			}
			var ack struct{ Bound bool }
			if err := fact(bind, &ack); err != nil {
				return err
			}
			if !ack.Bound {
				return errors.New("Missing graph project binding acknowledgement")
			}
			bound = true
		}
		if step.Action == "measure" {
			a := inputs.measurement(r.Root, step.Preset, step.BudgetMs)
			w := throughputWorkload{File: a.Args[0].(string), Track: "graph", Options: a.optionValues()}
			var binding struct{ Root string }
			if err := fact(map[string]any{"action": "measurement-bind", "file": w.File, "options": w.Options}, &binding); err != nil {
				return err
			}
			if !filepath.IsAbs(binding.Root) || !filepath.IsAbs(r.Node) {
				return errors.New("Invalid graph measurement binding")
			}
			w.Root = binding.Root
			peer := &throughputFacts{node: r.Node, childReleased: true, read: read, send: func(step any) error {
				return send(map[string]any{"action": "measurement-fact", "fact": step})
			}}
			result, err := w.runBound(ctx, dist, peer, time.Now())
			if err != nil {
				return err
			}
			return json.Unmarshal(result, reply)
		}
		return fact(step, reply)
	}
	return w.run(connected, work, fallback)
}
