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
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"syscall"
)

func capacityFile(path string) ([]byte, error) {
	raw, _, err := presetInput(path)
	return raw, capacityReadError(err)
}

func capacityDocument(raw []byte) (presetDocument, error) {
	return presetObject(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
}

type capacityVerification struct {
	capacityStudy
	root, originalRoot               string
	binding                          json.RawMessage
	bindingRaw, settings             []byte
	copiedEvidence, originalEvidence json.RawMessage
}

type capacityFileLock struct {
	ContentDigest string
	Files         []presetFile
}

// Validate both the inventory and its digest before trusting any paths or
// policy values in the study. The lock file itself counts against the byte cap.
func checkCapacityLock(ctx context.Context, root string, schemas map[string]json.RawMessage) (string, int64, error) {
	raw, err := capacityFile(filepath.Join(root, "capacity.lock.json"))
	if err != nil {
		return "", 0, err
	}
	doc, err := capacityDocument(raw)
	if err != nil {
		return "", 0, err
	}
	wire, err := normalizeConfig(schemas, "lock", doc.raw)
	if err != nil {
		return "", 0, err
	}
	var lock capacityFileLock
	if err = json.Unmarshal(wire, &lock); err != nil {
		return "", 0, err
	}
	size, ok, err := verifyStudyMembers(ctx, root, "capacity.lock.json", lock)
	if err != nil {
		return "", 0, err
	}
	if !ok {
		return "", 0, capacityFault("PLAN_CHANGED", "Physical files differ from the capacity lock", nil)
	}
	return lock.ContentDigest, size, nil
}

func (v *capacityVerification) loadSources(schemas map[string]json.RawMessage) error {
	var err error
	v.policyRaw, err = capacityFile(filepath.Join(v.root, "policy.json"))
	if err != nil {
		return err
	}
	v.policy, err = readCapacityPolicy(v.contracts, bytes.TrimPrefix(v.policyRaw, []byte{0xef, 0xbb, 0xbf}))
	if err != nil {
		return err
	}
	v.bindingRaw, err = capacityFile(filepath.Join(v.root, "capacity-binding.json"))
	if err != nil {
		return err
	}
	src, err := capacityDocument(v.bindingRaw)
	if err != nil {
		return err
	}
	v.binding, err = normalizeConfig(schemas, "binding", src.raw)
	if err != nil {
		return err
	}
	var b struct {
		ProjectID, ProjectSHA256, PolicySHA256, PlanningDirectory string
		SourceSnapshots                                           map[string]presetFile
	}
	if err = json.Unmarshal(v.binding, &b); err != nil {
		return err
	}
	v.originalRoot = b.PlanningDirectory
	p := &presetProject{Sources: make(map[string]presetProjectSource)}
	v.project = p
	p.ProjectRaw, err = capacityFile(filepath.Join(v.root, "project", "project.json"))
	if err != nil {
		return err
	}
	doc, err := capacityDocument(p.ProjectRaw)
	if err != nil {
		return err
	}
	p.Project, err = normalizeConfig(v.contracts, "http-project", doc.raw)
	if err != nil {
		return err
	}
	p.project, err = presetObject(p.Project)
	if err != nil {
		return err
	}
	if b.ProjectSHA256 != capacitySHA(p.ProjectRaw) || b.PolicySHA256 != capacitySHA(v.policyRaw) || b.ProjectID != p.project.values["id"] {
		return capacityFault("SOURCE_BINDING", "Project/policy snapshots differ from child-bound sources", nil)
	}
	for _, role := range presetSourceRoles {
		raw, err := capacityFile(filepath.Join(v.root, "project", presetSourceName(role)))
		if err != nil {
			return err
		}
		entry := b.SourceSnapshots[role]
		if entry.Bytes != len(raw) || entry.SHA256 != capacitySHA(raw) {
			details, _ := jsJSON(map[string]string{"role": role})
			return capacityFault("SOURCE_BINDING", "Copied source differs from its original source digest", details)
		}
		doc, err := capacityDocument(raw)
		if err != nil {
			return err
		}
		p.Sources[role] = presetProjectSource{entry.Path, raw, entry.SHA256, doc}
	}
	// String(sourceCommit) also accepts JS objects and numbers in legacy files.
	if commit := p.Sources["build"].data.values["sourceCommit"]; commit != nil {
		if _, ok := commit.(string); !ok {
			return errProtocolCompatibility
		}
	}
	target, err := normalizedPresetTarget(v.contracts, p.Sources["settings"].data.raw)
	if err != nil {
		return err
	}
	p.Target = target.wire()
	target.remove("mode")
	target.set("purpose", "calibration")
	v.settings, err = prettyHTTPDocument(target.wire())
	if err != nil {
		return err
	}
	actual, err := capacityFile(filepath.Join(v.root, "project", "settings.json"))
	if err != nil {
		return err
	}
	if !bytes.Equal(v.settings, actual) {
		return capacityFault("SOURCE_BINDING", "Normalized target resources changed", nil)
	}
	v.suite, err = configSuite(v.dist)
	if err != nil {
		return err
	}
	_, suite, err := v.fixedSuite()
	if err != nil {
		return err
	}
	expected, err := presetObject(suite)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(src.values["suite"], expected.values) {
		return capacityFault("SUITE", "All eleven cases and the fixed suite are required", nil)
	}
	if !validPresetExecutor(p.project.values, p.Sources["runtime"].data.values) {
		return checkpointFault("HTTP_PROJECT_EXECUTOR_MISMATCH", "Project engine, binary and CPU/RSS limits must match the saved comparison runtime", 2)
	}
	v.copiedEvidence, v.originalEvidence = copiedCapacityEvidence(p, v.originalRoot, v.settings)
	return nil
}

func copiedCapacityEvidence(p *presetProject, root string, settings []byte) (json.RawMessage, json.RawMessage) {
	original, copied := newGraphState(), newGraphState()
	for _, role := range []string{"build", "settings", "environment"} {
		sum := p.Sources[role].SHA256
		if role == "settings" {
			sum = capacitySHA(settings)
		}
		name := role + ".json"
		copied.set(role, orderedObjectJSON(map[string]any{"path": "inputs/" + name, "sha256": sum}, "path sha256"))
		original.set(role, orderedObjectJSON(map[string]any{"path": filepath.Join(root, "project", name), "sha256": sum}, "path sha256"))
	}
	return copied.wire(), original.wire()
}

func capacityMatchFile(path string, want json.RawMessage, mismatch error) error {
	raw, err := capacityFile(path)
	if err != nil {
		return err
	}
	actual, err := capacityDocument(raw)
	if err != nil {
		return err
	}
	expected, err := presetObject(want)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(actual.values, expected.values) {
		return mismatch
	}
	return nil
}

func expectedCapacityProfile(settings json.RawMessage, c suiteCase, suite *httpSuite) json.RawMessage {
	profile, _ := readGraphState(settings)
	caseIDs, purpose := profile.get("caseIds"), profile.get("purpose")
	profile.remove("caseIds")
	profile.remove("purpose")
	profile.set("kind", "http-benchmark-profile")
	profile.set("serviceChecks", true)
	profile.set("cases", []suiteCase{c})
	profile.set("benchmark", map[string]any{"suiteId": suite.ID, "version": suite.Version, "bundleSha256": suite.SHA, "caseIds": caseIDs, "coverage": "subset", "purpose": purpose})
	return profile.wire()
}

func (v *capacityVerification) verifyPoint(ctx context.Context, point capacityPoint, stored any, c suiteCase) (json.RawMessage, error) {
	dir := filepath.Join(v.root, point.ComparisonDirectory)
	peer := comparisonRequest{Node: v.node, Component: "comparison-plan.mjs", Args: []string{"--verify", dir}}
	child, err := peer.data(ctx, v.dist)
	if err != nil {
		return nil, err
	}
	details, _ := jsJSON(map[string]string{"id": point.ID})
	fail := func(msg string) error { return capacityFault("POINT_INVALID", msg, details) }
	folder := filepath.Dir(dir)
	// Parse the published child request before checking the original copy.
	raw, err := capacityFile(filepath.Join(dir, "request.json"))
	if err != nil {
		return nil, err
	}
	request, err := capacityDocument(raw)
	if err != nil {
		return nil, err
	}
	if err = capacityMatchFile(filepath.Join(folder, "comparison-request.json"), v.policy.request(point, v.originalEvidence), fail("Original comparison request differs from the frozen point")); err != nil {
		return nil, err
	}
	want, err := presetObject(v.policy.request(point, v.copiedEvidence))
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(request.values, want.values) {
		return nil, fail("Child observation design, thresholds, modes or budgets differ from policy")
	}
	for _, role := range []string{"build", "settings", "environment"} {
		raw, err := capacityFile(filepath.Join(dir, "inputs", role+".json"))
		if err != nil {
			return nil, err
		}
		expected := v.project.Sources[role].Raw
		if role == "settings" {
			expected = v.settings
		}
		if !bytes.Equal(raw, expected) {
			scope := orderedObjectJSON(map[string]any{"id": point.ID, "role": role}, "id role")
			return nil, capacityFault("SOURCE_BINDING", "Child source snapshot differs", scope)
		}
	}
	attachment, err := capacityFile(filepath.Join(dir, "target", "000.json"))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(attachment, v.bindingRaw) {
		return nil, capacityFault("SOURCE_BINDING", "Child target attachment does not bind the study sources", details)
	}
	settings := v.policy.settings(point, v.project, filepath.Join(v.originalRoot, "capacity-binding.json"))
	if err = capacityMatchFile(filepath.Join(folder, "profile.settings.json"), settings, fail("Point suite settings changed")); err != nil {
		return nil, err
	}
	expected, err := projectProfile(v.project, v.contracts, expectedCapacityProfile(settings, c, v.suite))
	if err != nil {
		return nil, err
	}
	for _, file := range []string{filepath.Join(dir, "inputs", "profile.source.json"), filepath.Join(v.root, point.ProfileFile)} {
		if err = capacityMatchFile(file, expected, fail("Child case, load, timing, correctness or trace profile changed")); err != nil {
			return nil, err
		}
	}
	identity, _ := jsJSON(point)
	receipt, err := capacityPointReceipt(dir, identity, child)
	if err != nil {
		return nil, err
	}
	actual, err := presetObject(receipt)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(stored, actual.values) {
		return nil, fail("Point list differs from independently verified child")
	}
	return receipt, nil
}

func verifyCapacity(ctx context.Context, dist, directory, node string, contracts map[string]json.RawMessage) (json.RawMessage, error) {
	path, err := configAbs(directory)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, publicFilesystemError("lstat", path, err)
	}
	if !info.IsDir() {
		return nil, capacityFault("PLAN_CHANGED", "Use a physical plan directory", nil)
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, publicFilesystemError("realpath", path, err)
	}
	var catalog struct{ CapacityFileContracts map[string]json.RawMessage }
	if readBoundedJSON(filepath.Join(dist, "command-catalog.json"), 16<<20, &catalog) != nil {
		return nil, errProtocolCompatibility
	}
	schemas := catalog.CapacityFileContracts
	content, filesSize, err := checkCapacityLock(ctx, root, schemas)
	if err != nil {
		return nil, err
	}
	if node == "" {
		node = "node"
	}
	v := capacityVerification{capacityStudy: capacityStudy{dist: dist, node: node, contracts: contracts}, root: root}
	if err = v.loadSources(schemas); err != nil {
		return nil, err
	}
	raw, err := capacityFile(filepath.Join(root, "capacity-plan.json"))
	if err != nil {
		return nil, err
	}
	stored, err := capacityDocument(raw)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(v.suite.Cases))
	cases := make(map[string]suiteCase, len(ids))
	for i, c := range v.suite.Cases {
		ids[i] = c.ID
		cases[c.ID] = c
	}
	order, err := v.policy.points(ids, v.modes(), capacitySHA(v.project.ProjectRaw), capacitySHA(v.policyRaw))
	if err != nil {
		return nil, err
	}
	saved, ok := stored.values["points"].([]any)
	if !ok || len(saved) != len(order) {
		return nil, capacityFault("POINT_INVALID", "The complete point denominator changed", nil)
	}
	points := make([]json.RawMessage, 0, len(order))
	for _, point := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		verified, err := v.verifyPoint(ctx, point, saved[point.Index], cases[point.CaseID])
		if err != nil {
			return nil, err
		}
		points = append(points, verified)
	}
	plan, err := v.derive(ctx, v.binding, points)
	if err != nil {
		return nil, err
	}
	actual, err := presetObject(plan)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(actual.values, stored.values) {
		return nil, capacityFault("PLAN_SEMANTICS", "Capacity summary, budgets, source bindings or claims differ from derived children", nil)
	}
	lock, err := capacityFile(filepath.Join(root, "capacity.lock.json"))
	if err != nil {
		return nil, err
	}
	if filesSize+int64(len(lock)) > v.policy.StudyBudgets.MaxPlanBytes {
		return nil, capacityFault("PLAN_BUDGET", "Actual plan exceeds the declared physical plan cap", nil)
	}
	obj, _ := readGraphState(plan)
	return orderedObjectJSON(map[string]any{"root": root, "directory": root, "planDigest": obj.get("planDigest"), "contentDigest": content, "plan": plan, "points": points, "estimate": obj.get("estimate"), "valid": true, "executionReady": false, "executed": false, "performanceAccepted": false}, "root directory planDigest contentDigest plan points estimate valid executionReady executed performanceAccepted"), nil
}

func capacityVerifySDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var r struct{ Directory, Node string }
	if in.Decode(&r) != nil {
		return commandError("INTERNAL_ERROR", "Invalid capacity verification request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	raw, err := verifyCapacity(ctx, dist, r.Directory, r.Node, installedConfigContracts(dist))
	return presetSDKResult("http.capacity.verify", raw, err)
}

func capacityVerifyCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	raw, err := verifyCapacity(ctx, dist, a.Args[0].(string), os.Getenv("HGBENCH_NODE"), contracts)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandOutcome(err), true
	}
	return output("http.capacity.verify", runtimeWireValue(raw), pretty), true
}
