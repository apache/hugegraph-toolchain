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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

type runEvidenceReader struct {
	root         string
	inventory    *rawInventoryReply
	windows      *archiveWindows
	observations map[string]runAccounting
	profile      map[string]any
	buffer       []byte
}
type runEvidenceReply struct {
	value          map[string]any
	HostGate       bool            `json:"hostGate,omitempty"`
	GateProblem    string          `json:"gateProblem,omitempty"`
	Handled        bool            `json:"handled"`
	Problem        string          `json:"problem,omitempty"`
	Run            json.RawMessage `json:"run,omitempty"`
	GoClock        bool            `json:"goClock,omitempty"`
	ClockProblem   string          `json:"clockProblem,omitempty"`
	GoWriter       bool            `json:"goWriter,omitempty"`
	WriterProblem  string          `json:"writerProblem,omitempty"`
	ResourceIssues [][]string      `json:"resourceIssues,omitempty"`
}

var rawGoRunName = regexp.MustCompile(`^(?:runs/r[0-9]{4}|(?:preflight|postcheck)/p[0-9]{4})\.json$`)

func (r *runEvidenceReader) member(ctx context.Context, name string, limit int64) ([]byte, error) {
	f, ok := r.inventory.members[name]
	if !ok || f.Bytes > limit {
		return nil, errProtocolCompatibility
	}
	fact := map[string]any{"bytes": float64(f.Bytes), "sha256": f.SHA256}
	if r.buffer == nil {
		r.buffer = make([]byte, 32<<10)
	}
	var dst bytes.Buffer
	dst.Grow(int(f.Bytes))
	problem, err := streamRawHTTPFile(ctx, r.root, name, fact, r.buffer, &dst)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	if problem != "" {
		return nil, errors.New(problem)
	}
	return dst.Bytes(), nil
}
func (r *runEvidenceReader) object(ctx context.Context, name string, limit int64) (json.RawMessage, map[string]any, error) {
	b, err := r.member(ctx, name, limit)
	if err != nil {
		return nil, nil, err
	}
	var obj map[string]any
	if !utf8.Valid(b) || escapedSurrogate.Match(b) || json.Unmarshal(b, &obj) != nil || obj == nil || signedZero(obj) {
		return nil, nil, errProtocolCompatibility
	}
	return b, obj, nil
}

func (r *runEvidenceReader) loadProfile(ctx context.Context) error {
	if r.profile == nil {
		_, p, err := r.object(ctx, "profile.json", 8<<20)
		if err != nil {
			return err
		}
		r.profile = p
	}
	return nil
}

func evidenceChild(o map[string]any, key string) map[string]any {
	v, _ := o[key].(map[string]any)
	return v
}
func evidenceNumber(o map[string]any, key string) float64 {
	v, ok := o[key].(float64)
	if !ok {
		return math.NaN()
	}
	return v
}
func evidenceNull(o map[string]any, key string) bool { v, ok := o[key]; return ok && v == nil }
func evidenceFields(o map[string]any, expected map[string]any) bool {
	for key, v := range expected {
		actual, present := o[key]
		if !present || !reflect.DeepEqual(actual, v) {
			return false
		}
	}
	return true
}

func (r *runEvidenceReader) run(ctx context.Context, name string) runEvidenceReply {
	fail := func(err error) runEvidenceReply {
		if errors.Is(err, errProtocolCompatibility) {
			return runEvidenceReply{}
		}
		return runEvidenceReply{Handled: true, Problem: err.Error()}
	}
	if !rawGoRunName.MatchString(name) {
		return runEvidenceReply{}
	}
	if err := r.loadProfile(ctx); err != nil {
		return fail(err)
	}
	executor := evidenceChild(r.profile, "executor")
	binary := evidenceChild(executor, "binary")
	if r.profile["schemaVersion"] != 2.0 || executor["engine"] != "go-http-v1" || binary == nil {
		return runEvidenceReply{}
	}
	trace := strings.TrimSuffix(name, ".json") + ".ndjson"
	limit := int64(65536)
	if strings.HasPrefix(name, "runs/") {
		limit = 8 << 20
		trace = "traces/" + strings.TrimPrefix(trace, "runs/")
	}
	f, ok := r.inventory.members[trace]
	if !ok {
		return runEvidenceReply{}
	}
	raw, run, err := r.object(ctx, name, limit)
	if err != nil {
		return fail(err)
	}
	out := runEvidenceReply{Handled: true, Run: raw, value: run}
	if executor["hostIdentityGate"] == true {
		code, err := r.gates(ctx, name, run, executor)
		if err != nil && !errors.Is(err, errProtocolCompatibility) {
			return fail(err)
		}
		if err == nil && code != evidenceCompatibility {
			out.HostGate = true
			out.GateProblem = code
		}
	}
	problem, issues := verifyGoRun(run, r.profile)
	if problem != evidenceCompatibility {
		out.GoClock = true
		out.ClockProblem = problem
		out.ResourceIssues = issues
	}
	writer := verifyGoTraceWriter(run, f.Bytes, executor)
	if writer != evidenceCompatibility {
		out.GoWriter = true
		out.WriterProblem = writer
	}
	return out
}

