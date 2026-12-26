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
	"os"
	"path/filepath"
	"syscall"
)

func writePresetBytes(path string, raw []byte) error {
	err := publishNewHTTPFile(path, raw)
	if err == nil {
		return nil
	}
	var link *os.LinkError
	if errors.As(err, &link) && (errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EPERM)) {
		// Filesystems without local hard links still support the original exclusive writer.
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return presetFileError{artifactIO("open", path, e)}
		}
		_, e = f.Write(raw)
		closeErr := f.Close()
		if e == nil {
			e = closeErr
		}
		if e != nil {
			return presetFileError{artifactIO("write", path, e)}
		}
		return nil
	}
	return presetFileError{artifactIO("open", path, err)}
}
func savePresetJSON(path string, raw json.RawMessage) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return presetFileError{artifactIO("mkdir", filepath.Dir(path), err)}
	}
	pretty, err := prettyHTTPDocument(raw)
	if err != nil {
		return err
	}
	return writePresetBytes(path, pretty)
}

type presetPlanner struct {
	dist, toolRoot, node, directory, id, mode string
	dry                                       bool
	budget                                    int
	project                                   *presetProject
	preset                                    httpPresetRow
	catalogSHA                                string
	definition, workload, analysis, lifecycle *graphState
	contracts                                 map[string]json.RawMessage
}
type presetExpansion struct {
	comparison, request *graphState
}

func presetAddProperties(dest, src *graphState) {
	for _, f := range src.fields {
		var key string
		_ = json.Unmarshal(f.key, &key)
		dest.set(key, f.value)
	}
}

func (p *presetPlanner) writePresetInputs(root string) error {
	dir := filepath.Join(root, "project")
	if err := os.Mkdir(dir, 0700); err != nil {
		return presetFileError{artifactIO("mkdir", dir, err)}
	}
	sources := newGraphState()
	for _, role := range presetSourceRoles {
		src := p.project.Sources[role]
		if err := writePresetBytes(filepath.Join(dir, presetSourceName(role)), src.Raw); err != nil {
			return err
		}
		sources.set(role, orderedObjectJSON(map[string]any{"path": src.Path, "sha256": src.SHA256, "bytes": len(src.Raw)}, "path sha256 bytes"))
	}
	if err := writePresetBytes(filepath.Join(dir, "project.json"), p.project.ProjectRaw); err != nil {
		return err
	}
	target, _ := readGraphState(p.project.Target)
	target.remove("mode")
	target.set("purpose", "functional")
	if err := savePresetJSON(filepath.Join(dir, "settings.json"), target.wire()); err != nil {
		return err
	}
	d := p.definition
	latency, _ := readGraphState(p.analysis.get("latency"))
	bind := map[string]any{
		"schemaVersion": 2, "kind": "http-preset-binding", "preset": d.get("id"), "version": d.get("version"),
		"definitionSha256": p.preset.SHA256, "catalogSha256": p.catalogSHA, "definition": p.preset.Definition, "scope": d.get("scope"),
		"projectId": p.project.project.values["id"], "planningToolSourceRoot": p.toolRoot, "actualCaseIds": p.workload.get("caseIds"),
		"actualCoverage": "subset", "primaryLatency": latency.get("quantile"), "descriptiveLatency": []string{"p95"},
		"reliableP99Claimed": false, "smallDifferenceClaimed": false, "budgetMs": p.budget, "budgetMode": p.mode, "sourceFiles": sources.wire(),
		"normalizations":     []string{"mode is selected by each comparison arm", "purpose is functional for quick screening; all resource settings are retained"},
		"statisticsAccepted": false, "performanceAccepted": false, "limitations": d.get("limitations"),
	}
	wire := orderedObjectJSON(bind, "schemaVersion kind preset version definitionSha256 catalogSha256 definition scope projectId planningToolSourceRoot actualCaseIds actualCoverage primaryLatency descriptiveLatency reliableP99Claimed smallDifferenceClaimed budgetMs budgetMode sourceFiles normalizations statisticsAccepted performanceAccepted limitations")
	return savePresetJSON(filepath.Join(root, "preset-binding.json"), wire)
}

