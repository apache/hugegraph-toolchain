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
	"path/filepath"
)

type confirmationInputs struct {
	source                                                      confirmationSource
	project                                                     *presetProject
	request, requestRaw, binding, bindingRaw, settings, changes json.RawMessage
	base, file                                                  string
	contracts                                                   map[string]json.RawMessage
	admission                                                   confirmationAdmission
}

func (v *confirmationInputs) open(ctx context.Context, dist, file string, verify, proof bool) error {
	v.contracts = installedConfigContracts(dist)
	var err error
	if verify {
		v.file = filepath.Join(file, "request.json")
	} else {
		v.file, err = confirmationPhysical(file)
		if err != nil {
			return err
		}
	}
	v.requestRaw, err = confirmationFile(v.file)
	if err != nil {
		return err
	}
	v.request, err = normalizeConfig(v.contracts, "http-capacity-confirmation-request", bytes.TrimPrefix(v.requestRaw, []byte{0xef, 0xbb, 0xbf}))
	if err != nil || json.Unmarshal(v.request, &v.admission) != nil {
		return invalidConfirmation()
	}
	v.base = filepath.Dir(v.file)
	if verify {
		v.bindingRaw, err = confirmationFile(filepath.Join(file, "confirmation-binding.json"))
		if err != nil {
			return err
		}
		binding, err := capacityDocument(v.bindingRaw)
		if err != nil {
			return invalidConfirmation()
		}
		doc := binding.values
		snap := asObject(doc["sourceSnapshots"])
		if !evOnly(doc, "schemaVersion kind requestSha256 requestDirectory planningDirectory planningToolSourceRoot projectSha256 sourceSnapshots exploration") || doc["schemaVersion"] != 1.0 || doc["kind"] != "http-capacity-confirmation-binding" || !evStrings(doc, "requestSha256 requestDirectory planningDirectory planningToolSourceRoot projectSha256") || !evOnly(snap, "build settings environment runtime") {
			return invalidConfirmation()
		}
		for _, entry := range snap {
			if !confirmationEntry(entry) {
				return invalidConfirmation()
			}
		}
		v.binding = binding.raw
		v.base = asText(doc["requestDirectory"])
	}
	if err = v.source.review(ctx, dist, v.base, v.request, proof); err != nil {
		return err
	}
	if verify {
		return v.verifyProject(file)
	}
	v.project, err = readPresetProject(resolveStudyFile(v.base, evText(evDecode(v.request), "project")), v.contracts)
	if err != nil {
		return err
	}
	return v.normalizeSettings()
}

func (v *confirmationInputs) normalizeSettings() error {
	settings, err := readGraphState(v.project.Target)
	if err != nil {
		return err
	}
	settings.remove("mode")
	settings.set("purpose", "calibration")
	v.settings, err = prettyHTTPDocument(settings.wire())
	return err
}

