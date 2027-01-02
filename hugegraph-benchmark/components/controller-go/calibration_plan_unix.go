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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type calibrationExperiment struct {
	ID                    string `json:"id"`
	Directory             string `json:"directory"`
	PlanDigest            string `json:"planDigest"`
	ContentDigest         string `json:"contentDigest"`
	ReportMaxMilliseconds int64  `json:"reportMaxMilliseconds"`
}

type calibrationPlan struct {
	*calibrationSpec
	root, dist, planDigest, contentDigest string
	experiments                           []calibrationExperiment
	plan                                  json.RawMessage
}

func studyFailure(err error, fallback string) *studyProblem {
	issue := &studyProblem{}
	if errors.As(err, &issue) {
		return issue
	}
	var file *os.PathError
	if errors.As(err, &file) {
		f := artifactIO(file.Op, file.Path, file.Err)
		return &studyProblem{f.Code, loaderFileDiagnostic(f)}
	}
	return &studyProblem{fallback, err.Error()}
}

func calibrationOutcome(data json.RawMessage, err error) (json.RawMessage, error) {
	if err == nil {
		return data, nil
	}
	issue := studyFailure(err, "CALIBRATION_IO_OR_INPUT")
	// The public receipt carries Error.message, not String(error).
	wire := orderedObjectJSON(evidenceObject{"code": issue.code, "message": strings.TrimPrefix(issue.message, "Error: "), "retryable": false, "nextAction": "Inspect retained inputs; use a new output directory"}, "code message retryable nextAction")
	return calibrationExecutionReply(nil, orderedObjectJSON(evidenceObject{"ok": false, "error": wire}, "ok error"), 6)
}

func (r httpComponentRequest) nativeCalibrationPlan(parent context.Context, dist string) (json.RawMessage, error) {
	ctx, stop := context.WithTimeout(parent, time.Duration(r.TimeoutMs)*time.Millisecond)
	defer stop()
	var p *calibrationPlan
	var err error
	if r.Study.Action == "verify" {
		p, err = verifyCalibration(ctx, dist, r.Args[2])
	} else {
		p, err = freezeCalibration(ctx, dist, r.Args[2], r.Args[4], r.Args[6])
	}
	if err != nil {
		return calibrationOutcome(nil, err)
	}
	return orderedObjectJSON(evidenceObject{"directory": p.root, "planDigest": p.planDigest, "contentDigest": p.contentDigest, "experiments": p.experiments, "executed": false, "qualificationAccepted": false, "performanceAccepted": false}, "directory planDigest contentDigest experiments executed qualificationAccepted performanceAccepted"), nil
}

// Source identities belong to the versioned, portable study contract. These
// files are read as data, just like the underlying comparison-plan sources.
func studySources(ctx context.Context, dist, kind string, names ...string) (json.RawMessage, error) {
	files := make([]presetFile, 0, len(names))
	for _, name := range names {
		raw, err := calibrationRead(ctx, filepath.Join(filepath.Dir(dist), name), 1<<20)
		if err != nil {
			return nil, err
		}
		files = append(files, lockedFile(name, raw))
	}
	return orderedObjectJSON(evidenceObject{"schemaVersion": 1, "kind": kind, "files": files}, "schemaVersion kind files"), nil
}
func calibrationImplementation(ctx context.Context, dist string) (json.RawMessage, error) {
	return studySources(ctx, dist, "http-calibration-implementation", "components/http/calibration-plan.mjs", "components/http/calibration-evidence.mjs", "components/http/calibration-workflow.py")
}

func calibrationRequest(raw json.RawMessage, experiment evidenceObject, base string) (json.RawMessage, error) {
	state, err := readGraphState(raw)
	if err != nil {
		return nil, calibrationIssue("CHILD_REQUEST_DRIFT")
	}
	if experiment != nil {
		state.set("id", experiment["id"])
		state.set("orderSeed", experiment["orderSeed"])
		analysis, err := readGraphState(state.get("analysis"))
		if err != nil {
			return nil, err
		}
		analysis.set("resampleSeed", experiment["resampleSeed"])
		state.set("analysis", analysis.wire())
	}
	shared, err := readGraphState(state.get("sharedEvidence"))
	if err != nil {
		return nil, calibrationIssue("CHILD_REQUEST_DRIFT")
	}
	for _, role := range sharedRoles {
		ref, err := readGraphState(shared.get(role))
		if err != nil {
			return nil, calibrationIssue("CHILD_REQUEST_DRIFT")
		}
		path := "inputs/" + role + ".json"
		if base != "" {
			path = resolveStudyFile(base, reportInputString(ref.get("path")))
		}
		ref.set("path", path)
		shared.set(role, ref.wire())
	}
	state.set("sharedEvidence", shared.wire())
	return state.wire(), nil
}