func (p *presetPlanner) freezeProfile(ctx context.Context, root string) error {
	project := p.project.project.values
	build := p.project.Sources["build"]
	commit := build.data.values["sourceCommit"]
	if commit == nil {
		commit = build.SHA256
	}
	mode := project["aaMode"]
	if project["comparison"] != "aa" {
		mode = "forward-embedded"
	}
	target := orderedObjectJSON(map[string]any{"label": project["label"], "build": commit, "mode": mode, "environment": project["description"], "evidenceFiles": []string{filepath.Join(root, "preset-binding.json")}}, "label build mode environment evidenceFiles")
	settings := newGraphState()
	settings.set("schemaVersion", 1)
	settings.set("kind", "http-suite-settings")
	settings.set("name", p.id)
	presetAddProperties(settings, p.workload)
	settings.set("purpose", "functional")
	settings.set("endpoint", "http://127.0.0.1:18080/gremlin")
	settings.set("authorizationEnv", nil)
	settings.set("target", target)
	source, profile := filepath.Join(root, "profile.settings.json"), filepath.Join(root, "profile.json")
	if err := savePresetJSON(source, settings.wire()); err != nil {
		return err
	}
	return compileProjectProfile(ctx, p.dist, p.contracts, p.project, p.node, source, profile, filepath.Join(root, "http-plan"))
}

// Both preset and capacity compilation must bind the exact project executor
// and the same frozen HTTP snapshot before passing it to the paired planner.
func projectProfile(project *presetProject, contracts map[string]json.RawMessage, base json.RawMessage) (json.RawMessage, error) {
	// Frozen confirmation profiles use the suite generator directly.
	if project == nil || project.project.values["schemaVersion"] == 1.0 {
		return base, nil
	}
	obj, err := readGraphState(base)
	if err != nil {
		return nil, err
	}
	doc, err := readGraphState(project.Project)
	if err != nil {
		return nil, err
	}
	obj.remove("clockReference")
	obj.set("schemaVersion", 2)
	obj.set("executor", doc.get("executor"))
	return normalizeConfig(contracts, "http-go-profile", obj.wire())
}

func compileProjectProfile(ctx context.Context, dist string, contracts map[string]json.RawMessage, project *presetProject, node, source, profile, compile string) error {
	generated, err := generateConfig(dist, contracts, source, profile, true)
	if err != nil {
		return err
	}
	wire, err := projectProfile(project, contracts, generated.Profile)
	if err != nil {
		return err
	}
	if err := savePresetJSON(profile, wire); err != nil {
		return err
	}
	inspected, err := inspectConfig(dist, contracts, profile, false)
	if err != nil {
		return err
	}
	prepared := freezeHTTPInput(ctx, dist, profile, compile, node, inspected, false, 0, 0)
	if !prepared.Handled {
		return errProtocolCompatibility
	}
	_, err = completeHTTPPreparation(ctx, dist, prepared, false)
	return err
}

func (p *presetPlanner) expand(ctx context.Context, root string, planningBudget int) (*presetExpansion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.writePresetInputs(root); err != nil {
		return nil, err
	}
	if err := p.freezeProfile(ctx, root); err != nil {
		return nil, err
	}
	evidence := newGraphState()
	for _, role := range []string{"build", "settings", "environment"} {
		path := filepath.Join(root, "project", role+".json")
		_, sum, err := presetInput(path)
		if err != nil {
			return nil, err
		}
		evidence.set(role, orderedObjectJSON(map[string]any{"path": path, "sha256": sum}, "path sha256"))
	}
	var version string
	_ = json.Unmarshal(p.definition.get("version"), &version)
	seed := p.id + ":" + version + ":"
	analysis, _ := readGraphState(p.analysis.wire())
	analysis.set("resampleSeed", seed+"resample")
	budget, _ := readGraphState(p.lifecycle.wire())
	budget.set("budgetMode", p.mode)
	budget.set("maxTotalMilliseconds", planningBudget)
	project := p.project.project.values
	req := orderedObjectJSON(map[string]any{
		"schemaVersion": 3, "kind": "http-comparison-request", "id": p.id, "purpose": "functional", "comparison": project["comparison"], "modes": presetModes(project),
		"blockIds": p.definition.get("blockIds"), "orderSeed": seed + "order", "sharedEvidence": evidence.wire(), "metricRoles": json.RawMessage(`{"latency":"inference","goodput":"inference"}`),
		"analysis": analysis.wire(), "budgets": budget.wire(),
	}, "schemaVersion kind id purpose comparison modes blockIds orderSeed sharedEvidence metricRoles analysis budgets")
	src := filepath.Join(root, "comparison-request.json")
	if err := savePresetJSON(src, req); err != nil {
		return nil, err
	}
	peer := comparisonRequest{Component: "comparison-plan.mjs", Node: p.node, Args: []string{"--input", src, "--http-plan", filepath.Join(root, "http-plan"), "--out", filepath.Join(root, "comparison")}}
	data, err := peer.data(ctx, p.dist)
	if err != nil {
		return nil, err
	}
	comp, err := readGraphState(data)
	if err != nil || comp.get("estimate") == nil || comp.get("samplingBounds") == nil || comp.get("planDigest") == nil {
		return nil, errors.New("Incomplete comparison plan receipt")
	}
	request, _ := readGraphState(req)
	return &presetExpansion{comp, request}, nil
}
