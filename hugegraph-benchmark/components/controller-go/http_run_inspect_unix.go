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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type httpInspection struct {
	Preview    httpPreview     `json:"preview"`
	Input      json.RawMessage `json:"input,omitempty"`
	ProfileSHA string          `json:"profileSha256"`
}

func httpRunBudget(v any) *int64 {
	if v == nil {
		return nil
	}
	n, ok := optionNumber(v)
	ms := int64(-1)
	if ok && withinInt(n, 0, maxJSSafeInteger) {
		ms = int64(n)
	}
	return &ms
}

func prepareHTTPInspection(req httpRunRequest, dist string, contracts map[string]json.RawMessage) (httpInspection, error) {
	var result httpInspection
	path, err := configAbs(req.File)
	if err != nil {
		return result, errProtocolCompatibility
	}
	info, err := os.Stat(path)
	if err != nil {
		f := artifactIO("stat", path, err)
		if f.Code == "UNKNOWN" {
			return result, errProtocolCompatibility
		}
		return result, &configProblem{Code: "INTERNAL_ERROR", Message: loaderFileDiagnostic(f), ExitCode: 6}
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return result, invalidConfig("HTTP_RUN_PROFILE_FILE", "Use a regular profile file no larger than 4 MiB")
	}
	source, err := configFile(path, 4<<20)
	if err != nil {
		return result, err
	}
	input, err := inspectConfigBytes(dist, contracts, source, false, path)
	if err != nil {
		return result, err
	}
	p := input.config
	engine := "node-http-v1"
	if p.SchemaVersion == 2 {
		engine = "go-http-v1"
		var e struct{ HostIdentityGate bool }
		if json.Unmarshal(p.Executor, &e) != nil {
			return result, errProtocolCompatibility
		}
		if e.HostIdentityGate {
			return result, invalidConfig("HTTP_RUN_HOST_OBSERVER_REQUIRED", "This profile enables host identity handshakes; use its controlled comparison task with the host observer. No settings were changed.")
		}
	}
	cost := p.cost()
	mode, ok := req.Options["budgetMode"].(string)
	if !ok {
		mode = "total"
	}
	cost.BudgetMode, cost.Run, cost.BudgetMs = mode, true, httpRunBudget(req.Options["budgetMs"])
	t, problem := cost.checkedTiming()
	if problem != "" {
		return result, invalidConfig("HTTP_RUN_BUDGET", problem)
	}
	out, okOut := req.Options["out"].(string)
	root, okRoot := req.Options["root"].(string)
	if !okOut || !okRoot {
		return result, errProtocolCompatibility
	}
	out, err = configAbs(out)
	if err != nil {
		return result, errProtocolCompatibility
	}
	root, err = configAbs(root)
	if err != nil {
		return result, errProtocolCompatibility
	}
	result.Preview = httpPreview{Directory: out, Root: root, ProfileFile: path, Engine: engine, Units: t.Units, FixedWindowMs: t.FixedWindowMs, MaxExecutionMs: t.BudgetMs, BudgetMode: mode, CleanupReserveMs: t.CleanupReserveMs,
		Scope:           "Descriptive HTTP run against the configured endpoint; deployment provenance and performance qualification are separate.",
		BudgetSemantics: "One execution deadline covers probes, warmup, measurement, drain, report and reserved termination. Offline input preparation and task submission have separate bounds. No windows or questions are shortened."}
	// Bind the durable intent to precisely the bytes we normalized. The caller
	// rechecks the source pathname after freezing and before task submission.
	result.ProfileSHA = fmt.Sprintf("%x", sha256.Sum256(source))
	if req.Options["dryRun"] != true {
		result.Input, err = jsJSON(input)
	}
	return result, err
}

func inspectHTTPRun(ctx context.Context, req httpRunRequest, dist string, contracts map[string]json.RawMessage) (httpInspection, error) {
	if key, provided := req.Options["requestId"]; provided {
		text, _ := key.(string)
		if _, ok := taskIDForKey(text); !ok {
			return httpInspection{}, invalidConfig("INVALID_REQUEST_ID", "request-id must be 1..128 visible ASCII characters")
		}
	}
	result, err := prepareHTTPInspection(req, dist, contracts)
	if err == nil {
		return result, nil
	}
	var fault *configProblem
	if errors.As(err, &fault) {
		return result, fault
	}
	original, err := httpRunComponent(ctx, dist, "--inspect", req)
	if err != nil {
		return result, err
	}
	if json.Unmarshal(original["preview"], &result.Preview) != nil || json.Unmarshal(original["profileSha256"], &result.ProfileSHA) != nil ||
		!digestPattern.MatchString(result.ProfileSHA) || !filepath.IsAbs(result.Preview.Directory) || !filepath.IsAbs(result.Preview.Root) || !filepath.IsAbs(result.Preview.ProfileFile) || result.Preview.MaxExecutionMs <= result.Preview.CleanupReserveMs {
		return result, errors.New("Invalid HTTP profile inspection")
	}
	result.Input = original["input"]
	return result, nil
}