func (v *confirmationInputs) verifyProject(root string) error {
	b := evDecode(v.binding)
	mismatch := confirmationFault("SOURCE_BINDING", nil)
	if evidenceSHA(v.requestRaw) != b["requestSha256"] || !evSame(b["exploration"], evDecode(v.source.reference)) {
		return mismatch
	}
	for _, row := range []struct {
		name string
		raw  []byte
	}{{"source-report.json", v.source.report}, {"source-report.lock.json", v.source.reportLock}} {
		data, err := confirmationFile(filepath.Join(root, row.name))
		if err != nil {
			return err
		}
		if !bytes.Equal(data, row.raw) {
			return mismatch
		}
	}
	p := &presetProject{ProjectPath: filepath.Join(root, "project", "project.json"), Sources: map[string]presetProjectSource{}}
	v.project = p
	var err error
	p.ProjectRaw, err = confirmationFile(p.ProjectPath)
	if err != nil {
		return err
	}
	if evidenceSHA(p.ProjectRaw) != b["projectSha256"] {
		return mismatch
	}
	p.Project, err = normalizeConfig(v.contracts, "http-project", bytes.TrimPrefix(p.ProjectRaw, []byte{0xef, 0xbb, 0xbf}))
	if err != nil {
		return invalidConfirmation()
	}
	p.project, err = presetObject(p.Project)
	if err != nil {
		return err
	}
	for _, role := range presetSourceRoles {
		row := asObject(evAt(b, "sourceSnapshots."+role))
		raw, err := confirmationFile(filepath.Join(root, "project", presetSourceName(role)))
		if err != nil {
			return err
		}
		if !evFileMatches(row, raw) {
			return mismatch
		}
		doc, err := capacityDocument(raw)
		if err != nil {
			return invalidConfirmation()
		}
		p.Sources[role] = presetProjectSource{asText(row["path"]), raw, asText(row["sha256"]), doc}
	}
	target, err := normalizedPresetTarget(v.contracts, p.Sources["settings"].data.raw)
	if err != nil {
		return invalidConfirmation()
	}
	p.Target = target.wire()
	if err = v.normalizeSettings(); err != nil {
		return err
	}
	actual, err := confirmationFile(filepath.Join(root, "project", "settings.json"))
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, v.settings) {
		return mismatch
	}
	return nil
}
func (v *confirmationInputs) protected(dist string) ([]string, []string) {
	s := &v.source
	protected := []string{s.root, s.reportRoot, s.input}
	protected = append(protected, s.directories...)
	protected = append(protected, v.file)
	refs := []string{v.project.ProjectPath}
	for _, role := range presetSourceRoles {
		refs = append(refs, v.project.Sources[role].Path)
	}
	for _, name := range capacitySourceNames {
		refs = append(refs, filepath.Join(filepath.Dir(dist), name))
	}
	return protected, append(refs, filepath.Join(filepath.Dir(dist), "node_modules"))
}
func (v *confirmationInputs) snapshot(name string) ([]byte, error) {
	switch name {
	case "request.json":
		return v.requestRaw, nil
	case "project/settings.json":
		return v.settings, nil
	case "project/project.json":
		return v.project.ProjectRaw, nil
	case "source-report.json":
		return v.source.report, nil
	case "source-report.lock.json":
		return v.source.reportLock, nil
	}
	for _, role := range presetSourceRoles {
		if filepath.Join("project", presetSourceName(role)) == name {
			return v.project.Sources[role].Raw, nil
		}
	}
	return nil, invalidConfirmation()
}
func (v *confirmationInputs) recipe(w *confirmationWorkflow) (confirmationRecipe, error) {
	var result confirmationRecipe
	p := &result.Points
	p.project, p.contracts = v.project, v.contracts
	plan := evView(v.source.plan)
	v2 := v.admission.SchemaVersion == 2
	if w.Action == "plan" {
		snapshots := newGraphState()
		for _, role := range presetSourceRoles {
			src := v.project.Sources[role]
			snapshots.set(role, lockedFile(src.Path, src.Raw))
		}
		v.binding = evRecord("schemaVersion kind requestSha256 requestDirectory planningDirectory planningToolSourceRoot projectSha256 sourceSnapshots exploration", 1, "http-capacity-confirmation-binding", evidenceSHA(v.requestRaw), v.base, w.root, filepath.Dir(w.dist), evidenceSHA(v.project.ProjectRaw), snapshots.wire(), v.source.reference)
	} else {
		suite, err := configSuite(w.dist)
		if err != nil {
			return result, err
		}
		_, expected, err := (&capacityStudy{suite: suite}).fixedSuite()
		if err != nil || !evSame(evDecode(expected), evDecode(plan["suite"])) {
			return result, confirmationFault("SUITE", nil)
		}
		p.BindingSHA = evidenceSHA(v.bindingRaw)
	}
	result.Binding = v.binding
	root := evText(evDecode(v.binding), "planningDirectory")
	p.Action, p.Root, p.SourceRoot, p.Node = w.Action, w.root, v.source.root, w.Node
	if v2 {
		p.BudgetMode = v.admission.BudgetMode
	}
	p.Policy, p.Budgets, p.MaxPlanBytes = plan["policy"], evView(v.request).child("budgets")["point"], w.maxPlanBytes
	if w.Action == "verify" {
		p.CopiedShared, p.OriginalShared = copiedCapacityEvidence(v.project, root, v.settings)
	}
	var policy capacityPolicy
	if json.Unmarshal(p.Policy, &policy) != nil {
		return result, invalidConfirmation()
	}
	policy.wire, _ = readGraphState(p.Policy)
	if policy.wire == nil || json.Unmarshal(evView(p.Policy)["confirmation"], &policy.Exploration) != nil {
		return result, invalidConfirmation()
	}
	rows, err := evView(w.selection).list("comparisons")
	if err != nil {
		return result, err
	}
	points := asList(evDecode(v.source.plan)["points"])
	for _, row := range rows {
		var c confirmationCondition
		if json.Unmarshal(row, &c) != nil || len(c.Sources) == 0 {
			return result, invalidConfirmation()
		}
		src := evFind(points, "id", c.Sources[0].PointID)
		point := capacityPoint{ID: c.ID, CaseID: c.CaseID, Mode: c.Modes["A"], Rate: c.Rate, RateIndex: c.RateIndex}
		settings := policy.settings(point, v.project, filepath.Join(root, "confirmation-binding.json"))
		p.Points = append(p.Points, confirmationPointInput{Condition: row, Settings: settings, SourceComparison: asText(src["comparisonDirectory"])})
	}
	return result, nil
}
