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
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReportRejectsAnotherTraversalSource(t *testing.T) {
	raw := json.RawMessage(`{"profile":{"endpoint":"x","responseEncoding":"identity","target":{},"benchmark":{"traversalSource":"__g_DEFAULT-other"},"cases":[{"id":"scalar-add"}]}}`)
	var plan reportProfileBinding
	if err := json.Unmarshal([]byte(`{"endpoint":"x","responseEncoding":"identity","target":{},"benchmark":{"traversalSource":"__g_DEFAULT-graph"}}`), &plan); err != nil {
		t.Fatal(err)
	}
	verifier := reportStageVerifier{plan: plan, cases: map[string]*reportCaseRows{"scalar-add": {id: "scalar-add"}}}
	if _, err := verifier.bind(reportStageEntry{}, raw); err == nil || err.Error() != "Raw traversal source differs from frozen plan" {
		t.Fatalf("unexpected replay result: %v", err)
	}
}

func TestReportReplaysOnlyBoundStages(t *testing.T) {
	root := t.TempDir()
	profile := json.RawMessage(`{"endpoint":"x","target":{"evidenceFiles":["original"]},"responseEncoding":"identity","cases":[{"id":"a"}]}`)
	settings := json.RawMessage(`{"concurrency":[1],"exploreWarmupMs":0,"exploreDurationMs":1000,"confirmWarmupMs":0,"confirmDurationMs":2000,"confirmRepeats":1}`)
	stages := json.RawMessage(`[{"label":"cal-a","stage":"calibration"},{"label":"explore-b","rawDirectory":"old-host","stage":"exploration","rows":[{"correct":1000}]},{"label":"unexpected","rawDirectory":"old-host","stage":"exploration"},{"label":"explore-a","rawDirectory":"old-host","stage":"exploration"},{"label":"confirm-a","rawDirectory":"old-host","stage":"confirmation"},{"label":"confirm-a","rawDirectory":"old-host","stage":"confirmation"}]`)
	state, _ := jsJSON(map[string]any{"track": "http", "cases": []string{"a", "b"}, "stages": stages, "settings": settings})
	plan, _ := jsJSON(map[string]any{"profile": profile})
	var requests []int
	for _, name := range []string{"explore-a", "confirm-a"} {
		if err := os.MkdirAll(filepath.Join(root, name, "evidence"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	replay, err := replayReportStages(context.Background(), root, throughputReportInput{state, plan, "HTTP"}, func(i int, path string) (reportStageReading, error) {
		requests = append(requests, i)
		bound, _ := readGraphState(profile)
		bound.set("target", map[string]any{"evidenceFiles": []string{"relocated"}})
		bound.set("loads", []closedStageLoad{{"c1", "closed", 1}})
		bound.set("warmupMs", 0)
		bound.set("durationMs", 1000)
		bound.set("repeats", 1)
		rows := json.RawMessage(`[{"caseId":"a","concurrency":1,"loadId":"c1","repeat":1,"correct":4,"correctCompletedInWindowPerSecond":4,"issues":[]}]`)
		raw, _ := jsJSON(map[string]any{"profile": bound.wire(), "runs": rows, "verdict": "descriptive-only"})
		return reportStageReading{Analysis: raw}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(requests, []int{3, 4, 5}) || !reflect.DeepEqual(replay.Accepted, []int{3}) {
		t.Fatalf("dispatched %v, accepted %v", requests, replay.Accepted)
	}
	if len(replay.Issues) != 4 || replay.Issues[2].Reason != "Error: Raw scheduling differs from declared protocol" || replay.Issues[3].Reason != "Error: Duplicate stage" {
		t.Fatal(replay.Issues)
	}
	if len(replay.Incomplete) != 2 || replay.Incomplete[0]["stage"] != "confirmation" || replay.Incomplete[1]["stage"] != "exploration" {
		t.Fatal(replay.Incomplete)
	}
	var result struct {
		Rows    []json.RawMessage
		Highest any `json:"highestObservedConfirmedGoodput"`
	}
	if json.Unmarshal(replay.Cases[1], &result) != nil || len(result.Rows) != 0 || result.Highest != nil {
		t.Fatal(string(replay.Cases[1]))
	}
}

func TestReportRechecksFailedConfirmationFromCompletedAttempt(t *testing.T) {
	root := t.TempDir()
	profile := json.RawMessage(`{"endpoint":"x","target":{},"responseEncoding":"identity","cases":[{"id":"a"}]}`)
	state := json.RawMessage(`{
		"track":"http","status":"completed","cases":["a"],"incomplete":[],
		"settings":{"concurrency":[1],"exploreWarmupMs":0,"exploreDurationMs":1000,
			"confirmWarmupMs":0,"confirmDurationMs":1000,"confirmRepeats":1},
		"stages":[{"label":"explore-a","rawDirectory":"old-host","stage":"exploration"},
			{"label":"confirm-a","rawDirectory":"old-host","stage":"confirmation"}]
	}`)
	plan, _ := jsJSON(map[string]any{"profile": profile})
	for _, name := range []string{"explore-a", "confirm-a"} {
		if err := os.MkdirAll(filepath.Join(root, name, "evidence"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	bound, _ := readGraphState(profile)
	bound.set("loads", []closedStageLoad{{"c1", "closed", 1}})
	bound.set("warmupMs", 0)
	bound.set("durationMs", 1000)
	bound.set("repeats", 1)
	for _, caseVerdict := range []string{"quality-issues", "partial"} {
		replay, err := replayReportStages(context.Background(), root, throughputReportInput{state, plan, "HTTP"}, func(i int, _ string) (reportStageReading, error) {
			row := map[string]any{"caseId": "a", "concurrency": 1, "loadId": "c1", "repeat": 1, "correct": 4, "correctCompletedInWindowPerSecond": 4}
			verdict := "descriptive-only"
			if i == 1 {
				verdict = caseVerdict
				// A failed postcheck can follow a full set of correct rows.
				if caseVerdict != "partial" {
					row["failed"] = 1
				}
			}
			raw, _ := jsJSON(map[string]any{"profile": bound.wire(), "runs": []any{row}, "verdict": verdict})
			return reportStageReading{Analysis: raw}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		want := []map[string]string{{"caseId": "a", "stage": "confirmation"}}
		if len(replay.Issues) != 0 || len(replay.Accepted) != 2 || !reflect.DeepEqual(replay.Incomplete, want) {
			t.Fatalf("issues %v, accepted %v, incomplete %v", replay.Issues, replay.Accepted, replay.Incomplete)
		}
		var c struct {
			Confirmed                               []confirmedRate
			PeakConcurrency, RecommendedConcurrency *int
			HighestObservedConfirmedGoodput         *float64
			Rows                                    []json.RawMessage
		}
		if json.Unmarshal(replay.Cases[0], &c) != nil || len(c.Rows) != 2 || len(c.Confirmed) > 0 ||
			c.PeakConcurrency != nil || c.RecommendedConcurrency != nil || c.HighestObservedConfirmedGoodput != nil {
			t.Fatalf("invalid %s confirmation: %s", caseVerdict, replay.Cases[0])
		}
	}
}
