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
	"strings"
	"testing"
)

func TestCapacityReportReceipt(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name          string
		confirmation  bool
		points, valid any
		accepted      any
		ok            bool
	}{
		{"exploration", false, 11, 10, false, true},
		{"partial confirmation", true, 0, 0, false, true},
		{"empty exploration", false, 0, 0, false, false},
		{"too many confirmation points", true, 67, 66, false, false},
		{"valid exceeds total", false, 11, 12, false, false},
		{"fractional", false, 11.5, 11, false, false},
		{"null points", true, nil, 0, false, false},
		{"unearned acceptance", false, 11, 11, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{"points": tc.points, "validPoints": tc.valid, "planDigest": digest,
				"engineeringAccepted": false, "statisticsCertified": false,
				"performanceAccepted": tc.accepted, "directory": "/report"}
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := capacityReportReceipt(raw, "/report", tc.confirmation)
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected receipt %s, error %v", wire, err)
			}
			if err != nil {
				return
			}
			if !strings.HasPrefix(string(wire), `{"directory":"/report","planDigest":"`+digest+`","points":`) ||
				!strings.HasSuffix(string(wire), `,"reportJson":"/report/report.json","reportHtml":"/report/report.html"}`) {
				t.Fatalf("unexpected public receipt: %s", wire)
			}
			if _, err = capacityReportReceipt(raw, "/another-report", tc.confirmation); err == nil {
				t.Fatal("accepted a different output directory")
			}
			fields["unrecognized"] = false
			raw, _ = json.Marshal(fields)
			if _, err = capacityReportReceipt(raw, "/report", tc.confirmation); err == nil {
				t.Fatal("accepted undeclared result field")
			}
		})
	}
}
