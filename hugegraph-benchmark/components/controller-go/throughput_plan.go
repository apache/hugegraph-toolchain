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
	"fmt"
	"io"
	"os"
)

// The validated workload adapter supplies platform identity and graph response
// sizes. Budget checks precede collection so invalid plans touch no executors.
type throughputPlanRequest struct {
	Executor                                            json.RawMessage
	MaxResponseBytes                                    int64
	Authorization                                       bool
	Track, Preset, Cache, Encoding, BudgetMode          string
	CalibrationOnly, CustomSettings, RefreshCalibration bool
	BudgetMs                                            *float64
	DrainMs, RequestTimeoutMs                           int64
	Suite, Settings, Graph, Cases, InitializationPolicy json.RawMessage
	CaseIDs                                             []string
}
type throughputPool struct {
	ID   string `json:"caseId"`
	Size int    `json:"size"`
	SHA  string `json:"sha256"`
}

type planSourceStep struct {
	Action string          `json:"action"`
	Value  json.RawMessage `json:"value,omitempty"`
	Bytes  []byte          `json:"bytes,omitempty"`
}
type planSource func(planSourceStep, any) error

func planThroughput(dist string, input io.Reader, output io.Writer) error {
	in, out := json.NewDecoder(input), json.NewEncoder(output)
	out.SetEscapeHTML(false)
	var req struct {
		throughputPlanRequest
		Workload *throughputWorkload
	}
	if err := in.Decode(&req); err != nil {
		return err
	}
	source := func(step planSourceStep, value any) error {
		if err := out.Encode(step); err != nil {
			return err
		}
		return in.Decode(value)
	}
	var result any
	var err error
	if req.Workload != nil {
		result, err = req.Workload.compile(dist, source)
	} else {
		result, err = compileThroughputPlan(dist, req.throughputPlanRequest, source)
	}
	return sendThroughputPlan(out, result, err)
}

func sendThroughputPlan(out *json.Encoder, result any, err error) error {
	if err != nil {
		var file *os.PathError
		var problem *configProblem
		if errors.As(err, &file) {
			return out.Encode(map[string]any{"action": "file-error", "fault": artifactIO(file.Op, file.Path, file.Err)})
		}
		if errors.As(err, &problem) {
			return out.Encode(struct {
				Action string `json:"action"`
				*configProblem
			}{"error", problem})
		}
		return err
	}
	return out.Encode(map[string]any{"action": "done", "result": result})
}

type compiledThroughputPlan struct {
	Preview         json.RawMessage             `json:"preview"`
	Representatives []calibrationRepresentative `json:"representatives"`
	Identity        json.RawMessage             `json:"identity"`
}

