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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEngineeringNegativeNeedsMatchedOriginalSource(t *testing.T) {
	var arms []json.RawMessage
	for i, point := range headroomGrid() {
		run := "hhr-0123456789abcdef-" + point.ID
		arm := evidenceObject{"runId": run, "cellId": point.ID, "blockId": point.Block, "ratePerSecond": point.Rate, "driverCpus": point.CPUs, "issues": []string{"ENOENT"}, "valid": false}
		if i == 0 {
			cells := []evidenceObject{}
			for n, name := range representativeCases {
				cells = append(cells, evidenceObject{"caseId": name, "physicalArmRunId": run, "runId": fmt.Sprintf("r%04d", n+1), "observations": 1010, "qualityStatus": "passed", "pressureStatus": "passed"})
			}
			cells[0]["qualityStatus"] = "failed"
			cells[0]["originalIssues"] = []string{"measurement:dropped-arrivals", "unregistered"}
			arm["cells"], arm["rawManifestSha256"], arm["valid"], arm["issues"] = cells, strings.Repeat("b", 64), true, []string{}
		}
		data, _ := jsJSON(arm)
		arms = append(arms, data)
	}
	summary := assessHeadroom(arms, nil)
	refs := evidenceObject{"sourceSelectionSha256": calibrationSourceSelection, "assessmentCriteriaSha256": headroomCriteria}
	for _, key := range strings.Fields("planLockSha256 executionSpecSha256 assessmentBindingSha256 preDispatchLaunchRecordSha256 controllerStartEvidenceSha256") {
		refs[key] = strings.Repeat("a", 64)
	}
	summary.set("references", refs)
	summary.set("kind", gateProtocols["driver-headroom"].kind())
	summary.set("operationVersion", gateProtocols["driver-headroom"].operation)
	summary.set("registration", evRecord("verified", true))
	summary.set("verifiedPhysicalArms", 1)
	summary.set("verification", evRecord("valid inputClosureStable issues", false, true, []string{}))
	summary.set("arms", arms)
	report := evDecode(summary.wire())
	check := func() engineeringPart { return engineeringReader("driverHeadroom", report, nil) }
	part := check()
	if part.Verified || part.Status != "failed" || part.Failures == nil || len(*part.Failures) != 1 || !evSame((*part.Failures)[0]["symptoms"], []string{"measurement:dropped-arrivals"}) {
		t.Fatalf("unexpected projection %+v", part)
	}
	if part.caseState("driver-headroom", "scalar-add") != "failed" || part.caseState("driver-headroom", "rows-4096") != "unknown" || part.caseState("warmup-stability", "scalar-add") != "unknown" {
		t.Fatal("failure escaped its verified case")
	}
	gateItem(report["cells"], 0)["observations"] = 1001.
	if p := check(); p.Status != "unknown" || p.Observed != nil || p.Failures != nil {
		t.Fatal("unreconciled projection was trusted")
	}
}

func TestEngineeringArchiveRefusesSymlinksAndChangedFiles(t *testing.T) {
	root := t.TempDir()
	info, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	a := aa005Archive{gateChecks: gateChecks{prefix: "AA005"}, root: root, identity: info, cap: 32, ctx: context.Background(), files: map[string]presetFile{}, stamps: map[string]os.FileInfo{}}
	path := filepath.Join(root, "record")
	if err = os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	a.json("record")
	if err = a.finish(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if evCode(a.finish(), "") != "AA005_INPUT_CHANGED" {
		t.Fatal("replacement not detected")
	}
	a.err = nil
	if err = os.Symlink(root, filepath.Join(root, "redirect")); err != nil {
		t.Fatal(err)
	}
	a.json("redirect/record")
	if evCode(a.err, "") != "AA005_DIRECTORY" {
		t.Fatal("followed directory alias")
	}
	if aa005Member("../record") || aa005Member("a//record") || aa005Member("/absolute") {
		t.Fatal("invalid archive member")
	}
}

func TestEngineeringObservedScopeAndEscaping(t *testing.T) {
	parts := []engineeringPart{}
	for _, id := range engineeringIDs {
		parts = append(parts, missingEngineeringPart(id, "not-provided"))
	}
	p := &parts[0]
	p.Verified = true
	p.Gates["repeatability-aa"] = evidenceObject{"status": "passed"}
	p.Limits = []string{`</li><script>alert(1)</script>`}
	comparison := evidenceObject{"status": "passed", "unknownConditions": []any{"missing"}}
	engineering, coverage := engineeringProjection(parts, comparison)
	if engineering["accepted"] != false || coverage["fullElevenStatus"] != "unknown" {
		t.Fatal("content lock expanded coverage")
	}
	raw, err := engineeringEncode(evidenceObject{"engineering": engineering, "coverage": coverage, "comparison": comparison, "limits": engineeringLimits})
	if err != nil {
		t.Fatal(err)
	}
	html := string(engineeringHTML(evDecode(raw)))
	if strings.Contains(html, "<script>") || !strings.Contains(html, "&lt;script&gt;") || !strings.Contains(html, "Existing reader contribution") {
		t.Fatal("unsafe or incomplete HTML")
	}
}
