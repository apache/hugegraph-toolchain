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
	"maps"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

type presetVerified struct {
	Root       string          `json:"root"`
	Plan       json.RawMessage `json:"plan"`
	Binding    json.RawMessage `json:"binding"`
	Comparison json.RawMessage `json:"comparison"`
	Definition json.RawMessage `json:"definition"`
	Verified   bool            `json:"verified"`
	Accepted   bool            `json:"performanceAccepted"`
}

type presetDocument struct {
	raw    json.RawMessage
	values map[string]any
}

// An uncommon JS value stays with the original SDK decoder. In particular,
// isDeepStrictEqual distinguishes -0 from 0, even inside nested arrays.
func presetJSONCompatible(v any) bool {
	switch val := v.(type) {
	case float64:
		return val != 0 || !math.Signbit(val)
	case map[string]any:
		for key, x := range val {
			if key == "__proto__" || !presetJSONCompatible(x) {
				return false
			}
		}
	case []any:
		for _, x := range val {
			if !presetJSONCompatible(x) {
				return false
			}
		}
	}
	return true
}

func presetObject(raw json.RawMessage) (presetDocument, error) {
	var values map[string]any
	if !utf8.Valid(raw) || unpairedJSONSurrogate(raw) || json.Unmarshal(raw, &values) != nil || values == nil || !presetJSONCompatible(values) {
		return presetDocument{}, errProtocolCompatibility
	}
	return presetDocument{bytes.TrimSpace(raw), values}, nil
}
func readPresetDocument(path string) (presetDocument, error) {
	raw, _, err := presetInput(path)
	if err != nil {
		return presetDocument{}, err
	}
	return presetObject(raw)
}
func presetBindError(msg string) error { return checkpointFault("HTTP_PRESET_BINDING_INVALID", msg, 2) }
func normalizedPresetTarget(contracts map[string]json.RawMessage, raw json.RawMessage) (*graphState, error) {
	obj, err := readGraphState(raw)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	if mode := obj.get("mode"); len(mode) == 0 || string(mode) == "null" {
		obj.set("mode", "forward")
	}
	target, err := normalizeConfig(contracts, "http-environment-settings", obj.wire())
	if err != nil {
		return nil, err
	}
	return readGraphState(target)
}

func validPresetExecutor(project, runtime map[string]any) bool {
	if runtime["schemaVersion"] != project["schemaVersion"] {
		return false
	}
	exec, has := runtime["executor"]
	if project["schemaVersion"] == 1.0 {
		return !has
	}
	expected, _ := project["executor"].(map[string]any)
	actual, _ := exec.(map[string]any)
	driver, _ := runtime["driver"].(map[string]any)
	return evidenceFields(actual, map[string]any{"engine": expected["engine"], "binary": expected["binary"]}) &&
		evidenceFields(driver, map[string]any{"cpus": expected["cpuQuotaCores"], "memoryBytes": expected["maxRssBytes"]})
}

func presetLockFiles(path string) ([]presetFile, error) {
	raw, _, err := presetInput(path)
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	doc, err := presetObject(raw)
	if err != nil {
		return nil, err
	}
	v := doc.values
	rows, ok := v["files"].([]any)
	if !ok || len(v) != 3 || v["schemaVersion"] != 1.0 || v["kind"] != "http-preset-plan-lock" || len(rows) > 1000 {
		return nil, errProtocolCompatibility
	}
	files := make([]presetFile, 0, len(rows))
	for _, r := range rows {
		entry, _ := r.(map[string]any)
		path, ok := entry["path"].(string)
		sum, _ := entry["sha256"].(string)
		if len(entry) != 3 || !ok || !withinInt(entry["bytes"], 0, maxJSSafeInteger) || !digestPattern.MatchString(sum) {
			return nil, errProtocolCompatibility
		}
		files = append(files, presetFile{path, int(entry["bytes"].(float64)), sum})
	}
	return files, nil
}

const presetPrepareNote = "pending existing comparison prepare; no runtime is changed by this planner"

func presetBudgetNote(mode string) string {
	if mode == "total" {
		return "One controller-start hard deadline covers verification, all arms, cleanup and evidence; a timeout retains partial planned denominators. Stage maxima are caps, not accumulated minimums."
	}
	return "Selected total must cover the sum of every declared stage maximum and final analysis allowance; legacy planning minimum is retained."
}

var presetSourceRoles = []string{"build", "settings", "environment", "runtime"}

func presetSourceName(role string) string {
	if role == "settings" {
		return "settings.original.json"
	}
	return role + ".json"
}

