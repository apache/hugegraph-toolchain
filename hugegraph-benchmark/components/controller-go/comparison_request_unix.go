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
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

var comparisonID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var sharedRoles = []string{"build", "environment", "settings"}
var armPhases = []string{"prepareMs", "startMs", "modeProbeMs", "settleMs", "stopMs", "sealAndAnalyzeMs"}

type studyProblem struct{ code, message string }

func (e *studyProblem) Error() string            { return e.message }
func comparisonIssue(code, message string) error { return &studyProblem{"COMPARISON_" + code, message} }

func comparisonFields(v evidenceObject, names, label string) error {
	if _, ok := loaderFields(v, names, ""); !ok {
		return comparisonIssue("SCHEMA", label+" fields differ from the versioned contract")
	}
	return nil
}

func comparisonInt(v any, low, high float64, label string) error {
	if !withinInt(v, low, high) {
		return comparisonIssue("BUDGET", "Invalid "+label)
	}
	return nil
}

// The wire order of the request and of the analysis and budgets subobjects is
// retained in the published plan. Identity hashing uses canonical order.
type comparisonSpec struct {
	hashError                                    error
	raw                                          *graphState
	obj, modes, analysis, budgets, shared, roles evidenceObject
	version                                      int
	single                                       bool
	arms, blocks                                 []string
	quantile                                     string
}

func comparisonJSON(raw []byte, label string) (json.RawMessage, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if utf8.Valid(raw) && json.Valid(raw) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if wire, err := orderedReplayValue(dec, raw, 0, false); err == nil {
			return wire, nil
		}
	}
	return nil, comparisonIssue("JSON", "Invalid UTF-8 JSON in "+label)
}

