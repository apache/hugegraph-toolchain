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
	"unicode/utf8"
)

const generatorKind = "http-generator-calibration"

type generatorInventories struct{ SourceInventory, AssetsInventory json.RawMessage }

func prepareGeneratorAssets(ctx context.Context, dist, dir string, suite *httpSuite) (generatorInventories, error) {
	var result generatorInventories
	assets := filepath.Join(dir, "assets")
	if _, err := httpCalibrationRoutes(ctx, suite, assets, ""); err != nil {
		return result, err
	}
	if _, err := readGeneratorAssets(evidenceRoot{ctx, assets}, suite); err != nil {
		return result, err
	}
	source, err := generatorInventory(ctx, filepath.Dir(dist), generatorPrefixes)
	if err != nil {
		return result, err
	}
	generated, err := generatorInventory(ctx, dir, []string{"assets"})
	if err != nil {
		return result, err
	}
	result.SourceInventory, err = jsJSON(source)
	if err == nil {
		result.AssetsInventory, err = jsJSON(generated)
	}
	return result, err
}

type generatorReview struct {
	evidenceRoot
	dist, planSHA string
	plan          evidenceObject
	controllers   map[string]presetFile
	assets        *generatorAssets
	suite         *httpSuite
}

func (r *generatorReview) sourceSHA(name string) string {
	return asText(evFind(r.plan["sourceInventory"], "path", "components/http/"+name)["sha256"])
}

// The first development-only packet predates executable and wire receipts.
// It cannot pass engineering gates. Never infer this older contract from
// missing fields in a new plan. The frozen method is itself verified on load.
func (r *generatorReview) legacyDevelopment() bool {
	return evAt(r.plan, "request.purpose") == "development-verification" && r.sourceSHA("generator-evidence.mjs") == "b0a786458bc15d9668c1c3be3a126921165191c1d46955020faf8d0eea09756e"
}
func (r *generatorReview) runtimeSHA(name string) string {
	return asText(evFind(r.plan["runtimeFiles"], "role", name)["sha256"])
}

// These two public inputs preserve the path and syntax diagnostics of the
// original plan reader. Read the same bounded, no-follow bytes exactly once.
func (r *generatorReview) planDocument(name string) (evidenceObject, []byte, error) {
	raw, err := r.bytes(name, 8<<20)
	if err != nil {
		var file *os.PathError
		if errors.As(err, &file) && (errors.Is(err, os.ErrNotExist) || filesystemCode(file.Err) == "ENOTDIR") {
			return nil, nil, errors.New(loaderFileDiagnostic(artifactIO("stat", file.Path, file.Err)))
		}
		return nil, nil, err
	}
	obj := evDecode(raw)
	if obj == nil || !utf8.Valid(raw) {
		if msg := jsonDiagnostic(raw); msg != "" {
			return nil, nil, errors.New("SyntaxError: " + msg)
		}
		return nil, nil, generatorFailure("plan lock/identity")
	}
	return obj, raw, nil
}

func (r *generatorReview) load(contracts map[string]json.RawMessage, sources bool) error {
	plan, raw, err := r.planDocument("plan.json")
	if err != nil {
		return err
	}
	lock, _, err := r.planDocument("plan.lock.json")
	if err != nil {
		return err
	}
	r.plan, r.planSHA = plan, evidenceSHA(raw)
	if !evidenceFields(plan, evidenceObject{"schemaVersion": 1.0, "kind": generatorKind + "-plan", "environmentKind": generatorKind, "performanceAccepted": false}) || lock["planSha256"] != r.planSHA {
		return generatorFailure("plan lock/identity")
	}
	wire := evView(raw)
	if _, err = normalizeConfig(contracts, "http-generator-calibration-request", wire["request"]); err != nil {
		return generatorFailure("request")
	}
	suite, err := configSuite(r.dist)
	if err != nil {
		return err
	}
	r.suite = suite
	if !evSame(plan["cases"], suite.Cases) || len(suite.Cases) != 11 {
		return generatorFailure("full exact eleven cases")
	}
	if !evSame(plan["encodings"], []string{"identity", "gzip"}) {
		return generatorFailure("both encodings")
	}
	if !evSame(plan["arms"], generatorArms()) {
		return generatorFailure("balanced fixed resources")
	}
	if plan["ratePerSecond"] != 80.0 || plan["maxInFlight"] != 64.0 {
		return generatorFailure("fixed offered load")
	}
	if !evSame(plan["provider"], evidenceObject{"cpus": 1, "memoryBytes": 512 << 20}) {
		return generatorFailure("provider resources")
	}
	r.assets, err = readGeneratorAssets(r.child("assets"), suite)
	if err != nil {
		return err
	}
	if err = checkGeneratorInventory(r.ctx, r.root, wire["assetsInventory"], false, false); err != nil {
		return err
	}
	root := filepath.Dir(r.dist)
	if sources {
		if err = checkGeneratorInventory(r.ctx, root, wire["sourceInventory"], false, true); err != nil {
			return err
		}
	} else {
		for _, name := range []string{"generator-evidence.mjs", "generator-assets.mjs", "analyzer.mjs", "resource-evidence.mjs", "phase-windows.mjs", "go-clock-evidence.mjs", "go-engine.mjs", "common.mjs"} {
			data, err := studyRead(r.ctx, filepath.Join(root, "components", "http", name), 8<<20)
			if err != nil || evidenceSHA(data) != r.sourceSHA(name) {
				return generatorFailure("frozen reader method identity")
			}
		}
	}
	r.controllers = map[string]presetFile{}
	for _, entry := range asList(plan["sourceInventory"]) {
		name := evText(entry, "path")
		if !nativeStudyBinary.MatchString(name) {
			continue
		}
		if _, ok := r.controllers[name]; ok || !evInt(evAt(entry, "bytes"), 1) || !evSHA(evAt(entry, "sha256")) {
			return generatorFailure("controller inventory")
		}
		r.controllers[name] = presetFile{name, int(evNumber(entry, "bytes")), evText(entry, "sha256")}
	}
	duration := int64(evNumber(plan, "request.timing.durationMs"))
	warmup := int64(evNumber(plan, "request.timing.warmupMs"))
	if plan["fixedWindowMs"] != float64(88*(duration+warmup)) || plan["plannedMeasurementArrivals"] != float64(88*((duration*80+999)/1000)) {
		return generatorFailure("workload denominator")
	}
	return nil
}

func (c generatorCall) verifyOrReport(ctx context.Context, dist, dir string, contracts map[string]json.RawMessage) (json.RawMessage, error) {
	r := generatorReview{evidenceRoot: evidenceRoot{ctx, dir}, dist: dist}
	if err := r.load(contracts, c.Action == "verify"); err != nil {
		return nil, err
	}
	if c.Action == "verify" {
		return evRecord("verified executed performanceAccepted plannedUnits", true, false, false, 88), nil
	}
	return r.report(c.Out)
}