func verifyPresetSources(root string, binding map[string]any) error {
	files, ok := binding["sourceFiles"].(map[string]any)
	if !ok || len(files) != 4 {
		return errProtocolCompatibility
	}
	for _, role := range presetSourceRoles {
		file, _ := files[role].(map[string]any)
		path, _ := file["path"].(string)
		sum, _ := file["sha256"].(string)
		if len(file) != 3 || path == "" || !digestPattern.MatchString(sum) || !withinInt(file["bytes"], 0, 8<<20) {
			return errProtocolCompatibility
		}
	}
	for _, role := range presetSourceRoles {
		file := files[role].(map[string]any)
		raw, sum, err := presetInput(filepath.Join(root, "project", presetSourceName(role)))
		if err != nil {
			return err
		}
		if sum != file["sha256"] || float64(len(raw)) != file["bytes"] {
			f := checkpointFault("HTTP_PRESET_BINDING_INVALID", "Copied project source differs from the preset evidence", 2)
			f.Details, _ = jsJSON(map[string]string{"role": role})
			return f
		}
	}
	return nil
}

func presetRuntimeCompatibility(tool any, runtime map[string]any) (map[string]any, error) {
	src, sourceOK := runtime["sourceRoot"].(string)
	base, toolOK := tool.(string)
	matches := false
	if sourceOK && toolOK {
		a, err := configAbs(src)
		if err != nil {
			return nil, err
		}
		b, err := configAbs(base)
		if err != nil {
			return nil, err
		}
		matches = a == b
	}
	return map[string]any{"planningToolSourceRoot": tool, "declaredSourceRoot": runtime["sourceRoot"], "sourceRootMatchesCurrentTool": matches, "actualNodeAndSourceVerification": presetPrepareNote}, nil
}
func presetModes(project map[string]any) map[string]any {
	if project["comparison"] == "aa" {
		return map[string]any{"A": project["aaMode"], "B": project["aaMode"]}
	}
	return map[string]any{"A": "forward", "B": "embedded"}
}

type presetBindings struct {
	plan, binding, project, request, source, rawPlan, runtime, target, comparison, definition map[string]any
}

