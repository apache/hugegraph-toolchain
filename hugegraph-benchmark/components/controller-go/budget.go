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
	"encoding/json"
	"fmt"
	"io"
	"math"
)

type windowSettings struct {
	Concurrency       []int `json:"concurrency"`
	ExploreWarmupMs   int   `json:"exploreWarmupMs"`
	ExploreDurationMs int   `json:"exploreDurationMs"`
	ConfirmWarmupMs   int   `json:"confirmWarmupMs"`
	ConfirmDurationMs int   `json:"confirmDurationMs"`
	ConfirmRepeats    int   `json:"confirmRepeats"`
	ConfirmNeighbors  bool  `json:"confirmNeighbors"`
}
type stageWindow struct {
	Concurrency []int `json:"concurrency"`
	WarmupMs    int   `json:"warmupMs"`
	DurationMs  int   `json:"durationMs"`
	Repeats     int   `json:"repeats"`
}

func (s windowSettings) exploration() stageWindow {
	return stageWindow{s.Concurrency, s.ExploreWarmupMs, s.ExploreDurationMs, 1}
}
func (s windowSettings) confirmation(loads []int) stageWindow {
	return stageWindow{loads, s.ConfirmWarmupMs, s.ConfirmDurationMs, s.ConfirmRepeats}
}

func (s windowSettings) fixedMs(cases int) int64 {
	candidates := 1
	if s.ConfirmNeighbors {
		candidates = 2
	}
	explore := int64(len(s.Concurrency)) * int64(s.ExploreWarmupMs+s.ExploreDurationMs)
	confirm := int64(min(candidates, len(s.Concurrency))) * int64(s.ConfirmRepeats) * int64(s.ConfirmWarmupMs+s.ConfirmDurationMs)
	return int64(cases) * (explore + confirm)
}

type budgetInput struct {
	Settings                                          windowSettings
	Cases                                             int
	Graph, CustomSettings, CalibrationOnly            bool
	Preset, BudgetMode                                string
	InitializationBudgetMs, DrainMs, RequestTimeoutMs int64
	BudgetMs                                          *float64
}
type budgetOutput struct {
	Fixed        int64 `json:"fixedWindowMs"`
	Default      int64 `json:"defaultBudgetMs"`
	Conservative int64 `json:"conservativeBudgetMs"`
	Budget       int64 `json:"budgetMs"`
	Cleanup      int64 `json:"cleanupReserveMs"`
}

func budget(in budgetInput) (budgetOutput, string, string) {
	b := budgetOutput{Fixed: in.Settings.fixedMs(in.Cases), Cleanup: 5000}
	stages := 2 + 2*in.Cases
	if in.CalibrationOnly {
		b.Fixed = 80000
		stages = 2
	}
	b.Default = b.Fixed + 180000 + int64(in.Cases)*30000 + in.InitializationBudgetMs
	if !in.Graph && in.Preset == "standard" && !in.CustomSettings && !in.CalibrationOnly {
		b.Default = 5400000
	}
	b.Budget = b.Default
	if in.BudgetMs != nil {
		n := *in.BudgetMs
		if n != math.Trunc(n) || n < 1000 || n > 604800000 {
			return b, "THROUGHPUT_BUDGET", "budget-ms must be an integer from 1000 to 604800000"
		}
		b.Budget = int64(n)
	}
	if b.Budget < 1000 || b.Budget > 604800000 {
		return b, "THROUGHPUT_BUDGET", "budget-ms must be an integer from 1000 to 604800000"
	}
	b.Conservative = b.Fixed + in.InitializationBudgetMs + 80000 + int64(stages)*(60000+4*in.DrainMs+2*in.RequestTimeoutMs)
	if in.BudgetMode == "stage-sum" && b.Budget < b.Conservative {
		return b, "THROUGHPUT_STAGE_BUDGET", fmt.Sprintf("stage-sum requires at least %d ms; total can preserve partial results with a smaller cap", b.Conservative)
	}
	return b, "", ""
}
func planBudget(r io.Reader, w io.Writer) error {
	var in budgetInput
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return err
	}
	b, code, message := budget(in)
	if code != "" {
		return json.NewEncoder(w).Encode(map[string]string{"code": code, "message": message})
	}
	return json.NewEncoder(w).Encode(b)
}

// Profile budgets apply to each HTTP or graph component run, including service
// probes and clock-reference sessions when the selected profile enables them.
type profileCost struct {
	Cases, Loads, Repeats, WarmupMs, DurationMs, DrainMs, RequestTimeoutMs int64
	Reference                                                              *struct{ WallMs, FinishMs int64 }
	ServiceChecks, Run                                                     bool
	BudgetMs                                                               *int64
	BudgetMode                                                             string
}
type profileTiming struct {
	Units            int64 `json:"units"`
	Sessions         int64 `json:"sessions"`
	FixedWindowMs    int64 `json:"fixedWindowMs"`
	DeadlineMs       int64 `json:"deadlineMs"`
	BudgetMs         int64 `json:"maxExecutionMs"`
	CleanupReserveMs int64 `json:"cleanupReserveMs"`
}

func (p profileCost) timing() profileTiming {
	units := p.Cases * p.Loads * p.Repeats
	var probes, referenceMs int64
	if p.ServiceChecks {
		probes = 2 * p.Cases
	}
	if p.Reference != nil {
		referenceMs = p.Reference.WallMs + p.Reference.FinishMs + 100
	}
	fixed := units * (p.WarmupMs + p.DurationMs)
	deadline := fixed + units*(2*p.DrainMs+1000) + probes*(p.RequestTimeoutMs+p.DrainMs+1000) + (units+probes)*referenceMs
	// 60s for component workflow overhead, then 30s for termination.
	defaultBudget := deadline + 90000
	budgetMs := defaultBudget
	if p.BudgetMs != nil {
		budgetMs = *p.BudgetMs
	}
	return profileTiming{Units: units, Sessions: units + probes, FixedWindowMs: fixed, DeadlineMs: deadline,
		BudgetMs: budgetMs, CleanupReserveMs: min(30000, max(100, budgetMs/4))}
}

func planProfileBudget(r io.Reader, w io.Writer) error {
	var p profileCost
	if err := json.NewDecoder(r).Decode(&p); err != nil {
		return err
	}
	timing, problem := p.checkedTiming()
	out := json.NewEncoder(w)
	if problem != "" {
		return out.Encode(map[string]string{"code": "HTTP_RUN_BUDGET", "message": problem})
	}
	return out.Encode(timing)
}

func (p profileCost) checkedTiming() (profileTiming, string) {
	timing := p.timing()
	if p.Run {
		var message string
		switch {
		case timing.BudgetMs < 1000 || timing.BudgetMs > 604800000:
			message = "budget-ms must be an integer from 1000 to 604800000"
		case p.BudgetMode == "stage-sum" && timing.BudgetMs < timing.DeadlineMs+90000:
			message = "stage-sum budget must cover the derived execution and 30s cleanup bound"
		}
		if message != "" {
			return timing, message
		}
	}
	return timing, ""
}