// An unusual legacy shape goes to the original JS diagnostic reader only
// when its coercion or property-access error is observable to callers.
const evidenceCompatibility = "use-source-reader"

// A local monotonic interval remains usable on kernels without time namespaces.
// An explicit null, invalid link or a host-correlated run must never use this exception.
func linuxClockProblem(proc map[string]any, gated bool) string {
	if !matchesString(clockBootID, proc["bootId"]) {
		return "invalid bootId (/proc/sys/kernel/random/boot_id)"
	}
	if !matchesString(clockTicks, proc["startTicks"]) {
		return "invalid startTicks (/proc/self/stat)"
	}
	for _, n := range []string{"pid", "mnt", "time", "cgroup"} {
		value, present := proc[n+"Namespace"]
		if n == "time" && !gated && !present {
			continue
		}
		s, _ := value.(string)
		suffix, ok := strings.CutPrefix(s, n+":[")
		if !ok || !strings.HasSuffix(suffix, "]") || !clockTicks.MatchString(strings.TrimSuffix(suffix, "]")) {
			return "invalid " + n + "Namespace (/proc/self/ns/" + n + ")"
		}
	}
	return ""
}

func verifyGoRun(run, profile map[string]any) (string, [][]string) {
	if run["schemaVersion"] != 2.0 || run["engine"] != "go-http-v1" || (run["kind"] != "http-run" && run["kind"] != "http-functional-probe") || run["performanceAccepted"] != false {
		return "raw engine/protocol differs", nil
	}
	e := evidenceChild(profile, "executor")
	bin := evidenceChild(e, "binary")
	c := evidenceChild(run, "client")
	for _, k := range []string{"sha256", "goVersion", "goos", "goarch"} {
		if !nonemptyString(bin[k]) {
			return evidenceCompatibility, nil
		}
	}
	if !(evidenceNumber(e, "cpuQuotaCores") > 0 && evidenceNumber(e, "gomaxprocs") > 0 && evidenceNumber(e, "maxRssBytes") > 0) {
		return evidenceCompatibility, nil
	}
	_, node := c["node"]
	if node || !evidenceFields(c, map[string]any{
		"engine": "go-http-v1", "binarySha256": bin["sha256"], "goVersion": bin["goVersion"], "goos": bin["goos"], "goarch": bin["goarch"], "gomaxprocs": e["gomaxprocs"],
		"http": "1.1", "keepAlive": true, "retries": 0.0, "redirects": 0.0, "proxy": "none", "tlsVerification": "default-enabled", "postReplay": "nonempty-body-getbody-nil",
		"gcPercent": 100.0, "goMemoryLimit": "off", "nodeEluApplicable": false, "compression": profile["responseEncoding"],
	}) || !evidenceFields(evidenceChild(c, "buildSettings"), map[string]any{"CGO_ENABLED": "0", "-trimpath": "true"}) {
		return "client identity/policy differs", nil
	}
	clock := evidenceChild(run, "phaseClock")
	phases, ok := run["phases"].([]any)
	if !evidenceFields(clock, map[string]any{"contract": "go-monotonic-bracket-v1", "goVersion": c["goVersion"], "goos": c["goos"], "goarch": c["goarch"], "externalCorrelationAccepted": false}) || !withinInt(clock["pid"], 1, maxJSSafeInteger) || !ok || len(phases) < 1 || len(phases) > 2 {
		return "clock identity differs", nil
	}
	origin := evidenceChild(clock, "origin")
	if origin == nil {
		return evidenceCompatibility, nil
	}
	if origin["sinceOriginMs"] != 0.0 {
		return "clock origin differs", nil
	}
	if after, exists := run["processIdentityAfter"]; exists {
		before, exists := clock["process"]
		if !exists || !reflect.DeepEqual(after, before) {
			return "Go process identity changed during run", nil
		}
	}
	bracket := goClockBracket{linux: c["goos"] == "linux"}
	if problem := bracket.observe(origin); problem != "" {
		return problem, nil
	}
	missingTime := false
	if bracket.linux {
		proc := evidenceChild(clock, "process")
		if problem := linuxClockProblem(proc, e["hostIdentityGate"] == true); problem != "" {
			return problem, nil
		}
		_, present := proc["timeNamespace"]
		missingTime = !present
	}
	issues := make([][]string, 0, len(phases))
	for _, raw := range phases {
		p, ok := raw.(map[string]any)
		if !ok {
			return evidenceCompatibility, nil
		}
		pc := evidenceChild(p, "clock")
		elapsed := evidenceNumber(p, "elapsedMs")
		if pc["contract"] != clock["contract"] || !(elapsed >= 0) {
			return "phase clock contract differs", nil
		}
		start, end := evidenceChild(pc, "start"), evidenceChild(pc, "end")
		if problem := bracket.observe(start); problem != "" {
			return problem, nil
		}
		if problem := bracket.observe(end); problem != "" {
			return problem, nil
		}
		if math.Abs(elapsed-(evidenceNumber(end, "sinceOriginMs")-evidenceNumber(start, "sinceOriginMs"))) >= 1e-6 {
			return "phase elapsed differs from clock boundaries", nil
		}
		if problem := verifyGoResources(p, e); problem != "" {
			return problem, nil
		}
		signals := goPhaseIssues(p, e)
		if missingTime {
			name, _ := p["name"].(string)
			signals = append(signals, name+":go-time-namespace-unavailable")
		}
		issues = append(issues, signals)
	}
	return "", issues
}

