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
	"path/filepath"
	"strings"
)

type graphProjectRequest struct {
	File, Out, Preset string
	BudgetMs          any
	DryRun, Resume    bool
}

type graphProjectSources struct {
	Config     json.RawMessage `json:"config"`
	Profile    string          `json:"profile"`
	LoaderHome string          `json:"loaderHome"`
	Settings   string          `json:"settings,omitempty"`
}

type graphProjectInputs struct {
	graphProjectSources
	Plan             graphProjectPlan `json:"plan"`
	AuthorizationEnv *string          `json:"authorizationEnv,omitempty"`
}

// Bind the same validated configuration and driver profile for preview and
// execution. No dataset, loader or workspace is opened during planning.
func readGraphProjectInputs(dist string, contracts map[string]json.RawMessage, r graphProjectRequest) (*graphProjectInputs, error) {
	raw, err := configFile(r.File, 8<<20)
	if err != nil {
		return nil, err
	}
	config, err := normalizeConfigFile(contracts, "graph-project", raw, r.File)
	if err != nil {
		return nil, err
	}
	var c struct {
		Dataset, Profile, LoaderHome, Settings, GraphURL string
		ScaleFactor                                      int
	}
	if json.Unmarshal(config, &c) != nil || !standardGraphURL(c.GraphURL) {
		return nil, errProtocolCompatibility
	}
	preset := r.Preset
	if preset != "both" && preset != "quick" && preset != "standard" {
		return nil, invalidConfig("GRAPH_PRESET", "Use quick, standard or both")
	}
	budget, ok := optionNumber(r.BudgetMs)
	if !ok || !withinInt(budget, 1000, 604800000) {
		return nil, invalidConfig("GRAPH_PROJECT_BUDGET", "budget-ms must be 1000..604800000")
	}
	file, err := configAbs(r.File)
	if err != nil {
		return nil, err
	}
	out, err := configAbs(r.Out)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(file)
	// Windows drive-relative paths require the originating process environment.
	for _, path := range []string{r.Out, c.Profile, c.LoaderHome, c.Dataset, c.Settings} {
		if needsDriveContext(path) || strings.ContainsRune(path, 0) {
			return nil, errProtocolCompatibility
		}
	}
	resolve := func(path string) string {
		if filepath.IsAbs(path) {
			return filepath.Clean(path)
		}
		return filepath.Join(base, path)
	}
	dataset := filepath.Join(out, "dataset")
	if c.Dataset != "" {
		dataset = resolve(c.Dataset)
	}
	inputs := graphProjectInputs{
		Plan:                graphProjectPlan{Out: out, Dataset: dataset, Preset: preset, BudgetMs: int(budget), ScaleFactor: c.ScaleFactor, Prepared: c.Dataset != "", DryRun: r.DryRun, Resume: r.Resume},
		graphProjectSources: graphProjectSources{Config: config, Profile: resolve(c.Profile), LoaderHome: resolve(c.LoaderHome)},
	}
	if c.Settings != "" {
		inputs.Settings = resolve(c.Settings)
	}
	inspected, err := inspectConfig(dist, contracts, inputs.Profile, false)
	if err != nil {
		return nil, err
	}
	if inspected.config.SchemaVersion != 2 {
		return nil, invalidConfig("GRAPH_EXECUTOR", "Use a registered Go profile")
	}
	var profile struct{ AuthorizationEnv *string }
	if err := json.Unmarshal(inspected.Profile, &profile); err != nil {
		return nil, err
	}
	inputs.AuthorizationEnv = profile.AuthorizationEnv
	return &inputs, nil
}

func graphProjectCommandInputs(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (*graphProjectInputs, int, bool) {
	opts := a.optionValues()
	r := graphProjectRequest{File: a.Args[0].(string), Out: opts["out"].(string), Preset: opts["preset"].(string), BudgetMs: opts["budgetMs"], DryRun: opts["dryRun"] == true, Resume: opts["resume"] == true}
	inputs, err := readGraphProjectInputs(dist, contracts, r)
	if err != nil {
		code, handled := configCommandResult("graph.benchmark", nil, nil, err, pretty, false)
		return nil, code, handled
	}
	if r.DryRun {
		stages, err := inputs.Plan.stages()
		if err != nil {
			return nil, commandError("INTERNAL_ERROR", err.Error(), 6), true
		}
		return nil, output("graph.benchmark", inputs.Plan.preview(stages), pretty), true
	}
	return inputs, 0, false
}

func (i *graphProjectInputs) measurement(root, preset string, budget int64) componentAction {
	a := componentAction{Path: "graph run", Root: root, Args: []any{filepath.Join(i.Plan.Out, "graph.json")}, Options: [][2]any{
		{"out", filepath.Join(i.Plan.Out, preset)}, {"preset", preset}, {"budgetMode", "total"}, {"budgetMs", budget},
	}}
	if i.Settings != "" {
		a.Options = append(a.Options, [2]any{"settings", i.Settings})
	}
	return a
}