func calibrationChildBudget(ctx context.Context, dir string) (int64, error) {
	var p struct {
		Budgets        struct{ ArmCount, SealAndAnalyzeMs int64 }
		AnalysisPolicy struct{ MaxMilliseconds int64 }
	}
	raw, err := calibrationJSON(ctx, filepath.Join(dir, "plan.json"), 8<<20)
	if err != nil {
		return 0, err
	}
	if err = json.Unmarshal(raw, &p); err != nil {
		return 0, err
	}
	settings, err := calibrationJSON(ctx, filepath.Join(dir, "inputs/settings.json"), 8<<20)
	if err != nil {
		return 0, err
	}
	var config evidenceObject
	_ = json.Unmarshal(settings, &config)
	var parsing int64
	if value, ok := config["jvmObservation"]; ok {
		parser := evidenceChild(asObject(value), "parser")
		if !withinInt(parser["timeoutMs"], 100, 300000) {
			return 0, calibrationIssue("JVM_REPLAY_BUDGET")
		}
		parsing = p.Budgets.ArmCount * (int64(evidenceNumber(parser, "timeoutMs")) + 5000)
	}
	return max(60000, p.Budgets.SealAndAnalyzeMs, parsing+p.AnalysisPolicy.MaxMilliseconds+60000), nil
}
func (p *calibrationPlan) child(ctx context.Context, e evidenceObject, base, httpRoot string, freeze bool) (calibrationExperiment, error) {
	id := asText(e["id"])
	c := calibrationExperiment{ID: id, Directory: "experiments/" + id}
	dir := filepath.Join(p.root, c.Directory)
	file := filepath.Join(p.root, "requests", id+".json")
	request, err := calibrationRequest(p.wire["comparison"], e, base)
	if err != nil {
		return c, err
	}
	var summary json.RawMessage
	if freeze {
		if err = savePresetJSON(file, request); err != nil {
			return c, err
		}
		summary, err = freezeComparison(ctx, p.dist, file, httpRoot, dir)
		if err != nil {
			return c, err
		}
	} else {
		summary, err = verifyComparison(ctx, p.dist, dir)
		if err != nil {
			return c, err
		}
		child, err := calibrationJSON(ctx, filepath.Join(dir, "request.json"), 8<<20)
		if err != nil {
			return c, err
		}
		if !evidenceEqual(child, request) {
			return c, calibrationIssue("CHILD_SETTINGS_DRIFT")
		}
		original, err := calibrationJSON(ctx, file, 8<<20)
		if err != nil {
			return c, err
		}
		normalized, err := calibrationRequest(original, nil, "")
		if err != nil || !evidenceEqual(normalized, child) {
			return c, calibrationIssue("CHILD_REQUEST_DRIFT")
		}
	}
	var digests struct{ PlanDigest, ContentDigest string }
	if err = json.Unmarshal(summary, &digests); err != nil {
		return c, err
	}
	c.PlanDigest, c.ContentDigest = digests.PlanDigest, digests.ContentDigest
	c.ReportMaxMilliseconds, err = calibrationChildBudget(ctx, dir)
	return c, err
}

func (p *calibrationPlan) compile(ctx context.Context, base, httpRoot string, freeze bool) error {
	required := int64(60000)
	for _, e := range p.studies {
		c, err := p.child(ctx, e, base, httpRoot, freeze)
		if err != nil {
			return err
		}
		p.experiments = append(p.experiments, c)
		required += c.ReportMaxMilliseconds
		if freeze {
			if _, _, err = calibrationInventory(ctx, p.root, p.cap(), ""); err != nil {
				return err
			}
		}
	}
	if required > int64(evidenceNumber(p.budgets, "maxReportMilliseconds")) {
		return calibrationIssue("REPORT_REPLAY_TIME_RESERVE")
	}
	doc := newGraphState()
	doc.set("schemaVersion", p.wire["schemaVersion"])
	doc.set("kind", "http-calibration-plan")
	p.wire.copyTo(doc, "id purpose scenario")
	doc.set("inputSha256", p.sourceSHA)
	doc.set("mode", p.wire.child("comparison").child("modes")["A"])
	doc.set("assessment", p.wire["assessment"])
	if p.v2 {
		doc.set("acceptancePolicy", p.wire["acceptancePolicy"])
		doc.set("engineeringRequirements", evidenceObject{"repeatabilityAaMinimumExperiments": 2})
	}
	doc.set("budgets", p.wire["budgets"])
	doc.set("experiments", p.experiments)
	doc.set("nullHypothesis", "same-build-mode-workload-and-runtime-settings; fresh-JVM-per-arm")
	doc.set("statisticalUnit", "independent-physical-run-pairs-within-predeclared-experiments")
	doc.set("familyFalsePositiveDefinition", "any-qualified-metric-above-or-below-both-predeclared-practical-budgets")
	doc.set("qualificationAccepted", false)
	doc.set("performanceAccepted", false)
	doc.set("executed", false)
	var err error
	p.planDigest, err = comparisonDigest(doc.wire())
	if err != nil {
		return err
	}
	doc.set("planDigest", p.planDigest)
	p.plan = doc.wire()
	return nil
}
func (p *calibrationPlan) cap() int64 { return int64(evidenceNumber(p.budgets, "maxPlanBytes")) }

