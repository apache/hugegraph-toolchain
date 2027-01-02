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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPhaseCountsAreTextInOfflineReports(t *testing.T) {
	var phase reportPhaseDetails
	if err := json.Unmarshal([]byte(`{"failed":"<b>marker</b>","sent":17,"scheduling":{"unresolved":"<i>other</i>"}}`), &phase); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	detailPhase(&out, phase)
	for _, text := range []string{"&lt;b&gt;marker&lt;/b&gt;", "&lt;i&gt;other&lt;/i&gt;", "/17", "undefined"} {
		if !strings.Contains(out.String(), text) {
			t.Fatalf("missing %q in %s", text, out.String())
		}
	}
}

func TestOfflineReportStopsOnDuplicateAndRequiresLivePublisher(t *testing.T) {
	for _, duplicate := range []bool{true, false} {
		dir := filepath.Join(t.TempDir(), "out")
		req := offlineReportRequest{Inputs: []viewInput{{ID: "a", Group: "base"}, {ID: "b", Group: "new"}, {ID: "c", Group: "base"}}, Directory: dir}
		var steps []string
		_, err := executeOfflineReport(context.Background(), req, func(s comparisonReadStep, dest any) error {
			steps = append(steps, s.Action)
			switch s.Action {
			case "read":
				sha := req.Inputs[s.Index].ID
				if duplicate {
					sha = "same"
				}
				dest.(*offlineReading).Analysis = json.RawMessage(`{"rawManifestSha256":"` + sha + `","profile":{"cases":[{"id":"q"}],"loads":[{"id":"l"}],"repeats":1},"runs":[]}`)
			case "reporter":
				*dest.(*json.RawMessage) = json.RawMessage(`{"version":"dev"}`)
			case "publish":
				*dest.(*bool) = false
			default:
				t.Fatalf("unexpected step %v", s)
			}
			return nil
		})
		want := []string{"read", "read", "read", "reporter", "publish"}
		if duplicate {
			want = []string{"read", "read"}
			var fault *archivePublicationError
			if !errors.As(err, &fault) || fault.Fault.Code != "COMPARE_DUPLICATE_RAW" {
				t.Fatal(err)
			}
		} else if err == nil || err.Error() != "Missing report publication acknowledgement" {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(steps, want) {
			t.Fatalf("steps %v, expected %v", steps, want)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("unexpected output: %v", err)
		}
	}
}

func TestOfflineReportBindsOriginalPathsForCompatibilityReader(t *testing.T) {
	root := t.TempDir()
	for _, sub := range []string{"first", "second"} {
		dir := filepath.Join(root, sub)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "raw.lock.json"), []byte(`{"schemaVersion":4}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := filepath.Join(root, "compare.json")
	raw := []byte(`{"groups":[{"id":"a","runs":[{"id":"one","path":"first"}]},{"id":"b","runs":[{"id":"two","path":"second"}]}]}`)
	if err := os.WriteFile(manifest, raw, 0600); err != nil {
		t.Fatal(err)
	}
	opts, _ := jsJSON(map[string]any{"manifest": manifest, "dryRun": true})
	var calls []string
	result, err := planAndExecuteOffline(context.Background(), opts, false, func(step comparisonReadStep, dest any) error {
		calls = append(calls, step.Action)
		switch step.Action {
		case "bind":
			if step.Request.Inputs[1].Directory != filepath.Join(root, "second") {
				t.Fatal(step.Request.Inputs)
			}
			*dest.(*bool) = true
			return os.WriteFile(manifest, []byte("changed after planning"), 0600)
		case "read":
			sha := []string{"a", "b"}[step.Index]
			dest.(*offlineReading).Analysis = json.RawMessage(`{"rawManifestSha256":"` + sha + `","profile":{"cases":[{"id":"q"}],"loads":[{"id":"l"}],"repeats":1},"runs":[]}`)
		case "reporter":
			*dest.(*json.RawMessage) = json.RawMessage("{}")
		default:
			t.Fatalf("unexpected action %s", step.Action)
		}
		return nil
	})
	if err != nil || !json.Valid(result) || !reflect.DeepEqual(calls, []string{"bind", "read", "read", "reporter"}) {
		t.Fatalf("%v %v", err, calls)
	}
}
