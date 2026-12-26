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
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type presetPlanRequest struct {
	File, Node string
	Options    json.RawMessage
}

func presetBudgetError(selected, required int, mode string) error {
	msg := "The total deadline must cover the fixed workload and minimum cleanup/partial-evidence reserve"
	if mode == "stage-sum" {
		msg = "The stage-sum deadline does not cover this unchanged preset and its lifecycle safety allowances"
	}
	f := checkpointFault("HTTP_PRESET_BUDGET_INSUFFICIENT", msg, 3)
	f.Details = orderedObjectJSON(map[string]any{"selectedBudgetMs": selected, "budgetMode": mode, "requiredBudgetMs": required, "normalEtaMilliseconds": nil, "changedParameters": []string{}, "suggestion": "Create a new plan with --budget-ms " + strconv.Itoa(required) + "; inspect http preset show quick. The engineering target is not a hard timeout."}, "selectedBudgetMs budgetMode requiredBudgetMs normalEtaMilliseconds changedParameters suggestion")
	return f
}

func newPresetPlanner(ctx context.Context, dist string, r presetPlanRequest, contracts map[string]json.RawMessage) (*presetPlanner, error) {
	opts, err := normalizeConfig(contracts, "http-preset-plan-options", r.Options)
	if err != nil {
		if errors.Is(err, errProtocolCompatibility) {
			return nil, presetOptionProblem(r.Options, contracts["http-preset-plan-options"])
		}
		return nil, err
	}
	var op struct {
		Preset, Out, BudgetMode string
		BudgetMs                *int
		DryRun                  bool
	}
	if json.Unmarshal(opts, &op) != nil {
		return nil, errProtocolCompatibility
	}
	catalog, err := readHTTPPresetCatalog(dist, contracts)
	if err != nil {
		return nil, err
	}
	var chosen httpPresetRow
	for i, id := range httpPresetIDs {
		if id == op.Preset {
			chosen = catalog.Presets[i]
			break
		}
	}
	if chosen.Definition == nil {
		return nil, errProtocolCompatibility
	}
	d, _ := readGraphState(chosen.Definition)
	if string(d.get("planImplemented")) != "true" {
		f := checkpointFault("HTTP_PRESET_NOT_IMPLEMENTED", "This preset is a versioned design and has no executable implementation", 3)
		f.Details = orderedObjectJSON(map[string]any{"preset": op.Preset, "version": d.get("version"), "suggestion": "Use --preset quick for the implemented planning path; standard/full never fall back silently"}, "preset version suggestion")
		return nil, f
	}
	dir, err := configAbs(op.Out)
	if err != nil {
		return nil, err
	}
	project, err := readPresetProject(r.File, contracts)
	if err != nil {
		return nil, err
	}
	if c := project.Sources["build"].data.values["sourceCommit"]; c != nil {
		if _, ok := c.(string); !ok {
			return nil, errProtocolCompatibility
		}
	}
	var shape struct {
		Workload struct {
			CaseIDs, Loads                []json.RawMessage
			Repeats, WarmupMs, DurationMs int
		}
		BlockIDs         []string
		LifecycleBudgets struct{ SettleMs, StopMs, MaxTotalMilliseconds int }
	}
	if json.Unmarshal(chosen.Definition, &shape) != nil {
		return nil, errProtocolCompatibility
	}
	selected := shape.LifecycleBudgets.MaxTotalMilliseconds
	if op.BudgetMs != nil {
		selected = *op.BudgetMs
	}
	w, b := shape.Workload, shape.LifecycleBudgets
	work := float64(2*len(shape.BlockIDs)) * (float64(len(w.CaseIDs)*len(w.Loads))*float64(w.Repeats)*float64(w.WarmupMs+w.DurationMs) + float64(b.SettleMs))
	minimum := work + float64(b.StopMs) + 10000
	if minimum > maxJSSafeInteger {
		return nil, errProtocolCompatibility
	}
	if op.BudgetMode == "total" && float64(selected) < minimum {
		return nil, presetBudgetError(selected, int(minimum), op.BudgetMode)
	}
	node := r.Node
	if node == "" && project.project.values["schemaVersion"] != 2.0 {
		var ok bool
		node, ok = httpWorkflowNode(ctx)
		if !ok {
			return nil, errProtocolCompatibility
		}
	}
	workload, _ := readGraphState(d.get("workload"))
	analysis, _ := readGraphState(d.get("analysis"))
	lifecycle, _ := readGraphState(d.get("lifecycleBudgets"))
	return &presetPlanner{dist: dist, toolRoot: filepath.Dir(dist), node: node, directory: dir, id: project.project.values["id"].(string) + "-" + op.Preset,
		mode: op.BudgetMode, dry: op.DryRun, budget: selected, project: project, preset: chosen, catalogSHA: catalog.CatalogSHA256, definition: d, workload: workload, analysis: analysis, lifecycle: lifecycle, contracts: contracts}, nil
}