func readComparisonSpec(data []byte) (*comparisonSpec, error) {
	wire, err := comparisonJSON(data, "request")
	if err != nil {
		return nil, err
	}
	var r evidenceObject
	_ = json.Unmarshal(wire, &r)
	v2, v3 := r["schemaVersion"] == 2.0, r["schemaVersion"] == 3.0
	single := v3 && r["comparison"] == "single-observation"
	keys := "schemaVersion kind id purpose comparison modes blockIds sharedEvidence analysis budgets"
	if !single {
		keys += " orderSeed"
	}
	if v2 || v3 && !single {
		keys += " metricRoles"
	}
	if err = comparisonFields(r, keys, "request"); err != nil {
		return nil, err
	}
	if (!v2 && !v3 && r["schemaVersion"] != 1.0) || r["kind"] != "http-comparison-request" || !matchesString(comparisonID, r["id"]) {
		return nil, comparisonIssue("SCHEMA", "Unsupported comparison request identity")
	}
	raw, err := readGraphState(wire)
	if err != nil {
		return nil, err
	}
	s := &comparisonSpec{raw: raw, obj: r, version: int(evidenceNumber(r, "schemaVersion")), single: single, modes: evidenceChild(r, "modes"), analysis: evidenceChild(r, "analysis"), budgets: evidenceChild(r, "budgets"), shared: evidenceChild(r, "sharedEvidence"), roles: evidenceChild(r, "metricRoles"), arms: []string{"A", "B"}}
	if v2 || v3 && !single {
		if err = comparisonFields(s.roles, "latency goodput", "metricRoles"); err != nil {
			return nil, err
		}
		if s.roles["latency"] != "inference" || s.roles["goodput"] != "quality" && !(v3 && s.roles["goodput"] == "inference") {
			return nil, comparisonIssue("METRIC_ROLES", "Version 2 requires latency=inference and goodput=quality")
		}
	}
	if r["purpose"] != "functional" && r["purpose"] != "calibration" {
		return nil, comparisonIssue("CALIBRATION", "Only functional/calibration plans are supported; formal acceptance is unavailable")
	}
	if single {
		s.arms = []string{"O"}
	}
	if err = comparisonFields(s.modes, strings.Join(s.arms, " "), "modes"); err != nil {
		return nil, err
	}
	for _, mode := range s.modes {
		if mode != "forward" && mode != "embedded" {
			return nil, comparisonIssue("MODE", "Modes must be forward or embedded")
		}
	}
	if !single && !(r["comparison"] == "aa" && s.modes["A"] == s.modes["B"]) && !(r["comparison"] == "forward-embedded" && s.modes["A"] == "forward" && s.modes["B"] == "embedded") {
		return nil, comparisonIssue("MODE", "A/A requires equal modes; forward-embedded requires A=forward and B=embedded")
	}
	blocks := asList(r["blockIds"])
	if blocks == nil {
		return nil, comparisonIssue("SCHEMA", "blockIds must be explicit")
	}
	if single && len(blocks) != 1 || !single && (len(blocks) < 2 || len(blocks) > 1000) {
		return nil, comparisonIssue("BUDGET", "Invalid block count")
	}
	seen := map[string]bool{}
	for _, value := range blocks {
		id := asText(value)
		if !single && len(blocks)%2 != 0 || !comparisonID.MatchString(id) || seen[id] {
			return nil, comparisonIssue("BLOCKS", "Use unique explicit block IDs and an even count for exact AB/BA balance")
		}
		seen[id] = true
		s.blocks = append(s.blocks, id)
	}
	if !single && !validPairedText(r["orderSeed"], 128) {
		return nil, comparisonIssue("SCHEMA", "Seeds must contain 1..128 characters")
	}
	if err = comparisonFields(s.shared, "build environment settings", "sharedEvidence"); err != nil {
		return nil, err
	}
	for _, role := range sharedRoles {
		file := evidenceChild(s.shared, role)
		if err = comparisonFields(file, "path sha256", "sharedEvidence."+role); err != nil {
			return nil, err
		}
		if !validPairedText(file["path"], 4096) || !matchesString(digestPattern, file["sha256"]) {
			return nil, comparisonIssue("IDENTITY", "Each shared identity needs a file and expected SHA-256")
		}
	}
	if err = s.validateAnalysis(); err != nil {
		return nil, err
	}
	if err = s.validateBudget(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *comparisonSpec) validateAnalysis() error {
	keys := "maxMilliseconds latency goodput"
	measures := "minimumObservations"
	if !s.single {
		keys += " familyAlpha minimumPairs bootstrapReplicates minimumTailDraws maxWork resampleSeed"
		measures += " relativeBudget absoluteBudget"
	}
	if err := comparisonFields(s.analysis, keys, "analysis"); err != nil {
		return err
	}
	latency := evidenceChild(s.analysis, "latency")
	quantile, has := latency["quantile"]
	names := measures
	if has {
		names += " quantile"
	}
	if err := comparisonFields(latency, names, "latency"); err != nil {
		return err
	}
	if (s.single || has) && quantile != "p50" && quantile != "p95" && quantile != "p99" {
		return comparisonIssue("SCHEMA", "analysis.latency.quantile must be p50, p95 or p99; omission preserves p99")
	}
	s.quantile = "p99"
	if has {
		s.quantile = asText(quantile)
	}
	if err := comparisonFields(evidenceChild(s.analysis, "goodput"), measures, "goodput"); err != nil {
		return err
	}
	if s.single {
		if err := comparisonInt(s.analysis["maxMilliseconds"], 1, 300000, "analysis time budget"); err != nil {
			return err
		}
	}
	if s.version >= 2 {
		for _, key := range []string{"latency", "goodput"} {
			m := evidenceChild(s.analysis, key)
			if !s.single && !(evidenceNumber(m, "relativeBudget") >= 0 && evidenceNumber(m, "absoluteBudget") >= 0) || !withinInt(m["minimumObservations"], 1, maxJSSafeInteger) {
				return comparisonIssue("POLICY", "Invalid frozen metric thresholds")
			}
		}
	}
	return nil
}
func (s *comparisonSpec) validateBudget() error {
	b := s.budgets
	keys := strings.Join(armPhases, " ") + " maxEvidenceBytesPerArm maxTotalEvidenceBytes maxTotalMilliseconds"
	if s.version == 3 {
		keys += " budgetMode"
	}
	if err := comparisonFields(b, keys, "budgets"); err != nil {
		return err
	}
	for _, key := range armPhases {
		low := 1.0
		if key == "settleMs" {
			low = 0
		}
		if err := comparisonInt(b[key], low, 300000, key); err != nil {
			return err
		}
	}
	if err := comparisonInt(b["maxEvidenceBytesPerArm"], 4096, 1<<30, "per-arm evidence budget"); err != nil {
		return err
	}
	if err := comparisonInt(b["maxTotalEvidenceBytes"], 4096, 1<<40, "total evidence budget"); err != nil {
		return err
	}
	if err := comparisonInt(b["maxTotalMilliseconds"], 1, 7*24*3600000, "total time budget"); err != nil {
		return err
	}
	if s.version == 3 {
		if b["budgetMode"] != "total" && b["budgetMode"] != "stage-sum" {
			return comparisonIssue("BUDGET_MODE", "Version 3 requires an explicit budgetMode")
		}
		if evidenceNumber(b, "maxTotalMilliseconds") <= evidenceNumber(b, "stopMs")+10000 {
			return comparisonIssue("TIME_BUDGET", "Total deadline must leave declared stop and terminal-evidence reserve")
		}
	}
	return nil
}

type comparisonProfile struct {
	httpConfig
	wire               *graphState
	cases, attachments []string
	maxTrace           int64
	purpose            string
}

func comparisonProfileInput(contracts map[string]json.RawMessage, raw []byte) (*comparisonProfile, error) {
	data, err := comparisonJSON(raw, "profile")
	if err != nil {
		return nil, err
	}
	var version struct{ SchemaVersion int }
	_ = json.Unmarshal(data, &version)
	schema := "http-profile"
	if version.SchemaVersion == 2 {
		schema = "http-go-profile"
	}
	normalized, err := normalizeConfig(contracts, schema, data)
	var p comparisonProfile
	var info struct {
		Target        struct{ EvidenceFiles []string }
		Benchmark     struct{ Purpose string }
		MaxTraceBytes int64
		Executor      struct{ HostIdentityGate bool }
	}
	if err != nil || json.Unmarshal(normalized, &p.httpConfig) != nil || json.Unmarshal(normalized, &info) != nil || !configClockShape(p.ClockReference) {
		return nil, comparisonIssue("PROFILE", "HTTP profile does not satisfy the shared controller contract")
	}
	p.wire, err = readGraphState(normalized)
	if err != nil {
		return nil, err
	}
	p.attachments, p.maxTrace, p.purpose = info.Target.EvidenceFiles, info.MaxTraceBytes, info.Benchmark.Purpose
	if p.SchemaVersion == 2 && !info.Executor.HostIdentityGate {
		return nil, comparisonIssue("GO_IDENTITY_GATE", "Go comparisons require the live host identity gate and runtime v2")
	}
	addr, ok := configURL(p.Endpoint)
	if !ok || addr.credentials || addr.scheme == "ftp" || addr.query || addr.fragment || addr.path != "/gremlin" {
		return nil, comparisonIssue("ENDPOINT", "Use a /gremlin HTTP(S) endpoint without credentials, query or fragment")
	}
	if p.Repeats != 1 || !p.ServiceChecks || p.Benchmark == nil {
		return nil, comparisonIssue("PROFILE", "Each fresh-process arm needs one complete suite run with preflight/postcheck")
	}
	ids := map[string]bool{}
	for _, raw := range p.Cases {
		var item struct{ ID string }
		if json.Unmarshal(raw, &item) != nil || ids[item.ID] {
			return nil, comparisonIssue("PROFILE", "Duplicate case or load ID")
		}
		ids[item.ID] = true
		p.cases = append(p.cases, item.ID)
	}
	ids = map[string]bool{}
	for _, load := range p.Loads {
		if ids[load.ID] {
			return nil, comparisonIssue("PROFILE", "Duplicate case or load ID")
		}
		ids[load.ID] = true
	}
	for _, load := range p.Loads {
		if load.Model == "open" && math.Ceil(float64(max(p.WarmupMs, p.DurationMs))*load.RatePerSecond/1000) > float64(p.MaxRequestsPerPhase) {
			return nil, comparisonIssue("REQUEST_BUDGET", "Open schedule exceeds the request budget")
		}
	}
	perRun := int64(65536)
	if p.ClockReference != nil {
		spec := p.ClockReference.Spec
		runMs := p.DurationMs + p.DrainMs
		if p.WarmupMs > 0 {
			runMs += p.WarmupMs + p.DrainMs
		}
		if spec.WallMs < spec.StartupMs+2*spec.ExchangeMs+spec.FinishMs+max(runMs, p.RequestTimeoutMs+p.DrainMs)+1000 {
			return nil, comparisonIssue("CLOCK_REFERENCE_TIME_BUDGET", "Reference wall budget must cover exchanges, the largest run/probe including drain, and cleanup")
		}
		perRun = 4*spec.MaxRawBytes + 131072
	}
	encoded, _ := prettyHTTPDocument(normalized)
	n := int64(len(p.Cases))
	groups := n * int64(len(p.Loads))
	if int64(len(encoded))*groups+perRun*(groups+2*n) > 32<<20 {
		return nil, comparisonIssue("METADATA_BUDGET", "Per-arm request and bounded phase clock metadata exceed 32 MiB")
	}
	return &p, nil
}
func (p *comparisonProfile) verify(suite *httpSuite) error {
	if err := p.verifySuite(suite); err != nil {
		var problem *configProblem
		if errors.As(err, &problem) && problem.Code == "HTTP_SUITE_RESPONSE_BUDGET" {
			return comparisonIssue("RESPONSE_BUDGET", "Response cap is below suite needs")
		}
		return comparisonIssue("SUITE", "Frozen suite content, questions or answers differ")
	}
	return nil
}
func (p *comparisonProfile) withTarget(mode string, files []presetFile, prefix string) json.RawMessage {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = prefix + f.Path
	}
	out, _ := readGraphState(p.wire.wire())
	target, _ := readGraphState(out.get("target"))
	target.set("evidenceFiles", paths)
	target.set("mode", mode)
	out.set("target", target.wire())
	return out.wire()
}
