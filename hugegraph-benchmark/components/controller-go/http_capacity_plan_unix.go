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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

type capacityPlanRequest struct {
	Project, Policy, Out, Node string
	DryRun                     bool
}
type capacityStudy struct {
	dist, node string
	project    *presetProject
	policy     *capacityPolicy
	policyRaw  []byte
	suite      *httpSuite
	contracts  map[string]json.RawMessage
}

func capacitySHA(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

func (s *capacityStudy) fixedSuite() ([]string, json.RawMessage, error) {
	ids := make([]string, len(s.suite.Cases))
	for i, c := range s.suite.Cases {
		ids[i] = c.ID
	}
	if len(ids) != 11 {
		return nil, nil, capacityFault("SUITE", "Capacity v1 requires the complete eleven-question suite", nil)
	}
	suite := orderedObjectJSON(map[string]any{"suiteId": s.suite.ID, "version": s.suite.Version, "bundleSha256": s.suite.SHA, "caseIds": ids}, "suiteId version bundleSha256 caseIds")
	return ids, suite, nil
}

func (s *capacityStudy) modes() []string {
	modes := []string{"forward", "embedded"}
	if s.project.project.values["comparison"] == "aa" {
		modes = []string{s.project.project.values["aaMode"].(string)}
	}
	return modes
}

func (s *capacityStudy) freezeSources(root string) (json.RawMessage, []capacityPoint, error) {
	project := s.project
	target, _ := readGraphState(project.Target)
	target.remove("mode")
	target.set("purpose", "calibration")
	if err := savePresetJSON(filepath.Join(root, "project", "settings.json"), target.wire()); err != nil {
		return nil, nil, err
	}
	if err := writePresetBytes(filepath.Join(root, "project", "project.json"), project.ProjectRaw); err != nil {
		return nil, nil, err
	}
	if err := writePresetBytes(filepath.Join(root, "policy.json"), s.policyRaw); err != nil {
		return nil, nil, err
	}
	snapshots := newGraphState()
	for _, role := range presetSourceRoles {
		src := project.Sources[role]
		if err := writePresetBytes(filepath.Join(root, "project", presetSourceName(role)), src.Raw); err != nil {
			return nil, nil, err
		}
		snapshots.set(role, orderedObjectJSON(map[string]any{"path": src.Path, "bytes": len(src.Raw), "sha256": src.SHA256}, "path bytes sha256"))
	}
	ids, suite, err := s.fixedSuite()
	if err != nil {
		return nil, nil, err
	}
	projectSHA, policySHA := capacitySHA(project.ProjectRaw), capacitySHA(s.policyRaw)
	binding := orderedObjectJSON(map[string]any{
		"schemaVersion": 1, "kind": "http-capacity-binding", "projectId": project.project.values["id"], "projectSha256": projectSHA, "policySha256": policySHA,
		"sourceSnapshots": snapshots.wire(), "planningToolSourceRoot": filepath.Dir(s.dist), "planningDirectory": root, "suite": suite,
	}, "schemaVersion kind projectId projectSha256 policySha256 sourceSnapshots planningToolSourceRoot planningDirectory suite")
	if err := savePresetJSON(filepath.Join(root, "capacity-binding.json"), binding); err != nil {
		return nil, nil, err
	}
	points, err := s.policy.points(ids, s.modes(), projectSHA, policySHA)
	return binding, points, err
}

func (s *capacityStudy) compilePoint(ctx context.Context, root string, point capacityPoint, shared json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	identity, err := jsJSON(point)
	if err != nil {
		return nil, err
	}
	return freezeCapacityPoint(ctx, s.dist, s.node, s.contracts, s.project, root, point.ID, identity,
		s.policy.settings(point, s.project, filepath.Join(root, "capacity-binding.json")), s.policy.StudyBudgets.MaxPlanBytes,
		func() (json.RawMessage, error) { return s.policy.request(point, shared), nil })
}

// Both study phases reserve space for compilation, release the temporary
// template only after publication and keep the failing point for inspection.
func freezeCapacityPoint(ctx context.Context, dist, node string, contracts map[string]json.RawMessage, project *presetProject,
	root, id string, identity, settingsJSON json.RawMessage, cap int64, requestForPoint func() (json.RawMessage, error)) (json.RawMessage, error) {
	folder := filepath.Join(root, "points", id)
	settings := filepath.Join(folder, "profile.settings.json")
	compile := filepath.Join(folder, "compile-http-plan")
	if err := savePresetJSON(settings, settingsJSON); err != nil {
		return nil, err
	}
	if err := compileProjectProfile(ctx, dist, contracts, project, node, settings, filepath.Join(folder, "profile.json"), compile); err != nil {
		return nil, err
	}
	if _, err := capacityInventory(ctx, root, cap+temporaryCapacityPointBytes); err != nil {
		return nil, err
	}
	request := filepath.Join(folder, "comparison-request.json")
	requestJSON, err := requestForPoint()
	if err != nil {
		return nil, err
	}
	if err := savePresetJSON(request, requestJSON); err != nil {
		return nil, err
	}
	dest := filepath.Join(folder, "comparison")
	peer := comparisonRequest{Node: node, Component: "comparison-plan.mjs", Args: []string{"--input", request, "--http-plan", compile, "--out", dest}}
	reply, err := peer.data(ctx, dist)
	if err != nil {
		return nil, err
	}
	receipt, err := capacityPointReceipt(dest, identity, reply)
	if err != nil {
		return nil, err
	}
	if _, err := capacityInventory(ctx, root, cap+temporaryCapacityPointBytes); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(compile); err != nil {
		return nil, presetFileError{artifactIO("lstat", compile, err)}
	}
	if err := os.RemoveAll(compile); err != nil {
		return nil, err
	}
	if _, err := capacityInventory(ctx, root, cap); err != nil {
		return nil, err
	}
	return receipt, nil
}

func capacityPointReceipt(dir string, identity, reply json.RawMessage) (json.RawMessage, error) {
	child, err := readGraphState(reply)
	if err != nil {
		return nil, err
	}
	saved, err := readPresetDocument(filepath.Join(dir, "plan.json"))
	if err != nil {
		return nil, capacityReadError(err)
	}
	budgets, _ := saved.values["budgets"].(map[string]any)
	var planDigest, contentDigest string
	if json.Unmarshal(child.get("planDigest"), &planDigest) != nil || !lowerHexDigest(planDigest) || planDigest != saved.values["planDigest"] ||
		json.Unmarshal(child.get("contentDigest"), &contentDigest) != nil || !lowerHexDigest(contentDigest) {
		return nil, checkpointFault("HTTP_COMPARISON_PROTOCOL", "Comparison point receipt has a missing or inconsistent digest", 6)
	}
	result, err := readGraphState(identity)
	if err != nil {
		return nil, err
	}
	result.set("comparisonPlanDigest", child.get("planDigest"))
	result.set("comparisonContentDigest", child.get("contentDigest"))
	result.set("estimate", child.get("estimate"))
	result.set("samplingBounds", child.get("samplingBounds"))
	result.set("workflowMaxMilliseconds", budgets["workflowMaxMilliseconds"])
	return result.wire(), nil
}

func capacityContentDigest(files []presetFile) (string, error) {
	// TypeScript's hash() sorts these three keys before JSON encoding.
	type member struct {
		Bytes int    `json:"bytes"`
		Path  string `json:"path"`
		SHA   string `json:"sha256"`
	}
	ordered := make([]member, len(files))
	for i, f := range files {
		ordered[i] = member{f.Bytes, f.Path, f.SHA256}
	}
	return valueDigest(ordered)
}

func (s *capacityStudy) derive(ctx context.Context, binding json.RawMessage, points []json.RawMessage) (json.RawMessage, error) {
	loaded := struct {
		Project json.RawMessage `json:"project"`
		Target  json.RawMessage `json:"target"`
		Runtime json.RawMessage `json:"runtime"`
	}{s.project.Project, s.project.Target, s.project.Sources["runtime"].data.raw}
	input := map[string]any{"loaded": loaded, "policy": s.policy.wire.wire(), "binding": binding, "points": points}
	budget, err := s.policy.budget(points)
	if err == nil {
		if nativeComponentEnabled(s.node) {
			if raw, issue := s.summary(binding, points, budget); !errors.Is(issue, errProtocolCompatibility) {
				return raw, issue
			}
		}
		input["budget"] = budget
	} else if !errors.Is(err, errProtocolCompatibility) {
		return nil, err
	}
	payload, err := jsJSON(input)
	if err != nil {
		return nil, err
	}
	var result json.RawMessage
	err = nodeProgramValue(ctx, s.node, "capacity plan summary", []string{filepath.Join(s.dist, "http-capacity.js"), "--derive-capacity-plan"}, bytes.NewReader(payload), &result)
	return result, err
}
func (s *capacityStudy) expand(ctx context.Context, root string) (*graphState, string, error) {
	binding, order, err := s.freezeSources(root)
	if err != nil {
		return nil, "", err
	}
	shared, err := capacitySharedEvidence(root)
	if err != nil {
		return nil, "", err
	}
	points := make([]json.RawMessage, 0, len(order))
	for _, point := range order {
		receipt, err := s.compilePoint(ctx, root, point, shared)
		if err != nil {
			return nil, "", err
		}
		points = append(points, receipt)
	}
	plan, err := s.derive(ctx, binding, points)
	if err != nil {
		return nil, "", err
	}
	if err := savePresetJSON(filepath.Join(root, "capacity-plan.json"), plan); err != nil {
		return nil, "", err
	}
	digest, err := publishStudyLock(ctx, root, s.policy.StudyBudgets.MaxPlanBytes, false)
	if err != nil {
		return nil, "", err
	}
	obj, err := readGraphState(plan)
	return obj, digest, err
}

func (r capacityPlanRequest) plan(ctx context.Context, dist string, contracts map[string]json.RawMessage) (result json.RawMessage, failure error) {
	if r.Out == "" {
		return nil, capacityFault("OPTIONS", "Specify a new --out directory", nil)
	}
	project, err := readPresetProject(r.Project, contracts)
	if err != nil {
		return nil, err
	}
	if c := project.Sources["build"].data.values["sourceCommit"]; c != nil {
		if _, ok := c.(string); !ok {
			return nil, errProtocolCompatibility
		}
	}
	policyPath, err := configAbs(r.Policy)
	if err != nil {
		return nil, err
	}
	raw, _, err := presetInput(policyPath)
	if err != nil {
		return nil, capacityReadError(err)
	}
	policy, err := readCapacityPolicy(contracts, bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	if err != nil {
		return nil, err
	}
	suite, err := configSuite(dist)
	if err != nil {
		return nil, err
	}
	dir, err := configAbs(r.Out)
	if err != nil {
		return nil, err
	}
	node := r.Node
	if node == "" && project.project.values["schemaVersion"] != 2.0 {
		var ok bool
		node, ok = httpWorkflowNode(ctx)
		if !ok {
			return nil, errProtocolCompatibility
		}
	}
	root := dir
	if r.DryRun {
		root, err = os.MkdirTemp("", "hgbench-capacity-preview-")
		if err != nil {
			return nil, errProtocolCompatibility
		}
		defer func() {
			if e := os.RemoveAll(root); e != nil {
				result = nil
				failure = presetFileError{artifactIO("rm", root, e)}
			}
		}()
	} else {
		parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
		if err != nil {
			return nil, errProtocolCompatibility
		}
		dir = filepath.Join(parent, filepath.Base(dir))
		root = dir
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := os.Mkdir(root, 0700); err != nil {
			f := checkpointFault("HTTP_CAPACITY_OUTPUT_EXISTS", "Choose a new output directory with an existing parent", 4)
			f.Details, _ = jsJSON(map[string]string{"directory": dir})
			return nil, f
		}
	}
	study := capacityStudy{dist, node, project, policy, raw, suite, contracts}
	obj, digest, err := study.expand(ctx, root)
	if err != nil {
		if errors.Is(err, errProtocolCompatibility) {
			err = errors.New("Capacity inputs changed or could not be read during publication")
		}
		if !r.DryRun {
			if e := recordHTTPPlanFailure(root, err); e != nil {
				return nil, e
			}
		}
		return nil, err
	}
	obj.set("root", dir)
	obj.set("directory", dir)
	var next []nextCommand
	if r.DryRun {
		obj.set("contentDigest", nil)
		next = []nextCommand{}
	} else {
		obj.set("contentDigest", digest)
		next = []nextCommand{{"read", []string{"hgbench", "http", "capacity", "verify", dir}}}
	}
	obj.set("written", !r.DryRun)
	obj.set("executed", false)
	obj.set("nextActions", next)
	return obj.wire(), nil
}
func capacityPlanSDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var req capacityPlanRequest
	if in.Decode(&req) != nil {
		return commandError("INTERNAL_ERROR", "Invalid capacity planning request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	data, err := req.plan(ctx, dist, installedConfigContracts(dist))
	return presetSDKResult("http.capacity.plan", data, err)
}
func capacityPlanCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	o := a.optionValues()
	r := capacityPlanRequest{Project: o["project"].(string), Policy: o["policy"].(string), Out: o["out"].(string), DryRun: o["dryRun"] == true}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	data, err := r.plan(ctx, dist, contracts)
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		return commandOutcome(err), true
	}
	var receipt struct{ NextActions []nextCommand }
	_ = json.Unmarshal(data, &receipt)
	next := []any{}
	for _, n := range receipt.NextActions {
		next = append(next, n)
	}
	return outputNext("http.capacity.plan", runtimeWireValue(data), pretty, next), true
}
