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
)

type calibrationStudyCall struct{ Action, Input, Plan, Out string }

// The verification component reads all frozen inputs. Only the bounded report
// deadline is needed here before starting its independently supervised process.
func calibrationReportBudget(ctx context.Context, dist, node, plan string) (int, error) {
	file := filepath.Join(plan, "plan.json")
	raw, err := configFile(file, 8<<20)
	var budget map[string]any
	if err == nil && json.Unmarshal(raw, &budget) == nil && budget["kind"] == "http-calibration-plan" {
		deadline := evidenceChild(budget, "budgets")["maxReportMilliseconds"]
		if withinInt(deadline, 1000, 86400000) {
			return int(deadline.(float64)), nil
		}
	}
	if err != nil && !errors.Is(err, errProtocolCompatibility) {
		return 0, err
	}
	var b struct{ MaxReportMilliseconds int }
	err = nodeProgramValue(ctx, node, "calibration budget", []string{filepath.Join(dist, "http-calibration.js"), "--report-budget", file}, nil, &b)
	return b.MaxReportMilliseconds, err
}

func (s *calibrationStudyCall) prepare(ctx context.Context, dist string, caller httpComponentRequest) (httpComponentRequest, error) {
	req := httpComponentRequest{Study: s, Family: "calibration", Component: "calibration-plan.mjs", Node: caller.Node, Public: caller.Public, Pretty: caller.Pretty, TimeoutMs: 330000, CleanupMs: 5000}
	if req.Node == "" {
		req.Node = os.Getenv("HGBENCH_NODE")
	}
	if req.Node == "" {
		req.Node = "node"
	}
	input, err := configAbs(s.Input)
	if err != nil {
		return req, err
	}
	if s.Action == "verify" {
		req.Args = []string{"verify", "--plan", input}
		return req, nil
	}
	plan, err := configAbs(s.Plan)
	if err != nil {
		return req, err
	}
	out, err := configAbs(s.Out)
	if err != nil {
		return req, err
	}
	switch s.Action {
	case "plan":
		req.Args = []string{"plan", "--input", input, "--http-plan", plan, "--out", out}
	case "report":
		budget, err := calibrationReportBudget(ctx, dist, req.Node, plan)
		if err != nil {
			return req, err
		}
		req.Component = "calibration-evidence.mjs"
		req.Args = []string{"report", "--plan", plan, "--input", input, "--out", out}
		req.TimeoutMs = budget + 10000
	default:
		return req, errors.New("Invalid calibration study action")
	}
	return req, nil
}