func (v presetBindings) verify(catalog httpPresetCatalog) error {
	d, p, b, r := v.definition, v.plan, v.binding, v.request
	// Missing JS properties differ from an explicit JSON null in deep comparisons.
	for _, key := range []string{"driver", "collector", "supervisor"} {
		if _, ok := v.runtime[key]; !ok {
			return errProtocolCompatibility
		}
	}
	for _, key := range []string{"estimate", "samplingBounds", "contentDigest", "planDigest"} {
		if _, ok := v.comparison[key]; !ok {
			return errProtocolCompatibility
		}
	}
	if _, ok := b["budgetMs"]; !ok {
		return errProtocolCompatibility
	}
	w, wOK := d["workload"].(map[string]any)
	analysis, aOK := d["analysis"].(map[string]any)
	latency, lOK := analysis["latency"].(map[string]any)
	key, qOK := latency["quantile"].(string)
	budget, bOK := d["lifecycleBudgets"].(map[string]any)
	eng, eOK := d["engineeringTargetMilliseconds"].(map[string]any)
	if !wOK || !aOK || !lOK || !qOK || !bOK || !eOK {
		return errProtocolCompatibility
	}
	current, err := presetObject(catalog.Presets[0].Definition)
	if err != nil {
		return err
	}
	id := v.project["id"].(string) + "-quick"
	version, _ := d["version"].(string)
	mode, _ := b["budgetMode"].(string)
	v2 := p["schemaVersion"] == 2.0 && b["schemaVersion"] == 2.0
	if v2 && mode != "total" && mode != "stage-sum" {
		return presetBindError("Unknown frozen preset budget mode")
	}
	expectedBudget := maps.Clone(budget)
	expectedBudget["maxTotalMilliseconds"] = b["budgetMs"]
	planScope := map[string]any{"scope": d["scope"], "actualCoverage": "subset", "actualCaseIds": w["caseIds"], "statisticsAccepted": false, "performanceAccepted": false, "limitations": d["limitations"]}
	plan := maps.Clone(planScope)
	identity := map[string]any{"id": d["id"], "version": d["version"], "definitionSha256": catalog.Presets[0].SHA256}
	engineering := maps.Clone(eng)
	engineering["validated"] = false
	resources := map[string]any{"target": v.target["budget"], "jvm": v.target["jvm"], "driver": v.runtime["driver"], "collector": v.runtime["collector"], "supervisor": v.runtime["supervisor"]}
	tool, hasTool := b["planningToolSourceRoot"]
	if !hasTool {
		return errProtocolCompatibility
	}
	compat, err := presetRuntimeCompatibility(tool, v.runtime)
	if err != nil {
		return err
	}
	maps.Copy(plan, map[string]any{"kind": "http-preset-plan", "preset": identity, "estimate": v.comparison["estimate"], "samplingBounds": v.comparison["samplingBounds"], "engineeringTargetMilliseconds": engineering, "executionReady": false, "resources": resources, "runtimeCompatibility": compat, "contentDigest": v.comparison["contentDigest"], "comparisonPlanDigest": v.comparison["planDigest"], "comparisonDirectory": "comparison", "runtimeFile": "project/runtime.json", "bindingFile": "preset-binding.json"})
	bind := maps.Clone(planScope)
	maps.Copy(bind, map[string]any{"kind": "http-preset-binding", "preset": d["id"], "version": version, "projectId": v.project["id"], "primaryLatency": key, "descriptiveLatency": []any{"p95"}, "reliableP99Claimed": false, "smallDifferenceClaimed": false, "definitionSha256": catalog.Presets[0].SHA256, "catalogSha256": catalog.CatalogSHA256})
	expectedAnalysis := maps.Clone(analysis)
	expectedAnalysis["resampleSeed"] = id + ":" + version + ":resample"
	request := map[string]any{"schemaVersion": 1.0, "id": id, "purpose": "functional", "comparison": v.project["comparison"], "modes": presetModes(v.project), "orderSeed": id + ":" + version + ":order", "analysis": expectedAnalysis, "budgets": expectedBudget}
	if v2 {
		expectedBudget["budgetMode"] = mode
		request["schemaVersion"] = 3.0
		request["metricRoles"] = map[string]any{"latency": "inference", "goodput": "inference"}
		maps.Copy(plan, map[string]any{"selectedBudgetMs": b["budgetMs"], "budgetMode": mode, "budgetSemantics": presetBudgetNote(mode)})
	} else {
		plan["selectedSafetyBudgetMs"] = b["budgetMs"]
		plan["schemaVersion"] = 1.0
		bind["schemaVersion"] = 1.0
	}
	invalid := presetBindError("Frozen preset identity, subset or parameters do not match the comparison")
	if !evidenceFields(p, plan) || !evidenceFields(b, bind) || !evidenceFields(r, request) || !reflect.DeepEqual(d, current.values) {
		return invalid
	}
	benchmark, ok := v.source["benchmark"].(map[string]any)
	if !ok {
		return errProtocolCompatibility
	}
	for k, x := range w {
		fields := v.source
		if k == "caseIds" {
			fields = benchmark
		}
		if !evidenceFields(fields, map[string]any{k: x}) {
			return invalid
		}
	}
	blocks, ok := v.rawPlan["blocks"].([]any)
	if !ok {
		return errProtocolCompatibility
	}
	ids := make([]any, 0, len(blocks))
	for _, item := range blocks {
		row, ok := item.(map[string]any)
		if !ok {
			return errProtocolCompatibility
		}
		ids = append(ids, row["id"])
	}
	if !reflect.DeepEqual(ids, d["blockIds"]) {
		return invalid
	}
	metrics, ok := v.rawPlan["metricBindings"].([]any)
	if !ok {
		return errProtocolCompatibility
	}
	for _, metric := range metrics {
		row, ok := metric.(map[string]any)
		if !ok {
			return errProtocolCompatibility
		}
		if row["kind"] == "latency" {
			path, ok := row["valuePath"].(string)
			if !ok {
				return errProtocolCompatibility
			}
			if !strings.HasSuffix(path, "."+key) {
				return invalid
			}
		}
	}
	return nil
}

