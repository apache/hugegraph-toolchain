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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

type confirmationWorkflowRequest struct {
	Action, File, Out, Node, Adapter string
	DryRun, Independence             bool
}
type confirmationWorkflow struct {
	confirmationWorkflowRequest
	peer                    *workflowProcess
	inputs                  *confirmationInputs
	dist, root              string
	lock                    capacityFileLock
	lockRaw                 []byte
	fileBytes               int64
	maxPlanBytes            int64
	selection, independence json.RawMessage
}

func (w *confirmationWorkflow) ask(step any, reply any) error {
	if w.peer == nil {
		return invalidConfirmation()
	}
	raw, err := jsJSON(step)
	if err != nil {
		return err
	}
	msg, err := w.peer.ask(raw)
	if err != nil {
		return err
	}
	return decodeComponentFact(msg, reply)
}

func (w *confirmationWorkflow) checkMembers(ctx context.Context) error {
	size, ok, err := verifyStudyMembers(ctx, w.root, "confirmation.lock.json", w.lock)
	if errors.Is(err, errProtocolCompatibility) {
		err = w.ask(map[string]any{"action": "members", "root": w.root}, &size)
		ok = err == nil
	}
	if err != nil {
		return err
	}
	if !ok {
		return confirmationFault("PLAN_CHANGED", nil)
	}
	w.fileBytes = size
	return nil
}

func (w *confirmationWorkflow) readLock(ctx context.Context) error {
	if w.inputs != nil {
		var err error
		w.root, err = confirmationPhysical(w.File)
		if err != nil {
			return err
		}
		info, err := os.Lstat(w.root)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return confirmationFault("PLAN_TYPE", nil)
		}
		w.lockRaw, err = confirmationFile(filepath.Join(w.root, "confirmation.lock.json"))
		if err != nil {
			return err
		}
		w.lock, err = confirmationLock(w.lockRaw, false)
		if err != nil {
			return err
		}
		return w.checkMembers(ctx)
	}
	var start struct {
		Root    string
		LockRaw []byte
	}
	if err := w.ask(map[string]any{"action": "lock", "file": w.File}, &start); err != nil {
		return err
	}
	if !filepath.IsAbs(start.Root) || json.Unmarshal(bytes.TrimPrefix(start.LockRaw, []byte{0xef, 0xbb, 0xbf}), &w.lock) != nil {
		return errors.New("Invalid confirmation lock response")
	}
	w.root, w.lockRaw = start.Root, start.LockRaw
	return w.checkMembers(ctx)
}

func (w *confirmationWorkflow) snapshots(ctx context.Context) error {
	for _, name := range []string{"request.json", "project/settings.json", "project/project.json", "project/build.json", "project/settings.original.json", "project/environment.json", "project/runtime.json", "source-report.json", "source-report.lock.json"} {
		if err := ctx.Err(); err != nil {
			return err
		}
		var raw []byte
		var err error
		if w.inputs != nil {
			raw, err = w.inputs.snapshot(name)
		} else {
			err = w.ask(map[string]string{"action": "snapshot", "name": name}, &raw)
		}
		if err != nil {
			return err
		}
		path := filepath.Join(w.root, name)
		if name == "project/settings.json" {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return presetFileError{artifactIO("mkdir", filepath.Dir(path), err)}
			}
		}
		if err := writePresetBytes(path, raw); err != nil {
			return err
		}
	}
	return nil
}

// Release the source process before committing the final lock or returning a
// verification result. A complete JSON frame alone does not prove a clean exit.
func (w *confirmationWorkflow) join(ctx context.Context) error {
	if w.peer == nil {
		return ctx.Err()
	}
	err := w.peer.close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("Confirmation source component: %w", err)
	}
	return nil
}

type confirmationRecipe struct {
	Binding json.RawMessage
	Points  confirmationPointsRequest
}