func (p *presetPlanner) details(preview *presetExpansion) (*graphState, error) {
	d := p.definition
	identity := orderedObjectJSON(map[string]any{"id": d.get("id"), "version": d.get("version"), "definitionSha256": p.preset.SHA256}, "id version definitionSha256")
	eng, _ := readGraphState(d.get("engineeringTargetMilliseconds"))
	eng.set("validated", false)
	runtime := p.project.Sources["runtime"].data
	rt, _ := readGraphState(runtime.raw)
	target, _ := readGraphState(p.project.Target)
	resources := orderedObjectJSON(map[string]any{"target": target.get("budget"), "jvm": target.get("jvm"), "driver": rt.get("driver"), "collector": rt.get("collector"), "supervisor": rt.get("supervisor")}, "target jvm driver collector supervisor")
	compatibility, err := presetRuntimeCompatibility(p.toolRoot, runtime.values)
	if err != nil {
		return nil, err
	}
	if raw := rt.get("sourceRoot"); len(raw) > 0 {
		compatibility["declaredSourceRoot"] = raw
	}
	compat := orderedObjectJSON(compatibility, "planningToolSourceRoot declaredSourceRoot sourceRootMatchesCurrentTool actualNodeAndSourceVerification")
	vals := map[string]any{"preset": identity, "scope": d.get("scope"), "actualCaseIds": p.workload.get("caseIds"), "actualCoverage": "subset",
		"engineeringTargetMilliseconds": eng.wire(), "estimate": preview.comparison.get("estimate"), "samplingBounds": preview.comparison.get("samplingBounds"), "selectedBudgetMs": p.budget, "budgetMode": p.mode, "budgetSemantics": presetBudgetNote(p.mode), "resources": resources,
		"statisticsAccepted": false, "performanceAccepted": false, "executionReady": false, "runtimeCompatibility": compat,
		"pending":     []string{"existing comparison prepare must bind actual source/JDK/image and validate runtime resources", "real quick runtime validation", "repeatability/headroom/observer-cost/warmup qualification"},
		"limitations": d.get("limitations")}
	return readGraphState(orderedObjectJSON(vals, "preset scope actualCaseIds actualCoverage engineeringTargetMilliseconds estimate samplingBounds selectedBudgetMs budgetMode budgetSemantics resources statisticsAccepted performanceAccepted executionReady runtimeCompatibility pending limitations"))
}

func (p *presetPlanner) preview(ctx context.Context) (result *presetExpansion, failure error) {
	root, err := os.MkdirTemp("", "hgbench-preset-preview-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if e := os.RemoveAll(root); e != nil {
			result = nil
			failure = presetFileError{artifactIO("rm", root, e)}
		}
	}()
	n := p.budget
	if p.mode == "stage-sum" {
		var standard int
		_ = json.Unmarshal(p.lifecycle.get("maxTotalMilliseconds"), &standard)
		n = max(n, standard)
	}
	preview, err := p.expand(ctx, root, n)
	if err != nil {
		return nil, err
	}
	var cost struct{ SafetyUpperBoundMilliseconds int }
	if json.Unmarshal(preview.comparison.get("estimate"), &cost) != nil {
		return nil, errProtocolCompatibility
	}
	if p.mode == "stage-sum" && p.budget < cost.SafetyUpperBoundMilliseconds {
		return nil, presetBudgetError(p.budget, cost.SafetyUpperBoundMilliseconds, p.mode)
	}
	return preview, nil
}

func (p *presetPlanner) publish(ctx context.Context, details *graphState) (*graphState, error) {
	built, err := p.expand(ctx, p.directory, p.budget)
	if err != nil {
		return nil, err
	}
	plan := newGraphState()
	plan.set("schemaVersion", 2)
	plan.set("kind", "http-preset-plan")
	presetAddProperties(plan, details)
	for _, k := range []string{"estimate", "samplingBounds"} {
		plan.set(k, built.comparison.get(k))
	}
	plan.set("comparisonPlanDigest", built.comparison.get("planDigest"))
	plan.set("contentDigest", built.comparison.get("contentDigest"))
	plan.set("comparisonDirectory", "comparison")
	plan.set("runtimeFile", "project/runtime.json")
	plan.set("bindingFile", "preset-binding.json")
	if err := savePresetJSON(filepath.Join(p.directory, "preset-plan.json"), plan.wire()); err != nil {
		return nil, err
	}
	files, err := presetInventory(ctx, p.directory)
	if err != nil {
		return nil, err
	}
	lock := orderedObjectJSON(map[string]any{"schemaVersion": 1, "kind": "http-preset-plan-lock", "files": files}, "schemaVersion kind files")
	if err := savePresetJSON(filepath.Join(p.directory, "preset.lock.json"), lock); err != nil {
		return nil, err
	}
	comp, runtime := filepath.Join(p.directory, "comparison"), filepath.Join(p.directory, "project", "runtime.json")
	details.set("directory", p.directory)
	details.set("written", true)
	details.set("executed", false)
	details.set("planDigest", built.comparison.get("planDigest"))
	details.set("comparisonDirectory", comp)
	details.set("runtimeFile", runtime)
	details.set("nextActions", []nextCommand{{"read", []string{"hgbench", "http", "preset", "verify", p.directory}}, {"write", []string{"hgbench", "http", "comparison", "prepare", runtime, "--plan", comp, "--out", p.directory + "-attempt"}}})
	return details, nil
}

