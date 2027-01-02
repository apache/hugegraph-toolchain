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
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestGeneratorWindowPolicy(t *testing.T) {
	candidate := func(latency float64) evidenceObject {
		return evidenceObject{"startMs": 0, "endMs": 10000, "metrics": evidenceObject{"correctResponseMs": evidenceObject{"p50": latency, "p95": latency}}}
	}
	run := func(end evidenceObject) bool {
		raw := evRecord("phases", []any{evRecord("name windows", "warmup", []any{candidate(10), candidate(10)}), evRecord("name windows", "measurement", []any{candidate(10), candidate(10), candidate(10), end})})
		_, ok := generatorWarmup(raw)
		return ok
	}
	if !run(candidate(12)) || run(candidate(12.001)) || run(evidenceObject{"startMs": 0, "endMs": 10000}) {
		t.Fatal("warmup/trend must require all full windows and respect tolerance")
	}
	if _, ok := generatorTolerance(11, 10, false); !ok {
		t.Fatal("inclusive limit")
	}
	if _, ok := generatorTolerance(11.01, 10, false); ok {
		t.Fatal("pair comparison must use smaller reference")
	}
	if _, ok := generatorTolerance(11.01, 10, true); !ok {
		t.Fatal("directional reference lost")
	}
	if _, ok := generatorTolerance(math.NaN(), 10, true); ok {
		t.Fatal("missing quantile accepted")
	}
}

func TestGeneratorWireDoesNotAcceptChangedBodyOrEncoding(t *testing.T) {
	meta := evidenceObject{"sha256": evidenceSHA([]byte("123")), "bytes": 3.}
	path := filepath.Join(t.TempDir(), "samples.ndjson")
	for _, item := range []struct {
		encoding string
		payload  string
		size     int
		pass     bool
	}{
		{"gzip", "123", 3, true}, {"gzip", "321", 3, false}, {"identity", "123", 3, false}, {"gzip", "123", 2, false},
	} {
		sample := evRecord("completeResponse responseEncoding bodySha256 bytes", true, item.encoding, evidenceSHA([]byte(item.payload)), item.size)
		if err := os.WriteFile(path, append(sample, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		result, err := generatorWire(context.Background(), path, "gzip", meta)
		if item.pass != (err == nil) || item.pass && evDecode(result)["completeResponses"] != 1.0 {
			t.Fatalf("%+v: %s %v", item, result, err)
		}
	}
}

func TestGeneratorPressureIncludesBoundaryIntervals(t *testing.T) {
	env := generatorArmEvidence{intervals: []generatorInterval{
		{start: 1, end: 10, available: true, hasCPU: true, hasThrottle: true, cpu: .8},
		{start: 10, end: 20, available: true, hasCPU: true, hasThrottle: true, cpu: .4},
		{start: 20, end: 30, available: true, hasCPU: true, hasThrottle: true, cpu: .2, throttle: 1},
	}}
	wire, issues, err := env.pressure(evidenceObject{"startedMonotonicNs": "10", "finishedMonotonicNs": "20"})
	if err != nil || evDecode(wire)["samples"] != 3.0 || len(issues) != 1 || issues[0] != "provider-pressure-observed" {
		t.Fatal(string(wire), err)
	}
}