func verifyPreset(ctx context.Context, dist, dir, node string, contracts map[string]json.RawMessage) (*presetVerified, error) {
	absolute, err := configAbs(dir)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	root, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, publicFilesystemError("realpath", absolute, err)
	}
	expected, err := presetLockFiles(filepath.Join(root, "preset.lock.json"))
	if err != nil {
		return nil, err
	}
	files, err := presetInventory(ctx, root)
	if err != nil {
		return nil, err
	}
	files = slices.DeleteFunc(files, func(f presetFile) bool { return f.Path == "preset.lock.json" })
	if !slices.Equal(files, expected) {
		return nil, checkpointFault("HTTP_PRESET_PLAN_CHANGED", "Preset plan files differ from their frozen lock", 2)
	}
	load := func(name string) (presetDocument, error) { return readPresetDocument(filepath.Join(root, name)) }
	plan, err := load("preset-plan.json")
	if err != nil {
		return nil, err
	}
	binding, err := load("preset-binding.json")
	if err != nil {
		return nil, err
	}
	bindingObj, _ := readGraphState(binding.raw)
	definition, err := normalizeConfig(contracts, "http-preset-definition", bindingObj.get("definition"))
	if err != nil {
		return nil, err
	}
	current, err := readHTTPPresetCatalog(dist, contracts)
	if err != nil {
		return nil, err
	}
	req := comparisonRequest{Component: "comparison-plan.mjs", Node: node, Args: []string{"--verify", filepath.Join(root, "comparison")}}
	rawComparison, err := req.data(ctx, dist)
	if err != nil {
		return nil, err
	}
	comparison, err := presetObject(rawComparison)
	if err != nil {
		return nil, err
	}
	source, err := load("comparison/inputs/profile.source.json")
	if err != nil {
		return nil, err
	}
	rawPlan, err := load("comparison/plan.json")
	if err != nil {
		return nil, err
	}
	project, err := load("project/project.json")
	if err != nil {
		return nil, err
	}
	normalized, err := normalizeConfig(contracts, "http-project", project.raw)
	if err != nil {
		return nil, err
	}
	project, err = presetObject(normalized)
	if err != nil {
		return nil, err
	}
	request, err := load("comparison/request.json")
	if err != nil {
		return nil, err
	}
	if err = verifyPresetSources(root, binding.values); err != nil {
		return nil, err
	}
	original, err := load("project/settings.original.json")
	if err != nil {
		return nil, err
	}
	target, err := normalizedPresetTarget(contracts, original.raw)
	if err != nil {
		return nil, err
	}
	target.remove("mode")
	target.set("purpose", "functional")
	wanted, err := prettyHTTPDocument(target.wire())
	if err != nil {
		return nil, err
	}
	for _, path := range []string{"project/settings.json", "comparison/inputs/settings.json"} {
		raw, _, err := presetInput(filepath.Join(root, path))
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(raw, wanted) {
			return nil, presetBindError("Normalized settings differ from the original resources or comparison")
		}
	}
	runtime, err := load("project/runtime.json")
	if err != nil {
		return nil, err
	}
	if !validPresetExecutor(project.values, runtime.values) {
		return nil, checkpointFault("HTTP_PROJECT_EXECUTOR_MISMATCH", "Project engine, binary and CPU/RSS limits must match the saved comparison runtime", 2)
	}
	if project.values["schemaVersion"] == 2.0 && !evidenceFields(source.values, map[string]any{"schemaVersion": 2.0, "executor": project.values["executor"]}) {
		return nil, presetBindError("Go profile differs from the explicit project executor")
	}
	d, err := presetObject(definition)
	if err != nil {
		return nil, err
	}
	settings, _ := presetObject(target.wire())
	v := presetBindings{plan.values, binding.values, project.values, request.values, source.values, rawPlan.values, runtime.values, settings.values, comparison.values, d.values}
	if err = v.verify(current); err != nil {
		return nil, err
	}
	raw, _, err := presetInput(filepath.Join(root, "comparison", "target-files.json"))
	if err != nil {
		return nil, err
	}
	var targetFiles []map[string]any
	if json.Unmarshal(raw, &targetFiles) != nil || targetFiles == nil {
		return nil, errProtocolCompatibility
	}
	_, sum, err := presetInput(filepath.Join(root, "preset-binding.json"))
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(targetFiles, func(entry map[string]any) bool { return entry["sha256"] == sum }) {
		return nil, presetBindError("Comparison does not bind the preset evidence attachment")
	}
	return &presetVerified{root, plan.raw, binding.raw, comparison.raw, definition, true, false}, nil
}

func presetVerifySDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var req struct{ Directory, Node string }
	if in.Decode(&req) != nil {
		return commandError("INTERNAL_ERROR", "Invalid preset verification request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	result, err := verifyPreset(ctx, dist, req.Directory, req.Node, installedConfigContracts(dist))
	return presetSDKResult("http.preset.verify", result, err)
}

func presetVerifyCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := verifyPreset(ctx, dist, a.Args[0].(string), os.Getenv("HGBENCH_NODE"), contracts)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandOutcome(err), true
	}
	wire, _ := jsJSON(result)
	return output("http.preset.verify", runtimeWireValue(wire), pretty), true
}
