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
	"path/filepath"
	"regexp"
)

var confirmationPointID = regexp.MustCompile(`^confirm-[0-9a-f]{32}$`)
var explorationComparisonPath = regexp.MustCompile(`^points/point-[0-9a-f]{32}/comparison$`)

type confirmationPointInput struct {
	Condition        json.RawMessage
	Settings         json.RawMessage
	SourceComparison string
	point            confirmationCondition
	identity         json.RawMessage
}
type confirmationPointsRequest struct {
	Action, Root, SourceRoot, Node, BudgetMode, BindingSHA string
	Policy                                                 json.RawMessage
	Budgets                                                json.RawMessage
	OriginalShared, CopiedShared                           json.RawMessage
	MaxPlanBytes                                           int64
	Points                                                 []confirmationPointInput
	project                                                *presetProject
	contracts                                              map[string]json.RawMessage
}

func confirmationFile(path string) ([]byte, error) {
	raw, _, err := readPhysicalPlanInput(path)
	return raw, capacityReadError(err)
}

func (r confirmationPointsRequest) request(point confirmationPointInput, evidence json.RawMessage) (json.RawMessage, error) {
	raw, err := confirmationFile(filepath.Join(r.SourceRoot, point.SourceComparison, "request.json"))
	if err != nil {
		return nil, err
	}
	source, err := capacityDocument(raw)
	if err != nil {
		return nil, err
	}
	p, _ := readGraphState(r.Policy)
	var policy struct {
		SchemaVersion int
		Confirmation  struct {
			Pairs           int
			RequiresNewPlan bool
		}
		PointBudgets struct{ SettleMs int }
	}
	var budgets struct{ SettleMs int }
	if json.Unmarshal(r.Policy, &policy) != nil || json.Unmarshal(r.Budgets, &budgets) != nil {
		return nil, errProtocolCompatibility
	}
	if policy.Confirmation.Pairs != 4 || !policy.Confirmation.RequiresNewPlan {
		return nil, confirmationFault("POLICY", nil)
	}
	if policy.PointBudgets.SettleMs != budgets.SettleMs {
		return nil, confirmationFault("CONDITION_DRIFT", orderedObjectJSON(map[string]any{"field": "settleMs", "expected": policy.PointBudgets.SettleMs, "actual": budgets.SettleMs}, "field expected actual"))
	}
	version := source.values["schemaVersion"]
	roles, hasRoles := source.values["metricRoles"]
	valid := false
	switch version {
	case 1.0:
		valid = !hasRoles
	case 2.0:
		m, _ := roles.(map[string]any)
		valid = len(m) == 2 && m["latency"] == "inference" && m["goodput"] == "quality"
	case 3.0:
		valid = policy.SchemaVersion == 2 && source.values["comparison"] == "single-observation" && !hasRoles
	}
	if !valid {
		return nil, confirmationFault("COMPARISON_VERSION", nil)
	}
	analysis, err := readGraphState(p.get("analysis"))
	if err != nil {
		return nil, err
	}
	c := point.point
	analysis.set("minimumPairs", 4)
	analysis.set("resampleSeed", c.ID+":resample")
	budget := r.Budgets
	v3 := r.BudgetMode != "" || version == 3.0
	if v3 {
		version = 3
		mode := r.BudgetMode
		if mode == "" {
			mode = "stage-sum"
		}
		b, err := readGraphState(r.Budgets)
		if err != nil {
			return nil, err
		}
		b.set("budgetMode", mode)
		budget = b.wire()
	}
	obj := map[string]any{
		"schemaVersion": version, "kind": "http-comparison-request", "id": c.ID, "purpose": "calibration",
		"comparison": c.Comparison, "modes": c.Modes, "blockIds": []string{"confirm-01", "confirm-02", "confirm-03", "confirm-04"},
		"orderSeed": c.ID + ":order", "sharedEvidence": evidence, "analysis": analysis.wire(), "budgets": budget,
	}
	if hasRoles {
		original, _ := readGraphState(source.raw)
		obj["metricRoles"] = original.get("metricRoles")
	} else if v3 {
		obj["metricRoles"] = json.RawMessage(`{"latency":"inference","goodput":"inference"}`)
	}
	return orderedObjectJSON(obj, "schemaVersion kind id purpose comparison modes blockIds orderSeed sharedEvidence analysis budgets metricRoles"), nil
}

type confirmationPointProof struct {
	cases   map[string]suiteCase
	suite   *httpSuite
	sources map[string][]byte
	binding []byte
}

// Read the original snapshot once and compare each child to its exact bytes.
// Bind those bytes to the same source and normalized settings reviewed by the caller.
func (r confirmationPointsRequest) proof(dist string) (*confirmationPointProof, error) {
	s, err := configSuite(dist)
	if err != nil {
		return nil, err
	}
	p := &confirmationPointProof{suite: s, cases: make(map[string]suiteCase), sources: make(map[string][]byte)}
	for _, c := range s.Cases {
		p.cases[c.ID] = c
	}
	var shared map[string]struct{ SHA256 string }
	if json.Unmarshal(r.CopiedShared, &shared) != nil {
		return nil, errProtocolCompatibility
	}
	for _, role := range []string{"build", "settings", "environment"} {
		raw, err := confirmationFile(filepath.Join(r.Root, "project", role+".json"))
		if err != nil {
			return nil, err
		}
		if capacitySHA(raw) != shared[role].SHA256 {
			return nil, confirmationFault("SOURCE_BINDING", nil)
		}
		p.sources[role] = raw
	}
	p.binding, err = confirmationFile(filepath.Join(r.Root, "confirmation-binding.json"))
	if err != nil {
		return nil, err
	}
	if capacitySHA(p.binding) != r.BindingSHA {
		return nil, confirmationFault("SOURCE_BINDING", nil)
	}
	return p, nil
}