func (r presetPlanRequest) plan(ctx context.Context, dist string, contracts map[string]json.RawMessage) (json.RawMessage, error) {
	p, err := newPresetPlanner(ctx, dist, r, contracts)
	if err != nil {
		return nil, err
	}
	preview, err := p.preview(ctx)
	if err != nil {
		return nil, err
	}
	details, err := p.details(preview)
	if err != nil {
		return nil, err
	}
	if p.dry {
		request := preview.request
		budgets, _ := readGraphState(request.get("budgets"))
		budgets.set("maxTotalMilliseconds", p.budget)
		analysis, _ := readGraphState(request.get("analysis"))
		seeds := orderedObjectJSON(map[string]any{"order": request.get("orderSeed"), "resample": analysis.get("resampleSeed")}, "order resample")
		expanded := orderedObjectJSON(map[string]any{"workload": p.workload.wire(), "analysis": analysis.wire(), "lifecycleBudgets": budgets.wire(), "comparison": request.get("comparison"), "modes": request.get("modes"), "blockIds": request.get("blockIds"), "seeds": seeds}, "workload analysis lifecycleBudgets comparison modes blockIds seeds")
		details.set("directory", p.directory)
		details.set("written", false)
		details.set("executed", false)
		details.set("planDigest", nil)
		details.set("expanded", expanded)
		return details.wire(), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.Mkdir(p.directory, 0700); err != nil {
		f := checkpointFault("HTTP_PRESET_OUTPUT_EXISTS", "Choose a new output directory with an existing parent", 4)
		f.Details, _ = jsJSON(map[string]string{"directory": p.directory})
		return nil, f
	}
	result, err := p.publish(ctx, details)
	if err != nil {
		// The reserved output belongs to this invocation. Never re-enter the planner
		// after publication begins, even if a provider or the filesystem changes.
		if errors.Is(err, errProtocolCompatibility) {
			err = errors.New("Preset inputs changed or could not be read during publication")
		}
		var reason any = err.Error()
		f := commandFault(err)
		if f.Code != "INTERNAL_ERROR" {
			details := map[string]any{"code": f.Code, "message": f.Message}
			if len(f.Details) > 0 {
				details["details"] = f.Details
			}
			reason = orderedObjectJSON(details, "code message details")
		}
		raw := orderedObjectJSON(map[string]any{"error": reason, "partialPreserved": true, "executed": false}, "error partialPreserved executed")
		if writeErr := savePresetJSON(filepath.Join(p.directory, "failure.json"), raw); writeErr != nil {
			return nil, writeErr
		}
		return nil, err
	}
	return result.wire(), nil
}

func presetPlanSDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var r presetPlanRequest
	if in.Decode(&r) != nil {
		return commandError("INTERNAL_ERROR", "Invalid HTTP preset plan request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	data, err := r.plan(ctx, dist, installedConfigContracts(dist))
	return presetSDKResult("http.preset.plan", data, err)
}
func presetSDKResult(command string, data any, err error) int {
	if errors.Is(err, errProtocolCompatibility) {
		return output(command, nil, false)
	}
	var fileError presetFileError
	if errors.As(err, &fileError) {
		return output(command, map[string]any{"$file": fileError.fault}, false)
	}
	if err != nil {
		return commandOutcome(err)
	}
	return output(command, data, false)
}
func presetPlanCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	opts := a.optionValues()
	file := opts["project"].(string)
	delete(opts, "project")
	if value, ok := opts["budgetMs"]; ok {
		n, ok := optionNumber(value)
		if !ok {
			if id := asText(opts["preset"]); id != "" && id != "quick" {
				return 0, false
			}
			diagnostic := configDiagnostics{}
			valueText := strings.Trim(asText(value), ecmaWhitespace)
			if valueText == "Infinity" || valueText == "-Infinity" || valueText == "+Infinity" || math.IsInf(n, 0) {
				n = math.Inf(1)
			} else {
				n = math.NaN()
			}
			diagnostic.number(n, &configRule{Type: "integer"}, []any{"budgetMs"})
			return commandOutcome(diagnostic.problem("HTTP_PRESET_OPTIONS_INVALID", invalidPresetOptions)), true
		}
		opts["budgetMs"] = n
	}
	options, err := jsJSON(opts)
	if err != nil {
		return 0, false
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := (presetPlanRequest{File: file, Options: options}).plan(ctx, dist, contracts)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandOutcome(err), true
	}
	var receipt struct{ NextActions []nextCommand }
	_ = json.Unmarshal(result, &receipt)
	next := []any{}
	for _, x := range receipt.NextActions {
		next = append(next, x)
	}
	return outputNext("http.preset.plan", runtimeWireValue(result), pretty, next), true
}
