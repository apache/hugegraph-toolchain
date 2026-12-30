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
	"errors"
	"os"
	"path/filepath"
)

// Freeze the verified suite, source digest and profile-relative paths together.
// A graph already carries its complete case pool in the profile.
type throughputInput struct {
	Base        json.RawMessage `json:"base"`
	Suite       *httpSuite      `json:"httpSuite,omitempty"`
	InputSHA256 string          `json:"inputSha256"`
}

func readThroughputInput(dist string, contracts map[string]json.RawMessage, file, track, preset string) (*throughputInput, error) {
	if _, ok := presetSettings(track, preset); !ok {
		return nil, invalidConfig("THROUGHPUT_PRESET", "Use quick or standard")
	}
	file, err := configAbs(file)
	if err != nil {
		return nil, err
	}
	input, err := inspectConfig(dist, contracts, file, false)
	if err != nil {
		return nil, err
	}
	p := input.config
	if p.SchemaVersion == 2 {
		var executor struct{ HostIdentityGate bool }
		if err := json.Unmarshal(p.Executor, &executor); err != nil {
			return nil, err
		}
		if executor.HostIdentityGate {
			return nil, invalidConfig("THROUGHPUT_HOST_OBSERVER", "Use the controlled comparison workflow for profiles requiring host handshakes; no setting was disabled")
		}
	}
	pooled := 0
	for _, raw := range p.Cases {
		var c struct{ RequestPool json.RawMessage }
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		if c.RequestPool != nil {
			pooled++
		}
	}
	if track == "graph" {
		if p.Graph == nil || p.SchemaVersion != 2 || len(p.Cases) != len(graphQueryCases) || pooled != len(p.Cases) {
			return nil, invalidConfig("GRAPH_SUITE", "Use graph prepare with the five independent reference pools and Go executor")
		}
		verified := graphQueryProfile(dist, "verify", graphQueryProfileRequest{Profile: input.Profile})
		if !verified.Handled {
			return nil, errProtocolCompatibility
		}
		if verified.Error != nil {
			return nil, verified.Error
		}
	} else {
		if p.Graph != nil || pooled > 0 {
			return nil, invalidConfig("THROUGHPUT_TRACK", "Use graph run for a graph profile")
		}
		if input.Suite == nil {
			return nil, invalidConfig("THROUGHPUT_SUITE", "Use a generated HTTP Serving suite profile with independently verified answers")
		}
	}
	base, err := readGraphState(input.Profile)
	if err != nil {
		return nil, err
	}
	if p.SchemaVersion == 2 {
		if err := bindExecutorPath(base, file); err != nil {
			return nil, err
		}
	}
	target, err := readGraphState(base.get("target"))
	if err != nil {
		return nil, err
	}
	var files []string
	if err := json.Unmarshal(target.get("evidenceFiles"), &files); err != nil {
		return nil, err
	}
	for i, path := range files {
		files[i], err = resolveLoaderPath(filepath.Dir(file), path)
		if err != nil {
			return nil, err
		}
	}
	target.set("evidenceFiles", files)
	base.set("target", target.wire())
	return &throughputInput{base.wire(), input.Suite, input.sourceSHA256}, nil
}

type throughputPolicy struct {
	Settings       json.RawMessage
	Initialization json.RawMessage
}

func (p throughputPolicy) settings(opts map[string]any, track, preset string) (json.RawMessage, error) {
	defaults, ok := presetSettings(track, preset)
	if !ok {
		return nil, invalidConfig("THROUGHPUT_PRESET", "Use quick or standard")
	}
	raw, err := jsJSON(defaults)
	if err != nil {
		return nil, err
	}
	if path, _ := opts["settings"].(string); path != "" {
		path, err = configAbs(path)
		if err != nil {
			return nil, err
		}
		patch, err := configFile(path, 65536)
		if err != nil {
			return nil, err
		}
		overrides, err := readGraphState(patch)
		if err != nil {
			return nil, errProtocolCompatibility
		}
		settings, err := readGraphState(raw)
		if err != nil {
			return nil, err
		}
		settings.assign(overrides)
		raw = settings.wire()
	}
	// The source schema orders the plan fields and bounds all options.
	// Its cross-field refinement requires strictly increasing concurrency.
	rule, ok := readConfigRule(p.Settings)
	if !ok {
		return nil, errProtocolCompatibility
	}
	raw, ok = rule.normalize(raw, rule.Defs, 0)
	if !ok {
		return nil, errProtocolCompatibility
	}
	var s throughputSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	for i := 1; i < len(s.Concurrency); i++ {
		if s.Concurrency[i] <= s.Concurrency[i-1] {
			return nil, errProtocolCompatibility
		}
	}
	return raw, nil
}

