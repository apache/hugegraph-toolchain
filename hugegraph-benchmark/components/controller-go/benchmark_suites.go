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
	"path/filepath"
	"strings"
)

// Keep omitted fields distinct from explicit false in the v1 public catalog.
type benchmarkSuite struct {
	ID                   string   `json:"id"`
	Maturity             string   `json:"maturity"`
	DefaultScaleFactor   int      `json:"defaultScaleFactor,omitempty"`
	OptionalScaleFactors []int    `json:"optionalScaleFactors,omitempty"`
	Scale                string   `json:"scale,omitempty"`
	RealDatabase         *bool    `json:"realDatabase,omitempty"`
	Scope                string   `json:"scope,omitempty"`
	ExecutionSupported   *bool    `json:"executionSupported,omitempty"`
	PerformanceAccepted  *bool    `json:"performanceAccepted,omitempty"`
	Discover             []string `json:"discover,omitempty"`
	Example              string   `json:"example,omitempty"`
	Description          string   `json:"description"`
	show                 bool
}

func benchmarkSuites(root string) []benchmarkSuite {
	yes, no := true, false
	return []benchmarkSuite{
		{ID: "hgbench-graph-query-v0.1", Maturity: "engineering-candidate",
			DefaultScaleFactor: 1, OptionalScaleFactors: []int{10, 100}, ExecutionSupported: &yes, PerformanceAccepted: &no,
			Discover: []string{"hgbench", "graph", "describe"}, Description: "Five graph queries; prepare/import and quick/standard share the selected dataset", show: true},
		{ID: "hgbench-http-serving-v0.1", Maturity: "local-specification-candidate", ExecutionSupported: &yes, PerformanceAccepted: &no,
			Discover: []string{"hgbench", "http", "suite"}, Description: "Current HTTP main track: deterministic no-graph questions; real calibration pending"},
		{ID: "hgbench-snb-interactive-v1-sf100", Maturity: "contract-draft", Scale: "100", ExecutionSupported: &no,
			Example:     filepath.Join(root, "benchmarks", "ldbc-snb-interactive-v1", "sf100-plan.json"),
			Description: "Official LDBC SNB Interactive v1 sources, all 29 operations; offline validation and planning.", show: true},
		{ID: "controller-fixture-v1", Maturity: "controller-self-test", RealDatabase: &no, Scope: "controller-fixture",
			Example:     filepath.Join(root, "examples", "controller-smoke.json"),
			Description: "Paired sum computations with known answers and controlled delays; validates orchestration only.", show: true},
	}
}

func benchmarkCatalogCommand(root string, id *string, pretty bool) int {
	suites := benchmarkSuites(root)
	if id == nil {
		return output("benchmark.list", suites, pretty)
	}
	var available []string
	for _, s := range suites {
		if !s.show {
			continue
		}
		if s.ID == *id {
			return output("benchmark.show", s, pretty)
		}
		available = append(available, s.ID)
	}
	return usageError("UNKNOWN_SUITE", "Available suites: "+strings.Join(available, ", "))
}