func noStudyOverlap(a, b string) bool {
	return a != b && !strings.HasPrefix(a, b+"/") && !strings.HasPrefix(b, a+"/")
}

func studyOutput(out string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(out))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(out)), nil
}

func inventoryDigest(files []presetFile) (string, error) {
	raw, err := jsJSON(files)
	if err != nil {
		return "", err
	}
	return comparisonDigest(raw)
}

func freezeCalibration(ctx context.Context, dist, input, httpRoot, out string) (*calibrationPlan, error) {
	raw, err := calibrationRead(ctx, input, 8<<20)
	if err != nil {
		return nil, err
	}
	spec, err := readCalibrationSpec(raw)
	if err != nil {
		return nil, err
	}
	root, err := studyOutput(out)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(httpRoot)
	if err != nil {
		return nil, err
	}
	if !noStudyOverlap(root, resolved) {
		return nil, calibrationIssue("OUTPUT_OVERLAPS_HTTP_PLAN")
	}
	p := &calibrationPlan{calibrationSpec: spec, dist: dist, root: root}
	if err = os.Mkdir(root, 0700); err != nil {
		return nil, err
	}
	if err = publishWorkflowBytes(ctx, filepath.Join(root, "request.json"), raw); err != nil {
		return nil, err
	}
	for _, name := range []string{"requests", "experiments"} {
		if err = os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			return nil, err
		}
	}
	if err = p.compile(ctx, filepath.Dir(input), httpRoot, true); err != nil {
		return nil, err
	}
	if err = savePresetJSON(filepath.Join(root, "plan.json"), p.plan); err != nil {
		return nil, err
	}
	impl, err := calibrationImplementation(ctx, dist)
	if err != nil {
		return nil, err
	}
	if err = savePresetJSON(filepath.Join(root, "implementation.json"), impl); err != nil {
		return nil, err
	}
	files, total, err := calibrationInventory(ctx, root, p.cap(), "")
	if err != nil {
		return nil, err
	}
	p.contentDigest, err = inventoryDigest(files)
	if err != nil {
		return nil, err
	}
	lock := orderedObjectJSON(evidenceObject{"schemaVersion": 1, "kind": "http-calibration-plan-lock", "planDigest": p.planDigest, "files": files, "contentDigest": p.contentDigest}, "schemaVersion kind planDigest files contentDigest")
	encoded, err := prettyHTTPDocument(lock)
	if err != nil {
		return nil, err
	}
	if total+int64(len(encoded)) > p.cap() {
		return nil, calibrationIssue("BYTE_BUDGET")
	}
	if err = publishWorkflowBytes(ctx, filepath.Join(root, "plan.lock.json"), encoded); err != nil {
		return nil, err
	}
	return p, nil
}

func verifyCalibration(ctx context.Context, dist, root string) (*calibrationPlan, error) {
	raw, err := calibrationRead(ctx, filepath.Join(root, "request.json"), 8<<20)
	if err != nil {
		return nil, err
	}
	spec, err := readCalibrationSpec(raw)
	if err != nil {
		return nil, err
	}
	p := &calibrationPlan{calibrationSpec: spec, dist: dist, root: root}
	plan, err := calibrationJSON(ctx, filepath.Join(root, "plan.json"), 8<<20)
	if err != nil {
		return nil, err
	}
	lock, err := calibrationJSON(ctx, filepath.Join(root, "plan.lock.json"), 32<<20)
	if err != nil {
		return nil, err
	}
	var meta struct{ PlanDigest string }
	var l struct {
		SchemaVersion                   int
		Kind, PlanDigest, ContentDigest string
		Files                           json.RawMessage
	}
	if json.Unmarshal(plan, &meta) != nil || json.Unmarshal(lock, &l) != nil || l.SchemaVersion != 1 || l.Kind != "http-calibration-plan-lock" || l.PlanDigest != meta.PlanDigest || len(l.Files) == 0 || l.Files[0] != '[' {
		return nil, calibrationIssue("PLAN_LOCK")
	}
	files, _, err := calibrationInventory(ctx, root, p.cap(), "plan.lock.json")
	if err != nil {
		return nil, err
	}
	rows, err := jsJSON(files)
	if err != nil {
		return nil, err
	}
	p.contentDigest, err = comparisonDigest(rows)
	if err != nil || p.contentDigest != l.ContentDigest || !evidenceEqual(rows, l.Files) {
		return nil, calibrationIssue("CONTENT_CHANGED")
	}
	impl, err := calibrationImplementation(ctx, dist)
	if err != nil {
		return nil, err
	}
	saved, err := calibrationJSON(ctx, filepath.Join(root, "implementation.json"), 8<<20)
	if err != nil {
		return nil, err
	}
	if !evidenceEqual(saved, impl) {
		return nil, calibrationIssue("IMPLEMENTATION_CHANGED")
	}
	if err = p.compile(ctx, "", "", false); err != nil {
		return nil, err
	}
	if !evidenceEqual(plan, p.plan) || p.planDigest != l.PlanDigest {
		return nil, calibrationIssue("DERIVED_PLAN_CHANGED")
	}
	return p, nil
}