func (b throughputInput) planRequest(track, preset, root string, opts map[string]any, policy throughputPolicy, source planSource) (throughputPlanRequest, error) {
	r := throughputPlanRequest{Track: track, Preset: preset, InitializationPolicy: policy.Initialization}
	var profile struct {
		ResponseEncoding, AuthorizationEnv          string
		Benchmark                                   *configBinding
		Cases                                       json.RawMessage
		Graph, Executor                             json.RawMessage
		DrainMs, RequestTimeoutMs, MaxResponseBytes int64
	}
	if err := json.Unmarshal(b.Base, &profile); err != nil {
		return r, err
	}
	r.Encoding, r.Authorization = profile.ResponseEncoding, profile.AuthorizationEnv != ""
	r.DrainMs, r.RequestTimeoutMs, r.MaxResponseBytes = profile.DrainMs, profile.RequestTimeoutMs, profile.MaxResponseBytes
	r.Executor = profile.Executor
	r.BudgetMode, _ = opts["budgetMode"].(string)
	r.RefreshCalibration, r.CalibrationOnly = opts["refreshCalibration"] == true, opts["calibrationOnly"] == true
	if v := opts["budgetMs"]; v != nil {
		n, ok := optionNumber(v)
		if !ok {
			n = -1
		}
		r.BudgetMs = &n
	}
	var err error
	r.Settings, err = policy.settings(opts, track, preset)
	if errors.Is(err, errProtocolCompatibility) {
		err = source(planSourceStep{Action: "source-settings"}, &r.Settings)
	}
	if err != nil {
		return r, err
	}
	path, _ := opts["settings"].(string)
	r.CustomSettings = path != ""
	cache, explicit := opts["cache"].(string)
	if !explicit {
		cache = filepath.Join(root, "calibration")
	}
	r.Cache, err = configAbs(cache)
	if err != nil {
		return r, err
	}
	var suite struct {
		ID              string `json:"suiteId"`
		Version         string `json:"version"`
		SHA             string `json:"bundleSha256"`
		TraversalSource string `json:"traversalSource,omitempty"`
	}
	if track == "graph" {
		r.Cases, r.Graph = profile.Cases, profile.Graph
		if err = json.Unmarshal(r.Graph, &suite); err != nil {
			return r, err
		}
		// Input verification already bound the cases in this order.
		r.CaseIDs = graphQueryCases
	} else {
		suite.ID, suite.Version, suite.SHA = b.Suite.ID, b.Suite.Version, b.Suite.SHA
		if profile.Benchmark != nil {
			suite.TraversalSource = profile.Benchmark.TraversalSource
		}
		for _, c := range b.Suite.Cases {
			r.CaseIDs = append(r.CaseIDs, c.ID)
		}
	}
	r.Suite, err = jsJSON(suite)
	return r, err
}

type throughputWorkload struct {
	File, Root, Track string
	Options           map[string]any
	inspectExecutor   func(json.RawMessage) error
}

type throughputWorkloadPlan struct {
	*compiledThroughputPlan
	Input *throughputInput `json:"input"`
}

func (w throughputWorkload) compile(dist string, source planSource) (*throughputWorkloadPlan, error) {
	var catalog struct {
		Contracts        map[string]json.RawMessage
		ThroughputPolicy throughputPolicy
	}
	raw, err := os.ReadFile(filepath.Join(dist, "command-catalog.json"))
	if err != nil || json.Unmarshal(raw, &catalog) != nil || len(catalog.ThroughputPolicy.Initialization) == 0 {
		return nil, errors.New("Missing installed throughput planning policy")
	}
	preset, _ := w.Options["preset"].(string)
	input, err := readThroughputInput(dist, catalog.Contracts, w.File, w.Track, preset)
	if errors.Is(err, errProtocolCompatibility) {
		input = &throughputInput{}
		err = source(planSourceStep{Action: "source-input"}, input)
	}
	if err != nil {
		return nil, err
	}
	if w.Track != "graph" && input.Suite == nil {
		return nil, errors.New("Missing verified HTTP suite")
	}
	if w.Options["dryRun"] != true {
		var p struct {
			SchemaVersion int
			Executor      struct{ Binary json.RawMessage }
		}
		if err := json.Unmarshal(input.Base, &p); err != nil {
			return nil, err
		}
		if p.SchemaVersion == 2 {
			err := errProtocolCompatibility
			if w.inspectExecutor != nil {
				err = w.inspectExecutor(p.Executor.Binary)
			}
			if errors.Is(err, errProtocolCompatibility) {
				// A nonstandard version provider owns its original conventions.
				// The native inspector declines it before executing the binary.
				var ack struct{ Verified bool }
				err = source(planSourceStep{Action: "inspect-executor", Value: p.Executor.Binary}, &ack)
				if err == nil && !ack.Verified {
					return nil, errors.New("Missing registered executor verification")
				}
			}
			if err != nil {
				return nil, err
			}
		}
	}
	req, err := input.planRequest(w.Track, preset, w.Root, w.Options, catalog.ThroughputPolicy, source)
	if err != nil {
		return nil, err
	}
	plan, err := compileThroughputPlan(dist, req, func(step planSourceStep, value any) error {
		if step.Action == "response-sizes" {
			step.Value = req.Cases
		}
		return source(step, value)
	})
	if err != nil {
		return nil, err
	}
	return &throughputWorkloadPlan{plan, input}, nil
}
