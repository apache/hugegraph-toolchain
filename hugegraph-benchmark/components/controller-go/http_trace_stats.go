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
	"math"
	"slices"
)

// Node preserves the order in which outcomes, HTTP status codes and graph
// strata first appeared. That order is visible in exported JSON reports.
type traceCounts struct {
	values map[string]int
	order  []string
}

func (c *traceCounts) add(key string) {
	if c.values == nil {
		c.values = make(map[string]int)
	}
	if _, exists := c.values[key]; !exists {
		c.order = append(c.order, key)
	}
	c.values[key]++
}
func (c traceCounts) MarshalJSON() ([]byte, error) {
	obj := newGraphState()
	for _, k := range c.order {
		obj.set(k, c.values[k])
	}
	return obj.wire(), nil
}

type traceQuantiles []float64

func (values traceQuantiles) MarshalJSON() ([]byte, error) {
	var result struct {
		Count int      `json:"count"`
		P50   *float64 `json:"p50"`
		P95   *float64 `json:"p95"`
		P99   *float64 `json:"p99"`
		Max   *float64 `json:"max"`
	}
	result.Count = len(values)
	if len(values) > 0 {
		slices.Sort(values)
		nearest := func(p float64) *float64 { return &values[int(math.Ceil(float64(len(values))*p))-1] }
		result.P50, result.P95, result.P99, result.Max = nearest(.5), nearest(.95), nearest(.99), &values[len(values)-1]
	}
	return json.Marshal(result)
}

type traceExample struct {
	Trace       string          `json:"trace"`
	Sequence    int             `json:"sequence"`
	Phase       string          `json:"phase"`
	Outcome     string          `json:"outcome"`
	Status      json.RawMessage `json:"status,omitempty"`
	ScheduledMs float64         `json:"scheduledMs"`
	ObservedMs  any             `json:"observedMs"`
}
type tracePhase struct {
	windows           *arrivalPhase
	cost              *driverPhaseCost
	completion        *completionPhase
	name              string
	duration, elapsed float64
	ids               map[int]struct{}
	largestID         int
	visits            map[int]int
	Scheduled         int         `json:"scheduled"`
	Contiguous        bool        `json:"contiguous"`
	Sent              int         `json:"sent"`
	Completed         int         `json:"completed"`
	Correct           int         `json:"correct"`
	Failed            int         `json:"failed"`
	Dropped           int         `json:"dropped"`
	Late              int         `json:"late"`
	Bytes             float64     `json:"bytes"`
	DecodedBytes      float64     `json:"decodedBytes"`
	SuccessInWindow   int         `json:"successInWindow"`
	Counts            traceCounts `json:"counts"`
	StatusCounts      traceCounts `json:"statusCounts"`
	Encodings         traceCounts `json:"encodings"`
	Strata            traceCounts `json:"strata"`
	UniqueSent        int         `json:"uniqueSent"`
	VisitsMin         int         `json:"visitsMin"`
	VisitsMax         int         `json:"visitsMax"`
	Scheduling        struct {
		PhaseBoundary int `json:"phaseBoundary"`
		MaxStartDelay int `json:"maxStartDelay"`
		Unresolved    int `json:"unresolved"`
	} `json:"scheduling"`
	Examples         []traceExample `json:"examples"`
	CorrectEndToEnd  traceQuantiles `json:"correctEndToEndMs"`
	CorrectResponse  traceQuantiles `json:"correctResponseMs"`
	CompleteResponse traceQuantiles `json:"allCompleteResponseMs"`
	FailureDuration  traceQuantiles `json:"failedDurationMs"`
	SchedulerDelay   traceQuantiles `json:"schedulerDelayMs"`
	Validation       traceQuantiles `json:"validationMs"`
	Decode           traceQuantiles `json:"decodeMs"`
	WireSizes        traceQuantiles `json:"wireBodyBytes"`
	DecodedSizes     traceQuantiles `json:"decodedBodyBytes"`
}

func (p *tracePhase) finish(poolSize int) {
	p.Scheduled = len(p.ids)
	p.Contiguous = p.largestID+1 == p.Scheduled
	p.UniqueSent = len(p.visits)
	if poolSize > 0 && p.UniqueSent == poolSize {
		p.VisitsMin = p.Sent
	}
	for _, count := range p.visits {
		p.VisitsMin = min(p.VisitsMin, count)
		p.VisitsMax = max(p.VisitsMax, count)
	}
}
