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
	"os"
	"path/filepath"
	"runtime"
)

// Preserve the historical protocol references and bind the actual analyzer
// executable independently. A reference file is never run for this report.
var studyProtocolSources = []string{
	"components/http/paired-evidence.mjs",
	"components/http/resource-evidence.mjs",
	"components/http/collector-clock-evidence.mjs",
	"components/http/jvm-evidence.mjs",
	"components/http/jvm-observation.py",
	"components/http/jvm-clock-capture.py",
	"components/http/paired-report.mjs",
	"components/http/analyzer.mjs",
	"components/http/comparison-plan.mjs",
	"components/http/dependency-lock.mjs",
	"components/http/common.mjs",
	"components/http/suite-evidence.mjs",
	"components/http/probe.mjs",
	"components/http/runner.mjs",
	"components/http/trace-writer.mjs",
	"components/http/direct-phase-clock.mjs",
	"components/http/runner-sanity.mjs",
	"components/http/phase-clock-reference.py",
	"components/http/clock-correlation.mjs",
	"components/http/workflow.mjs",
	"components/paired/core.mjs",
	"src/http-contracts.ts",
	"dist/http-contracts.js",
	"package.json",
	"release/dependency-lock.json",
}
var studyGoSources = []string{
	"components/http/go-engine.mjs",
	"components/http/go-clock-evidence.mjs",
	"components/http/go-clock-probe.py",
	"components/http/go-process-observer.py",
	"components/http/go-comparison-runtime.py",
	"release/http-go-toolchain.json",
}

func nativeStudyImplementation(ctx context.Context, dist string, names []string, scope string) (json.RawMessage, error) {
	files := []presetFile{}
	for _, name := range names {
		data, err := studyRead(ctx, filepath.Join(filepath.Dir(dist), name), 8<<20)
		if err != nil {
			return nil, err
		}
		files = append(files, lockedFile(name, data))
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	hash, size, err := fileDigestContext(ctx, exe)
	if err != nil {
		return nil, err
	}
	controller := evRecord("runtime bytes sha256", runtime.Version(), size, hash)
	return evRecord("files dependencyBoundary componentSha256 controller effects", files, scope, hash, controller, []string{"read-local-evidence", "create-new-output-directory"}), nil
}

func (s *comparisonResult) publish(ctx context.Context, dist, out string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.Mkdir(out, 0700); err != nil {
		return nil, err
	}
	files := []presetFile{}
	total := 0
	put := func(name string, data []byte) error {
		total += len(data)
		if (name != "report.html" && len(data) > 32<<20) || total > 63<<20 {
			return evIssue("ADAPTER_OUTPUT_BUDGET")
		}
		if err := publishWorkflowBytes(ctx, filepath.Join(out, name), data); err != nil {
			return err
		}
		files = append(files, lockedFile(name, data))
		return nil
	}
	for _, item := range []struct {
		name string
		raw  json.RawMessage
	}{{"observations.json", s.Normalized}, {"verification.json", s.Verification}, {"analysis.json", s.Analysis}} {
		data, err := prettyHTTPDocument(item.raw)
		if err != nil {
			return nil, err
		}
		if err = put(item.name, data); err != nil {
			return nil, err
		}
	}
	page, err := s.html()
	if err != nil {
		return nil, err
	}
	if err = put("report.html", page); err != nil {
		return nil, err
	}
	refs := studyProtocolSources
	if s.goEngine {
		refs = append(refs, studyGoSources...)
	}
	impl, err := nativeStudyImplementation(ctx, dist, refs, "Go analyzer and local evidence contracts are content-bound; package lock is declarative, not installed-package attestation")
	if err != nil {
		return nil, err
	}
	raw, err := prettyHTTPDocument(impl)
	if err != nil {
		return nil, err
	}
	if err = put("implementation.json", raw); err != nil {
		return nil, err
	}
	kind := "http-paired-adapter-output-lock"
	if s.single {
		kind = "http-observation-adapter-output-lock"
	}
	lock := evRecord("schemaVersion kind files", 1, kind, files)
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = savePresetJSON(filepath.Join(out, "evidence.lock.json"), lock); err != nil {
		return nil, err
	}
	return evRecord("directory valid statisticsEligible armCount performanceAccepted", out, s.valid, s.eligible, s.count, false), nil
}

func (r comparisonRequest) report(ctx context.Context, dist string) (json.RawMessage, error) {
	args := map[string]string{}
	if len(r.Args) != 6 {
		return pairedEvidenceOutcome(nil, &studyProblem{"ADAPTER_ARGUMENTS", "Run --help"})
	}
	for i := 0; i < len(r.Args); i += 2 {
		key := r.Args[i]
		if (key != "--plan" && key != "--execution" && key != "--out") || args[key] != "" {
			return pairedEvidenceOutcome(nil, &studyProblem{"ADAPTER_ARGUMENTS", "Unknown or repeated option; run --help"})
		}
		path, err := configAbs(r.Args[i+1])
		if err != nil {
			return pairedEvidenceOutcome(nil, err)
		}
		args[key] = path
	}
	result, err := normalizeStudy(ctx, dist, args["--plan"], args["--execution"], false)
	if err != nil {
		return pairedEvidenceOutcome(nil, err)
	}
	return pairedEvidenceOutcome(result.publish(ctx, dist, args["--out"]))
}