func (w *confirmationWorkflow) checkResources() error {
	if w.inputs != nil {
		return w.inputs.resources()
	}
	return w.ask(map[string]string{"action": "resources"}, nil)
}
func (w *confirmationWorkflow) finish(ctx context.Context, verify bool) (json.RawMessage, error) {
	var recipe confirmationRecipe
	var err error
	if w.inputs != nil {
		recipe, err = w.inputs.recipe(w)
	} else {
		err = w.ask(map[string]any{"action": "inputs", "root": w.root, "selection": w.selection}, &recipe)
	}
	if err != nil {
		return nil, err
	}
	if !verify {
		if err := savePresetJSON(filepath.Join(w.root, "confirmation-binding.json"), recipe.Binding); err != nil {
			return nil, err
		}
		if err := w.snapshots(ctx); err != nil {
			return nil, err
		}
		shared, err := capacitySharedEvidence(w.root)
		if err != nil {
			if !errors.Is(err, errProtocolCompatibility) {
				return nil, err
			}
			if err = w.ask(map[string]any{"action": "shared", "root": w.root}, &shared); err != nil {
				return nil, err
			}
		}
		recipe.Points.OriginalShared = shared
	}
	if recipe.Points.Action != w.Action || recipe.Points.Root != w.root || recipe.Points.MaxPlanBytes != w.maxPlanBytes {
		return nil, errors.New("Unexpected confirmation point inputs")
	}
	points, err := recipe.Points.run(ctx, w.dist)
	if errors.Is(err, errProtocolCompatibility) {
		err = w.ask(map[string]any{"action": "remaining-points", "root": w.root, "shared": recipe.Points.OriginalShared}, &points)
	}
	if err != nil {
		return nil, err
	}
	var plan json.RawMessage
	if w.inputs != nil {
		plan, err = w.inputs.summary(w.selection, points)
	} else {
		err = w.ask(map[string]any{"action": "summary", "points": points}, &plan)
	}
	if err != nil {
		return nil, err
	}
	obj, err := readGraphState(plan)
	if err != nil {
		return nil, err
	}
	if verify {
		path := filepath.Join(w.root, "confirmation-plan.json")
		mismatch := confirmationFault("PLAN_SEMANTICS", nil)
		err = capacityMatchFile(path, plan, mismatch)
		if errors.Is(err, errProtocolCompatibility) {
			var match bool
			err = w.ask(map[string]any{"action": "match", "root": w.root, "plan": plan}, &match)
			if err == nil && !match {
				err = mismatch
			}
		}
		if err != nil {
			return nil, err
		}
		path = filepath.Join(w.root, "confirmation.lock.json")
		raw, err := confirmationFile(path)
		if err != nil {
			return nil, err
		}
		if w.fileBytes+int64(len(raw)) > w.maxPlanBytes {
			return nil, confirmationFault("PLAN_BUDGET", nil)
		}
		if err = w.checkMembers(ctx); err != nil {
			return nil, err
		}
		raw, err = confirmationFile(path)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(raw, w.lockRaw) {
			return nil, confirmationFault("PLAN_CHANGED", nil)
		}
		if err = w.join(ctx); err != nil {
			return nil, err
		}
		result := map[string]any{"directory": w.root, "planDigest": obj.get("planDigest"), "contentDigest": w.lock.ContentDigest, "plan": plan, "points": points, "valid": true, "executionReady": false, "executed": false, "performanceAccepted": false}
		if w.Independence {
			result["sourceIndependence"] = w.independence
		}
		return orderedObjectJSON(result, "directory planDigest contentDigest plan points valid executionReady executed performanceAccepted sourceIndependence"), nil
	}
	if err := savePresetJSON(filepath.Join(w.root, "confirmation-plan.json"), plan); err != nil {
		return nil, err
	}
	lock, err := prepareStudyLock(ctx, w.root, w.maxPlanBytes, true)
	if errors.Is(err, errProtocolCompatibility) {
		err = w.ask(map[string]any{"action": "lock-body", "root": w.root}, &lock)
	}
	if err != nil {
		return nil, err
	}
	if err = w.join(ctx); err != nil {
		return nil, err
	}
	if err = writePresetBytes(filepath.Join(w.root, "confirmation.lock.json"), lock.Body); err != nil {
		return nil, err
	}
	digest := lock.Digest
	obj.set("directory", w.Out)
	if w.DryRun {
		obj.set("contentDigest", nil)
	} else {
		obj.set("contentDigest", digest)
	}
	obj.set("written", !w.DryRun)
	next := []nextCommand{}
	if !w.DryRun {
		next = append(next, nextCommand{"read", []string{"hgbench", "http", "capacity", "confirmation", "verify", w.Out}})
	}
	obj.set("nextActions", next)
	return obj.wire(), nil
}