func (r confirmationPointsRequest) verifyPoint(ctx context.Context, dist string, point confirmationPointInput, p *confirmationPointProof) (json.RawMessage, error) {
	folder := filepath.Join(r.Root, "points", point.point.ID)
	childDir := filepath.Join(folder, "comparison")
	peer := comparisonRequest{Node: r.Node, Component: "comparison-plan.mjs", Args: []string{"--verify", childDir}}
	child, err := peer.data(ctx, dist)
	if err != nil {
		return nil, err
	}
	original, err := r.request(point, r.OriginalShared)
	if err != nil {
		return nil, err
	}
	drift := confirmationFault("CHILD_SEMANTICS", nil)
	if err = capacityMatchFile(filepath.Join(folder, "comparison-request.json"), original, drift); err != nil {
		return nil, err
	}
	// Only shared evidence paths change when the comparison freezes its private copies.
	copied, _ := readGraphState(original)
	copied.set("sharedEvidence", r.CopiedShared)
	if err = capacityMatchFile(filepath.Join(childDir, "request.json"), copied.wire(), drift); err != nil {
		return nil, err
	}
	for _, role := range []string{"build", "settings", "environment"} {
		raw, err := confirmationFile(filepath.Join(childDir, "inputs", role+".json"))
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(raw, p.sources[role]) {
			return nil, confirmationFault("SOURCE_BINDING", nil)
		}
	}
	raw, err := confirmationFile(filepath.Join(childDir, "target", "000.json"))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(raw, p.binding) {
		return nil, confirmationFault("SOURCE_BINDING", nil)
	}
	if err = capacityMatchFile(filepath.Join(folder, "profile.settings.json"), point.Settings, confirmationFault("SOURCE_BINDING", nil)); err != nil {
		return nil, err
	}
	c, ok := p.cases[point.point.CaseID]
	if !ok {
		return nil, confirmationFault("PROFILE_DRIFT", nil)
	}
	expected, err := projectProfile(r.project, r.contracts, expectedCapacityProfile(point.Settings, c, p.suite))
	if err != nil {
		return nil, err
	}
	for _, file := range []string{filepath.Join(folder, "profile.json"), filepath.Join(childDir, "inputs", "profile.source.json")} {
		if err = capacityMatchFile(file, expected, confirmationFault("PROFILE_DRIFT", nil)); err != nil {
			return nil, err
		}
	}
	return capacityPointReceipt(childDir, point.identity, child)
}

func (r confirmationPointsRequest) run(ctx context.Context, dist string) ([]json.RawMessage, error) {
	if (r.Action != "plan" && r.Action != "verify") || !filepath.IsAbs(r.Root) || (r.Node != "" && !filepath.IsAbs(r.Node)) || !filepath.IsAbs(r.SourceRoot) || r.MaxPlanBytes < 4096 || r.MaxPlanBytes > 256<<20 || len(r.Points) > 66 {
		return nil, errProtocolCompatibility
	}
	if _, err := presetObject(r.Policy); err != nil {
		return nil, err
	}
	if _, err := presetObject(r.Budgets); err != nil {
		return nil, err
	}
	for i := range r.Points {
		p := &r.Points[i]
		if json.Unmarshal(p.Condition, &p.point) != nil || !confirmationPointID.MatchString(p.point.ID) || p.point.Index != i || p.point.ExpectedArms != 8 || !explorationComparisonPath.MatchString(p.SourceComparison) {
			return nil, errProtocolCompatibility
		}
		if _, err := presetObject(p.Settings); err != nil {
			return nil, err
		}
		o, err := readGraphState(p.Condition)
		if err != nil {
			return nil, err
		}
		prefix := "points/" + p.point.ID + "/"
		o.set("comparisonDirectory", prefix+"comparison")
		o.set("profileFile", prefix+"profile.json")
		p.identity = o.wire()
	}
	result := make([]json.RawMessage, 0, len(r.Points))
	if len(r.Points) == 0 {
		return result, nil
	}
	var proof *confirmationPointProof
	var contracts map[string]json.RawMessage
	if r.Action == "verify" {
		var err error
		proof, err = r.proof(dist)
		if err != nil {
			return nil, err
		}
	} else {
		contracts = installedConfigContracts(dist)
	}
	for _, p := range r.Points {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var receipt json.RawMessage
		var err error
		if proof != nil {
			receipt, err = r.verifyPoint(ctx, dist, p, proof)
		} else {
			receipt, err = freezeCapacityPoint(ctx, dist, r.Node, contracts, r.project, r.Root, p.point.ID, p.identity, p.Settings, r.MaxPlanBytes, func() (json.RawMessage, error) { return r.request(p, r.OriginalShared) })
		}
		// A provider or source may fail after earlier points have been frozen.
		// Leave the partial tree with its owner; never restart the loop in JS.
		if errors.Is(err, errProtocolCompatibility) {
			return nil, errors.New("Confirmation point inputs changed or could not be read")
		}
		if err != nil {
			return nil, err
		}
		result = append(result, receipt)
	}
	return result, nil
}

func confirmationPointsSDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var r confirmationPointsRequest
	if in.Decode(&r) != nil {
		return commandError("INTERNAL_ERROR", "Invalid capacity confirmation point request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	points, err := r.run(ctx, dist)
	if err != nil {
		return presetSDKResult("http.capacity.confirmation.points", nil, err)
	}
	return output("http.capacity.confirmation.points", points, false)
}