var clockBootID = regexp.MustCompile(`^[a-f0-9-]{36}$`)
var clockTicks = regexp.MustCompile(`^[0-9]+$`)
var monotonicNS = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})$`)

type goClockBracket struct {
	linux        bool
	previous     float64
	lower, upper *big.Int
}

func (c *goClockBracket) observe(b map[string]any) string {
	elapsed := evidenceNumber(b, "sinceOriginMs")
	if !(elapsed >= c.previous) {
		return "clock boundary ordering differs"
	}
	c.previous = elapsed
	if !c.linux {
		_, text := b["error"].(string)
		if !evidenceNull(b, "beforeNs") || !evidenceNull(b, "afterNs") || !text {
			return "non-Linux clock unavailable evidence differs"
		}
		return ""
	}
	if !matchesString(monotonicNS, b["beforeNs"]) || !matchesString(monotonicNS, b["afterNs"]) {
		return "invalid monotonic nanoseconds"
	}
	before, _ := new(big.Int).SetString(b["beforeNs"].(string), 10)
	after, _ := new(big.Int).SetString(b["afterNs"].(string), 10)
	if before.Cmp(after) > 0 || jsTruthy(b["error"]) {
		return "clock bracket invalid"
	}
	ns := math.Round(elapsed * 1e6)
	if math.IsInf(ns, 0) {
		return evidenceCompatibility
	}
	delta, _ := new(big.Float).SetFloat64(ns).Int(nil)
	lo := before.Sub(before, delta)
	lo.Sub(lo, big.NewInt(1000))
	hi := after.Sub(after, delta)
	hi.Add(hi, big.NewInt(1000))
	if c.lower == nil || lo.Cmp(c.lower) > 0 {
		c.lower = lo
	}
	if c.upper == nil || hi.Cmp(c.upper) < 0 {
		c.upper = hi
	}
	if c.lower.Cmp(c.upper) > 0 {
		return "Go elapsed and raw Linux monotonic brackets disagree"
	}
	return ""
}
