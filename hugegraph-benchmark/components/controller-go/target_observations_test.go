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
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestObservationFormatsAndWindowBoundaries(t *testing.T) {
	for _, s := range []string{"2026-10-25T00:00:00Z", "2026-10-25T01:30:00.00091+0130", "2026-10-24T24:00Z", "2026-10-25T00:00:00-00:00"} {
		ms, err := observationMillis(s)
		if err != nil || isoObservationTime(ms) != "2026-10-25T00:00:00.000Z" {
			t.Fatal(s, ms, err)
		}
	}
	for _, s := range []string{"2026-13-01T00:00:00Z", "2026-10-25T24:00:00.001Z", "2026-10-25T01:00+2500", "missing"} {
		ms, err := observationMillis(s)
		if err != nil || !math.IsNaN(ms) {
			t.Fatal(s, ms, err)
		}
	}
	for format, raw := range map[string]string{
		"sf100-host-guard-v1":         `{"atUnix":"1","swapTotalBytes":"0"}`,
		"http-standalone-observer-v1": `{"time":1,"hostMemory":"MemTotal: 16 kB\rSwapTotal: 0000 kB\r"}`,
		"http-resource-collector-v1":  `{"schemaVersion":1,"kind":"http-resource-sample","observedAt":"1970-01-01T01:00:01+0100","host":{"memoryBytes":{"SwapTotal":0}}}`,
	} {
		h, err := readHostObservations(context.Background(), []byte(raw+"\n"), format)
		if err != nil || len(h) != 1 || h[0] != (hostObservation{1000, "0"}) {
			t.Fatal(format, h, err)
		}
	}
	host := []hostObservation{{0, "1"}, {1000, "0"}, {2000, "0"}, {3000, ""}}
	for _, c := range []struct {
		start, end, gap float64
		want            string
	}{
		{1000, 2000, 1000, `{"status":"sampled-disabled","samples":2,"maximumGapMs":1000}`},
		{0, 2000, 1000, `{"status":"enabled-in-covering-samples","samples":3,"maximumGapMs":1000}`},
		{2000, 3000, 1000, `{"status":"unknown","reason":"swap-metric-unavailable","maximumGapMs":1000}`},
		{2000, 3000, 500, `{"status":"unknown","reason":"sample-gap","maximumGapMs":1000}`},
		{-50, 500, 2000, `{"status":"unknown","reason":"sample-range-does-not-enclose-window"}`},
	} {
		if got := string(swapObservation(host, c.start, c.end, c.gap)); got != c.want {
			t.Fatalf("%s != %s", got, c.want)
		}
	}
}

func TestLoggedPausesAreBoundToRolesAndOffsets(t *testing.T) {
	gc := gcObservations{seen: map[gcIdentity]bool{}}
	pre := "测量\n[2026-10-25T00:00:00Z][gc,start] GC(1) Pause start\n"
	line := "[2026-10-25T00:00:01.010+0000][gc] GC(1) Pause Full 10.000ms\r\n"
	err := gc.read(context.Background(), []byte(pre+line+strings.TrimSuffix(line, "\n")), "server", "gc.log")
	if err != nil || len(gc.pauses) != 1 || gc.pauses[0].Offset != len(pre) || gc.logs[0].Unknown != 1 {
		t.Fatal(gc, err)
	}
	if err = gc.read(context.Background(), []byte(line), "store", "store.log"); err != nil {
		t.Fatal(err)
	}
	end := gc.pauses[0].End
	for _, c := range []struct {
		start, end, overlap float64
		count               int
	}{{end - 5, end, 10, 2}, {end, end + 1, 0, 0}, {end - 12, end - 10, 0, 0}} {
		var v struct {
			LoggedPauses         int
			LoggedPauseOverlapMs float64
		}
		if err = json.Unmarshal(gc.overlap(c.start, c.end), &v); err != nil || v.LoggedPauses != c.count || v.LoggedPauseOverlapMs != c.overlap {
			t.Fatal(v, err)
		}
	}
	if err = gc.read(context.Background(), []byte(line), "server", "rotated.log"); !errors.Is(err, observationError("duplicate pause in provided logs")) {
		t.Fatal(err)
	}
}
