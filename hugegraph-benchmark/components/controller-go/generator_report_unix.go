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
	"bytes"
	_ "embed"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"text/template"
)

//go:embed generator_report.html.tmpl
var generatorPage string
var generatorTemplate = template.Must(template.New("generator").Parse(generatorPage))

func (r *generatorReview) hostProof(output evidenceRoot, ex evidenceObject) (evidenceObject, error) {
	input := evidenceObject{"directory": filepath.Join(output.root, "clock-proof")}
	if err := clockEvidenceFiles(r.ctx, r.dist, input); err != nil {
		return nil, err
	}
	proof, err := verifyHostProof(input, asObject(evAt(r.plan, "request.binary")))
	if err != nil {
		return nil, err
	}
	if proof["imageId"] != evAt(r.plan, "request.runtime.image") || proof["hostBootId"] != ex["hostBootId"] {
		return nil, generatorFailure("clock proof image/boot")
	}
	return proof, nil
}

func generatorComparisons(group []generatorCell) (json.RawMessage, bool) {
	rows := []json.RawMessage{}
	passed := len(group) == 4
	if !passed {
		return nil, false
	}
	for _, pair := range [][2]int{{0, 1}, {3, 2}, {0, 3}, {1, 2}} {
		a, b := group[pair[0]], group[pair[1]]
		result, ok := generatorTolerance(a.p99, b.p99, false)
		item := newGraphState()
		item.set("arms", []string{a.arm.ID, b.arm.ID})
		evView(result).copyTo(item, "differenceMs budgetMs passed")
		rows = append(rows, item.wire())
		passed = passed && ok && a.status == "eligible" && b.status == "eligible"
	}
	status := "unknown-or-not-qualified"
	if passed {
		status = "engineering-pass"
	}
	return evRecord("caseId encoding comparisons status", group[0].item.ID, group[0].encoding, rows, status), passed
}

func (r *generatorReview) report(out string) (json.RawMessage, error) {
	output := r.child("output")
	lock, delivery, err := output.document("delivery.lock.json", 8<<20)
	if err != nil {
		return nil, err
	}
	if lock["kind"] != "http-generator-calibration-evidence" {
		return nil, generatorFailure("delivery kind")
	}
	if err = checkGeneratorInventory(r.ctx, output.root, evView(delivery)["files"], true, false); err != nil {
		return nil, err
	}
	ex, err := output.object("execution.json")
	if err != nil {
		return nil, err
	}
	result, err := output.object("result.json")
	if err != nil {
		return nil, err
	}
	cleanup, cleanupRaw, err := output.document("cleanup.json", 8<<20)
	if err != nil {
		return nil, err
	}
	if ex["planSha256"] != r.planSHA || ex["environmentKind"] != generatorKind {
		return nil, generatorFailure("execution plan")
	}
	global := []string{}
	proof, err := r.hostProof(output, ex)
	if err != nil {
		global = append(global, err.Error())
	}
	cells, armReports := []json.RawMessage{}, []json.RawMessage{}
	groups := make([][]generatorCell, len(r.suite.Cases)*2)
	for _, arm := range generatorArms() {
		folder := output.child(arm.ID)
		env, err := r.arm(folder, arm, ex)
		if err != nil {
			armReports = append(armReports, evRecord("arm evidence error", arm.ID, "unavailable-or-invalid", err.Error()))
		} else {
			armReports = append(armReports, evRecord("arm evidence collector provider", arm.ID, "verified", env.collector, env.providerRaw))
		}
		for i, item := range r.suite.Cases {
			for j, encoding := range []string{"identity", "gzip"} {
				if err := r.ctx.Err(); err != nil {
					return nil, err
				}
				cell := generatorCell{arm: arm, item: item, encoding: encoding, status: "unknown", issues: append([]string{}, global...), p99: math.NaN(), fields: newGraphState()}
				if err = cell.verify(r, folder.child("units/"+item.ID+"-"+encoding), proof, env); err != nil {
					cell.issues = append(cell.issues, err.Error())
				}
				h, _ := readGraphState(evRecord("arm block cpus caseId encoding status issues performanceAccepted", arm.ID, arm.Block, arm.CPUs, item.ID, encoding, cell.status, cell.issues, false))
				h.assign(cell.fields)
				cells = append(cells, h.wire())
				groups[2*i+j] = append(groups[2*i+j], cell)
			}
		}
	}
	comparisons := []json.RawMessage{}
	engineering := len(global) == 0 && evAt(r.plan, "request.purpose") == "engineering-calibration" && evAt(r.plan, "request.timing.warmupMs") == 30000.0 && evAt(r.plan, "request.timing.durationMs") == 60000.0 && result["state"] == "completed" && len(asList(result["completedUnits"])) == 88 && asList(cleanup["errors"]) != nil && len(asList(cleanup["errors"])) == 0 && asList(cleanup["remainingOwned"]) != nil && len(asList(cleanup["remainingOwned"])) == 0
	for _, group := range groups {
		comparison, ok := generatorComparisons(group)
		comparisons = append(comparisons, comparison)
		engineering = engineering && ok
	}
	report := evRecord("schemaVersion kind environmentKind planSha256 deliveryLockSha256 plannedUnits executionState cells globalIssues comparisons armReports cleanup driverHeadroomEngineeringAccepted performanceAccepted statisticalCertificationAccepted serverCapacityAccepted scope",
		1, generatorKind+"-report", generatorKind, r.planSHA, evidenceSHA(delivery), 88, result["state"], cells, global, comparisons, armReports, json.RawMessage(cleanupRaw), engineering, false, false, false, "Generator at 80rps/IF64, exact Go binary, CPU4/6 memory3GiB GMP4, fixed responses only. Real HugeGraph requires its own per-point checks; no graph performance claim.")
	report = runtimeWireValue(report)
	if len(report) > 2<<20 {
		return nil, generatorFailure("report size")
	}
	if err = r.ctx.Err(); err != nil {
		return nil, err
	}
	if err = os.Mkdir(out, 0700); err != nil {
		return nil, err
	}
	if _, err = publishHTTPReceipt(r.ctx, filepath.Join(out, "report.json"), report); err != nil {
		return nil, err
	}
	var html bytes.Buffer
	if err = generatorTemplate.Execute(&html, string(bytes.ReplaceAll(report, []byte("<"), []byte(`\u003c`)))); err != nil {
		return nil, err
	}
	if err = publishWorkflowBytes(r.ctx, filepath.Join(out, "report.html"), html.Bytes()); err != nil {
		return nil, err
	}
	return report, nil
}