func (r confirmationWorkflowRequest) run(ctx context.Context, dist string) (result json.RawMessage, failure error) {
	verify := r.Action == "verify"
	if !verify && (r.Action != "plan" || r.Out == "") {
		return nil, confirmationFault("OPTIONS", nil)
	}
	w := confirmationWorkflow{confirmationWorkflowRequest: r, dist: dist}
	var err error
	if nativeComponentEnabled(r.Node) && (r.Adapter == "" || r.Adapter == filepath.Join(dist, "http-capacity-confirmation.js")) {
		w.inputs = &confirmationInputs{}
	} else {
		node := r.Node
		if node == "" {
			node = os.Getenv("HGBENCH_NODE")
		}
		if node == "" {
			node = "node"
		}
		program, err := exec.LookPath(node)
		if err != nil {
			return nil, err
		}
		adapter := r.Adapter
		if adapter == "" {
			adapter = filepath.Join(dist, "http-capacity-confirmation.js")
		}
		w.peer, err = startWorkflowProcess(ctx, program, adapter, "--confirmation-facts")
		if err != nil {
			return nil, err
		}
		defer w.peer.close()
	}
	file := r.File
	if verify {
		if err = w.readLock(ctx); err != nil {
			return nil, err
		}
		file = w.root
	}
	var in confirmationSelectionInput
	var protected, refs []string
	if w.inputs != nil {
		v := w.inputs
		if err = v.open(ctx, dist, file, verify, r.Independence); err != nil {
			return nil, err
		}
		protected, refs = v.protected(dist)
		w.maxPlanBytes = v.admission.Budgets.Study.MaxPlanBytes
		w.independence = v.source.independence
		in.Request = &v.admission
		in.ID = evText(evDecode(v.request), "id")
		if json.Unmarshal(v.source.plan, &in.Plan) != nil || json.Unmarshal(v.source.report, &in.Report) != nil {
			return nil, invalidConfirmation()
		}
	} else {
		var reviewed json.RawMessage
		if err = w.ask(map[string]any{"action": "review", "file": file, "verify": verify, "independence": r.Independence}, &reviewed); err != nil {
			return nil, err
		}
		var meta struct {
			ProtectedPaths, SourcePaths []string
			SourceIndependence          json.RawMessage
			Request                     confirmationAdmission
		}
		if err = json.Unmarshal(reviewed, &meta); err != nil {
			return nil, err
		}
		protected, refs = meta.ProtectedPaths, meta.SourcePaths
		w.maxPlanBytes = meta.Request.Budgets.Study.MaxPlanBytes
		w.independence = meta.SourceIndependence
		if json.Unmarshal(reviewed, &in) != nil {
			if err = w.ask(map[string]string{"action": "selection"}, &w.selection); err != nil {
				return nil, err
			}
		}
	}
	if verify {
		if err = w.checkResources(); err != nil {
			return nil, err
		}
	}
	if w.selection == nil {
		w.selection, err = in.selectPoints()
	}
	if err != nil {
		return nil, err
	}
	if verify {
		return w.finish(ctx, true)
	}
	if w.inputs != nil && w.Node == "" && w.inputs.project.project.values["schemaVersion"] != 2.0 {
		if rows, _ := evView(w.selection).list("comparisons"); len(rows) > 0 {
			var ok bool
			w.Node, ok = httpWorkflowNode(ctx)
			if !ok {
				return nil, checkpointFault("HTTP_NODE_EXECUTOR_REQUIRED", "The selected project uses the node-http-v1 executor. Install Node.js to freeze this comparison.", 2)
			}
		}
	}
	if err = w.checkResources(); err != nil {
		return nil, err
	}
	w.Out, err = confirmationDestination(r.Out, protected, refs)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	w.root, err = reserveConfirmation(w.Out, r.DryRun)
	if err != nil {
		return nil, err
	}
	if r.DryRun {
		defer func() {
			if e := os.RemoveAll(w.root); e != nil {
				result = nil
				failure = presetFileError{artifactIO("rm", w.root, e)}
			}
		}()
	}
	if err = w.checkResources(); err == nil {
		result, err = w.finish(ctx, false)
	}
	if err != nil && !r.DryRun {
		if e := recordHTTPPlanFailure(w.root, err); e != nil {
			return nil, e
		}
	}
	return result, err
}

func confirmationWorkflowSDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var r confirmationWorkflowRequest
	if in.Decode(&r) != nil {
		return commandError("INTERNAL_ERROR", "Invalid confirmation workflow request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	raw, err := r.run(ctx, dist)
	command := "http.capacity.confirmation." + r.Action
	if errors.Is(err, errProtocolCompatibility) {
		return commandOutcome(fmt.Errorf("Unrepresentable confirmation input: %w", err))
	}
	return componentFactSDKResult(command, raw, err)
}

func confirmationWorkflowCommand(a componentAction, dist string, pretty bool) (int, bool) {
	r := confirmationWorkflowRequest{File: a.Args[0].(string), Action: "verify"}
	if a.Path == "http capacity confirmation plan" {
		v := a.optionValues()
		r.Out = v["out"].(string)
		r.DryRun = v["dryRun"] == true
		r.Action = "plan"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	raw, err := r.run(ctx, dist)
	if err != nil {
		return commandOutcome(err), true
	}
	var result struct{ NextActions []nextCommand }
	if r.Action == "plan" {
		if err := json.Unmarshal(raw, &result); err != nil {
			return commandOutcome(err), true
		}
	}
	next := []any{}
	for _, n := range result.NextActions {
		next = append(next, n)
	}
	return outputNext("http.capacity.confirmation."+r.Action, runtimeWireValue(raw), pretty, next), true
}