func compileThroughputPlan(dist string, req throughputPlanRequest, source planSource) (*compiledThroughputPlan, error) {
	graph := req.Track == "graph"
	if (!graph && req.Track != "http") || (req.Preset != "quick" && req.Preset != "standard") {
		return nil, fmt.Errorf("Invalid throughput track or preset")
	}
	var settings throughputSettings
	if err := json.Unmarshal(req.Settings, &settings); err != nil {
		return nil, err
	}
	ids := req.CaseIDs
	if !graph && req.Preset == "quick" {
		ids = []string{"scalar-add", "rows-4096", "string-1024k"}
	}
	var policy json.RawMessage
	var initialization struct{ BudgetMs, MaxTraceBytes int64 }
	if graph && !req.CalibrationOnly {
		if err := json.Unmarshal(req.InitializationPolicy, &initialization); err != nil {
			return nil, err
		}
		p, err := readGraphState(req.InitializationPolicy)
		if err != nil {
			return nil, err
		}
		p.set("maxTraceBytes", min(initialization.MaxTraceBytes, settings.MaxTraceBytes))
		policy = p.wire()
	}
	cost, code, message := budget(budgetInput{Settings: settings.windowSettings, Cases: len(ids), Graph: graph, CustomSettings: req.CustomSettings, CalibrationOnly: req.CalibrationOnly, Preset: req.Preset, BudgetMode: req.BudgetMode, InitializationBudgetMs: initialization.BudgetMs, DrainMs: req.DrainMs, RequestTimeoutMs: req.RequestTimeoutMs, BudgetMs: req.BudgetMs})
	if code != "" {
		return nil, invalidConfig(code, message)
	}
	var host struct {
		Runtime    json.RawMessage
		NodeBinary string
	}
	native := registeredDriver(req.Executor)
	if native {
		var err error
		host.Runtime, err = nativeDriverHost()
		if err != nil {
			return nil, err
		}
	} else if err := source(planSourceStep{Action: "driver"}, &host); err != nil {
		return nil, err
	}
	identity, err := req.driverIdentity(dist, host.Runtime, host.NodeBinary, source)
	if err != nil {
		return nil, err
	}
	digest := func(v json.RawMessage) (string, error) { return sourceValueDigest(v, source) }
	reps := []calibrationRepresentative{{"scalar-add", 1000}, {"rows-4096", 40}}
	var pools []throughputPool
	scope := "Closed-loop HTTP service throughput; existing endpoint, same JVM unless externally changed. No graph queries or automatic capacity certification."
	if graph {
		var sizes map[string]int
		if native {
			sizes, err = graphResponseSizes(req.Cases)
			if err != nil {
				return nil, err
			}
		} else if err := source(planSourceStep{Action: "response-sizes"}, &sizes); err != nil {
			return nil, err
		}
		sum, err := digest(req.Cases)
		if err != nil {
			return nil, err
		}
		identity.set("pools", sum)
		var cases []struct {
			ID          string
			RequestPool json.RawMessage
		}
		if err = json.Unmarshal(req.Cases, &cases); err != nil {
			return nil, err
		}
		largest, size := "", -1
		for _, c := range cases {
			var requests []json.RawMessage
			if err = json.Unmarshal(c.RequestPool, &requests); err != nil {
				return nil, err
			}
			sum, err := digest(c.RequestPool)
			if err != nil {
				return nil, err
			}
			pools = append(pools, throughputPool{c.ID, len(requests), sum})
			if c.ID != "point" {
				n, ok := sizes[c.ID]
				if !ok || n < 0 {
					return nil, fmt.Errorf("Missing graph response size for %s", c.ID)
				}
				if n > size {
					largest, size = c.ID, n
				}
			}
		}
		if largest == "" {
			return nil, fmt.Errorf("Missing graph calibration representative")
		}
		reps = []calibrationRepresentative{{"point", 1000}, {largest, 40}}
		var binding struct{ Dataset struct{ ScaleFactor int } }
		if err = json.Unmarshal(req.Graph, &binding); err != nil {
			return nil, err
		}
		scope = fmt.Sprintf("End-to-end graph queries over HTTP; declared SF%d source and recorded target import coverage, deterministic frozen pools, independent semantic references. Observed throughput, no automatic capacity certification.", binding.Dataset.ScaleFactor)
	}
	var suite struct{ BundleSHA256, TraversalSource string }
	if err = json.Unmarshal(req.Suite, &suite); err != nil {
		return nil, err
	}
	if suite.TraversalSource != "" {
		identity.set("traversalSource", suite.TraversalSource)
		scope += " Compatibility requests include aliases.g; compare only identical traversal sources."
	}
	cacheInput, err := jsJSON(map[string]any{"identity": identity.wire(), "suite": suite.BundleSHA256, "requestCap": settings.MaxRequestsPerPhase, "traceCap": settings.MaxTraceBytes})
	if err != nil {
		return nil, err
	}
	key, err := digest(cacheInput)
	if err != nil {
		return nil, err
	}

	preview := newGraphState()
	preview.set("schemaVersion", 1)
	preview.set("kind", req.Track+"-throughput-run")
	preview.set("version", throughputVersion)
	preview.set("track", req.Track)
	preview.set("preset", req.Preset)
	preview.set("calibrationOnly", req.CalibrationOnly)
	preview.set("customSettings", req.CustomSettings)
	preview.set("suite", req.Suite)
	if graph {
		preview.set("graph", req.Graph)
		preview.set("parameterPools", pools)
	}
	preview.set("cases", ids)
	preview.set("settings", req.Settings)
	preview.set("fixedWindowMs", cost.Fixed)
	preview.set("defaultBudgetMs", cost.Default)
	preview.set("firstCalibrationWindowMs", 80000)
	if policy != nil {
		preview.set("targetInitialization", policy)
	}
	preview.set("budgetMs", cost.Budget)
	preview.set("budgetMode", req.BudgetMode)
	preview.set("conservativeBudgetMs", cost.Conservative)
	preview.set("cleanupReserveMs", cost.Cleanup)
	preview.set("cacheKey", key)
	preview.set("cache", req.Cache)
	preview.set("encoding", req.Encoding)
	preview.set("requestCapPerPhase", settings.MaxRequestsPerPhase)
	preview.set("traceCapPerChild", settings.MaxTraceBytes)
	preview.set("maxTotalTraceBytes", settings.MaxTotalTraceBytes)
	preview.set("scope", scope)
	preview.set("refreshCalibration", req.RefreshCalibration)
	preview.set("performanceAccepted", false)
	return &compiledThroughputPlan{preview.wire(), reps, identity.wire()}, nil
}
