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
	"encoding/json"
	"math"
	"testing"
)

func TestHeadroomToleranceUsesDirectionalAndSymmetricBudgets(t *testing.T) {
	for _, item := range []struct {
		x, y      float64
		symmetric bool
		status    string
	}{
		{10, 11, true, "passed"}, {10, 11.01, true, "failed"}, {11.01, 10, false, "passed"}, {11.01, 10, true, "failed"},
		{math.NaN(), 1, true, "unknown"}, {-1, 2, false, "unknown"},
	} {
		if got := evDecode(headroomTolerance(item.x, item.y, item.symmetric))["status"]; got != item.status {
			t.Errorf("%+v got %v", item, got)
		}
	}
}

func TestHeadroomDenominatorAndFailurePrecedence(t *testing.T) {
	generate := func(observations int, status string) []json.RawMessage {
		rows := []json.RawMessage{}
		for i, point := range headroomGrid() {
			cells := []json.RawMessage{}
			for _, name := range representativeCases {
				quality := "passed"
				if i == 0 {
					quality = status
				}
				transitions := []json.RawMessage{evRecord("metric status", "correctResponseMs.p50", "passed"), evRecord("metric status", "correctResponseMs.p95", "passed")}
				cells = append(cells, evRecord("caseId p99 observations qualityStatus pressureStatus transitions", name, 1, observations, quality, "passed", transitions))
			}
			rows = append(rows, evRecord("cellId valid cells", point.ID, true, cells))
		}
		return rows
	}
	for _, sample := range []struct {
		arms   []json.RawMessage
		issues []string
		expect string
	}{
		{nil, nil, "unknown"}, {generate(1000, "passed"), nil, "passed"}, {generate(1000, "passed")[:11], nil, "unknown"},
		{generate(1000, "failed")[:1], nil, "failed"}, {generate(999, "passed"), nil, "unknown"}, {generate(1000, "passed"), []string{"unavailable"}, "unknown"},
	} {
		doc := evDecode(assessHeadroom(sample.arms, sample.issues).wire())
		if doc["status"] != sample.expect || len(asList(doc["cells"])) != 36 || len(asList(doc["p99Comparisons"])) != 36 || doc["performanceAccepted"] != false {
			t.Fatal(doc["status"], sample.expect)
		}
	}
}

func TestHeadroomChecksOriginalProcessAndQuota(t *testing.T) {
	endpoint := evDecode([]byte(`{"kind":"http-driver-workflow-cpu-endpoint","label":"before","containerId":"driver","identity":{"bootId":"boot","pid":17,"startTimeTicks":"20"},"beforeMonotonicNs":"1","afterMonotonicNs":"2","procStatRaw":"17 (name with ) inside) S 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20","procCgroupRaw":"0::/driver","cpuStatRaw":"usage_usec 123","cpuMaxRaw":"200000 100000"}`))
	check := func() error {
		g := gateChecks{prefix: "HEADROOM"}
		g.cpuEndpoint(endpoint, "before", "driver", "boot", 2)
		return g.err
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	endpoint["cpuMaxRaw"] = "100000 100000"
	if code := evCode(check(), ""); code != "HEADROOM_CPU_ENDPOINT_QUOTA" {
		t.Fatal(code)
	}
	endpoint["procStatRaw"] = "17 (other) S"
	if code := evCode(check(), ""); code != "HEADROOM_PROC_IDENTITY" {
		t.Fatal(code)
	}
}
