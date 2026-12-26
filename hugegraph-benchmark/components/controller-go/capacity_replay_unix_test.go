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
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestReplayExhaustionRetainsDenominator(t *testing.T) {
	for _, c := range []struct {
		reason    string
		remaining time.Duration
		limit     int64
	}{
		{"CAPACITY_REPORT_BYTE_BUDGET", time.Minute, 2 << 20},
		{"CAPACITY_REPORT_DEADLINE", time.Second, 128 << 20},
	} {
		t.Run(c.reason, func(t *testing.T) {
			r := capacityReplay{ctx: context.Background(), deadline: time.Now().Add(c.remaining), cap: c.limit, records: []*capacityRecord{
				{id: "done", status: "reverified", rawIDs: []string{"a"}},
				{id: "pending", status: "not-started", source: "pending"},
				{id: "missing", status: "not-started", issues: []string{"CAPACITY_POINT_NOT_STARTED"}},
			}}
			if err := r.rebuild(); err != nil {
				t.Fatal(err)
			}
			if r.exhausted != c.reason || len(r.records) != 3 || len(r.records[0].issues) != 0 || !slices.Equal(r.records[1].issues, []string{c.reason}) || !slices.Equal(r.records[2].issues, []string{"CAPACITY_POINT_NOT_STARTED"}) {
				t.Fatalf("incorrect exhausted rows: %+v", r)
			}
		})
	}
	r := capacityReplay{ctx: context.Background(), deadline: time.Now().Add(time.Minute), output: t.TempDir(), cap: 100, reserved: 80, used: 15}
	if err := r.write("x", []byte("123456")); evCode(err, "") != "CAPACITY_REPORT_BYTE_BUDGET" {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(r.output, "x")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := r.write("x", []byte("12345")); err != nil || r.used != 20 {
		t.Fatal(err, r.used)
	}
}

func TestCapacityReplayIndependentWindows(t *testing.T) {
	rows := []*capacityRecord{
		{window: true, dir: "a", boot: "x", start: 100, end: 200, execution: "e1", runIDs: []string{"r1"}},
		{window: true, dir: "b", boot: "x", start: 155, end: 230, execution: "e2", runIDs: []string{"r1"}},
		{window: true, dir: "c", boot: "y", start: 160, end: 230, execution: "e3", runIDs: []string{"r3"}},
	}
	markCapacityAssociations(rows)
	for _, r := range rows[:2] {
		if !slices.Equal(r.issues, []string{"CAPACITY_RUN_REUSED", "CAPACITY_EXECUTION_WINDOWS_OVERLAP"}) {
			t.Fatal(r.issues)
		}
	}
	if len(rows[2].issues) != 0 {
		t.Fatal("compared different boots")
	}
	source := evDecode([]byte(`{"schemaVersion":1,"kind":"http-capacity-source-independence","executions":[{"actualDirectory":"src","executionId":"src1","runIds":["rs"],"rawManifestSha256s":["raw1"],"window":{"boot":"x","start":"20","end":"100"}}],"unavailable":[]}`))
	rows[1].rawIDs = []string{"raw1"}
	if err := markIndependent(rows, source); err != nil {
		t.Fatal(err)
	}
	if !rows[0].independent || rows[1].independent || rows[2].independent || !slices.Contains(rows[1].issues, "CONFIRMATION_EXPLORATION_RAW_REUSED") || !slices.Contains(rows[2].issues, "CONFIRMATION_SOURCE_CLOCK_DOMAIN_UNKNOWN") {
		t.Fatal("unexpected independence", rows[0].issues, rows[1].issues, rows[2].issues)
	}
}
