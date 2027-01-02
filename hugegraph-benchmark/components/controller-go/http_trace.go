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
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type traceRequest struct {
	Go                   bool
	SHA256               string
	Bytes                int64
	WarmupMs, DurationMs int
	MaxRequestsPerPhase  int
	MaxResponseBytes     int
	Encoding             string
	Load                 struct {
		Model                          string
		RatePerSecond, MaxStartDelayMs *float64
	}
	Phases []struct {
		Name      string
		ElapsedMs *float64
	}
	ExpectedStatus int
	Checks         []string
	Pool           []struct {
		Stratum        string
		ExpectedStatus *int
		Rule           map[string]any
	}
}

type traceSample map[string]any

func (s traceSample) number(k string) float64 {
	if n, ok := s[k].(float64); ok {
		return n
	}
	return math.NaN()
}
func (s traceSample) null(k string) bool {
	v, exists := s[k]
	return exists && v == nil
}

func knownTraceOutcome(name string, goEngine bool) bool {
	switch name {
	case "protocol-error":
		return goEngine
	case "ok", "wrong-answer", "invalid-json", "http-status", "unexpected-encoding", "invalid-gzip",
		"decoded-response-too-large", "timeout", "drain-timeout", "response-too-large", "transport-error",
		"response-error", "response-aborted", "cancelled", "evidence-failure", "runner-stopped",
		"scheduler-late", "concurrency-limit", "cancelled-before-send":
		return true
	}
	return false
}

type rawTraceReader struct {
	plan     traceRequest
	trace    string
	rules    []traceRule
	phases   map[string]*tracePhase
	maxDelay float64
}

func newRawTraceReader(t traceRequest, id string) (*rawTraceReader, bool) {
	r := &rawTraceReader{plan: t, trace: "traces/" + id + ".ndjson", phases: make(map[string]*tracePhase), maxDelay: math.NaN()}
	if t.Bytes < 0 || t.Bytes > 1<<30 || t.MaxRequestsPerPhase < 1 || t.MaxRequestsPerPhase > 1000000 || t.DurationMs <= 0 || t.MaxResponseBytes <= 0 ||
		t.ExpectedStatus < 100 || t.ExpectedStatus > 599 || !digestPattern.MatchString(t.SHA256) {
		return nil, false
	}
	if t.Load.MaxStartDelayMs != nil {
		r.maxDelay = *t.Load.MaxStartDelayMs
	}
	if t.Load.Model != "closed" && (t.Load.Model != "open" || t.Load.RatePerSecond == nil || *t.Load.RatePerSecond <= 0 || t.Load.MaxStartDelayMs == nil) {
		return nil, false
	}
	for _, p := range t.Phases {
		duration := t.DurationMs
		if p.Name == "warmup" {
			duration = t.WarmupMs
		} else if p.Name != "measurement" {
			return nil, false
		}
		if p.ElapsedMs == nil || r.phases[p.Name] != nil {
			return nil, false
		}
		r.phases[p.Name] = &tracePhase{name: p.Name, duration: float64(duration), elapsed: *p.ElapsedMs, ids: map[int]struct{}{}, visits: map[int]int{}, largestID: -1, Examples: []traceExample{}}
	}
	for _, param := range t.Pool {
		if !referenceParameterID.MatchString(param.Stratum) {
			return nil, false
		}
		if objectPrototypeName(param.Stratum) {
			return nil, false
		}
		rule, ok := newTraceRule(param.Rule)
		if !ok {
			return nil, false
		}
		r.rules = append(r.rules, rule)
	}
	return r, true
}

func (r *rawTraceReader) observe(s traceSample) error {
	if r.plan.Go && (s["schemaVersion"] != 2.0 || s["engine"] != "go-http-v1") {
		return errors.New("Go trace protocol differs")
	}
	name, _ := s["phase"].(string)
	p := r.phases[name]
	if p == nil || !withinInt(s["sequence"], 0, float64(r.plan.MaxRequestsPerPhase-1)) {
		return errors.New("Invalid sample identity")
	}
	sequence := int(s.number("sequence"))
	outcome, _ := s["outcome"].(string)
	if _, exists := p.ids[sequence]; exists || !knownTraceOutcome(outcome, r.plan.Go) {
		return errors.New("Duplicate sample or unknown outcome")
	}
	scheduled := s.number("scheduledMs")
	if !(scheduled >= 0 && scheduled < p.duration) {
		return errors.New("Scheduled time is outside phase")
	}
	p.ids[sequence] = struct{}{}
	p.largestID = max(p.largestID, sequence)
	p.Counts.add(outcome)
	if r.plan.Load.Model == "open" && math.Abs(scheduled - float64(sequence)*1000 / *r.plan.Load.RatePerSecond) >= 1e-6 {
		return errors.New("Arrival schedule differs")
	}
	complete, boolean := s["completeResponse"].(bool)
	if !boolean || !withinInt(s["bytes"], 0, maxJSSafeInteger) {
		return errors.New("Invalid response evidence")
	}
	if p.elapsed < 0 {
		return errors.New("Invalid actual phase duration")
	}
	late, ok := s["late"].(bool)
	if !ok {
		return errors.New("Invalid lateness evidence")
	}
	if late {
		p.Late++
	}
	sent, end, observed := s.number("sentMs"), s.number("endMs"), s.number("observedMs")
	dropped := s.null("sentMs")
	if dropped {
		observedInPhase := observed >= 0 && observed <= p.elapsed
		observedAfterSchedule := outcome == "cancelled-before-send" || observed >= scheduled
		if !observedInPhase || !observedAfterSchedule || !s.null("socketMs") || !s.null("endMs") || late != (outcome == "scheduler-late") {
			return errors.New("Dropped sample timeline differs from actual phase")
		}
	} else {
		socket := s.number("socketMs")
		inPhase := sent >= scheduled && end >= sent && end <= p.elapsed
		validSocket := s.null("socketMs") || socket >= sent && socket <= end
		startedLate := r.plan.Load.Model == "open" && sent-scheduled > r.maxDelay
		if !inPhase || !validSocket || late != startedLate {
			return errors.New("Sent sample timeline differs from actual phase")
		}
		validation := s.number("validationMs")
		if complete && !(validation >= 0 && end+validation <= p.elapsed+1e-6) {
			return errors.New("Response validation extends beyond actual phase")
		}
	}
	status := s.number("status")
	if status >= 0 && status < 1000 && math.Trunc(status) == status {
		p.StatusCounts.add(strconv.Itoa(int(status)))
	} else if !math.IsNaN(status) && math.Trunc(status) == status {
		raw, _ := jsJSON(status)
		p.StatusCounts.add(string(raw))
	}
	if outcome == "scheduler-late" {
		boundary, delayed := observed >= p.duration, observed-scheduled > r.maxDelay
		if boundary {
			p.Scheduling.PhaseBoundary++
		}
		if delayed {
			p.Scheduling.MaxStartDelay++
		}
		if !boundary && !delayed {
			p.Scheduling.Unresolved++
		}
	}
	if outcome != "ok" && len(p.Examples) < 8 {
		var status json.RawMessage
		if v, exists := s["status"]; exists {
			switch v.(type) {
			case map[string]any, []any:
				return errProtocolCompatibility
			}
			status, _ = jsJSON(v)
		}
		switch s["observedMs"].(type) {
		case map[string]any, []any:
			return errProtocolCompatibility
		}
		p.Examples = append(p.Examples, traceExample{r.trace, sequence, name, outcome, status, scheduled, s["observedMs"]})
	}
	dropOutcome := outcome == "scheduler-late" || outcome == "concurrency-limit" || outcome == "cancelled-before-send"
	if dropped {
		if !dropOutcome || complete {
			return errors.New("Dropped request has response evidence")
		}
		p.Dropped++
		p.addDiagnostics(s)
		return nil
	}
	if dropOutcome {
		return errors.New("Invalid sent/completed timeline")
	}
	if err := r.recordSent(p, s, sequence, outcome, complete, sent, end, scheduled); err != nil {
		return err
	}
	p.addDiagnostics(s)
	return nil
}

func (r *rawTraceReader) recordSent(p *tracePhase, s traceSample, sequence int, outcome string, complete bool, sent, end, scheduled float64) error {
	index := -1
	if r.plan.Pool != nil {
		if len(r.plan.Pool) == 0 {
			return errProtocolCompatibility
		}
		index = sequence % len(r.plan.Pool)
		if s["parameterIndex"] != float64(index) {
			return errors.New("Graph parameter schedule differs")
		}
		p.visits[index]++
		p.Strata.add(r.plan.Pool[index].Stratum)
	} else {
		_, parameter := s["parameterIndex"]
		_, projection := s["graphValue"]
		if parameter || projection {
			return errors.New("Unexpected graph evidence")
		}
	}
	p.Sent++
	p.Completed++
	p.Bytes += s.number("bytes")
	measurement := p.name == "measurement"
	if measurement {
		p.SchedulerDelay = append(p.SchedulerDelay, sent-scheduled)
	}
	if complete {
		if _, unusual := s["bodySha256"].([]any); unusual {
			return errProtocolCompatibility // RegExp.test coerces arrays in the v1 reader.
		}
		if digest, ok := s["bodySha256"].(string); !ok || !lowerHexDigest(digest) {
			return errors.New("Missing complete response validation evidence")
		}
		validate := s.number("validationMs")
		if measurement {
			p.CompleteResponse = append(p.CompleteResponse, end-sent)
			p.Validation = append(p.Validation, validate)
		}
		if !s.null("decodeMs") {
			decode := s.number("decodeMs")
			if !(decode >= 0 && decode <= validate) {
				return errors.New("Invalid decoding duration")
			}
			if measurement {
				p.Decode = append(p.Decode, decode)
			}
		}
	}
	if outcome != "ok" {
		p.Failed++
		if measurement {
			p.FailureDuration = append(p.FailureDuration, end-sent)
		}
		return nil
	}
	if !withinInt(s["decodedBytes"], 0, float64(r.plan.MaxResponseBytes)) {
		return errors.New("Invalid decoded response size")
	}
	encoding, _ := s["responseEncoding"].(string)
	if encoding != "identity" && !(r.plan.Encoding == "gzip" && encoding == "gzip") {
		return errors.New("Invalid successful response encoding")
	}
	status := r.plan.ExpectedStatus
	if index >= 0 && r.plan.Pool[index].ExpectedStatus != nil {
		status = *r.plan.Pool[index].ExpectedStatus
	}
	correct := complete && s["status"] == float64(status) && matchingTraceDigests(s["checkDigests"], r.plan.Checks)
	if !correct || (index >= 0 && !r.rules[index].accepts(s["graphValue"])) {
		return errors.New("Successful sample lacks matching answer digests")
	}
	p.Correct++
	p.DecodedBytes += s.number("decodedBytes")
	p.Encodings.add(encoding)
	if end <= p.duration {
		p.SuccessInWindow++
	}
	if measurement {
		p.WireSizes = append(p.WireSizes, s.number("bytes"))
		p.DecodedSizes = append(p.DecodedSizes, s.number("decodedBytes"))
		p.CorrectResponse = append(p.CorrectResponse, end-sent)
		p.CorrectEndToEnd = append(p.CorrectEndToEnd, end-scheduled)
	}
	return nil
}

var httpTraceID = regexp.MustCompile(`^r[0-9]{4}$`)

// Match readline with crlfDelay=Infinity, including bare CR and a final line
// without a delimiter. Its 65536-unit limit is measured in UTF-16 code units.
func splitTraceLine(data []byte, eof bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		n := i + 1
		if data[i] == '\r' {
			if n == len(data) && !eof {
				return 0, nil, nil
			}
			if n < len(data) && data[n] == '\n' {
				n++
			}
		}
		return n, data[:i], nil
	}
	if eof && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (r *rawTraceReader) scan(ctx context.Context, root string) error {
	path := filepath.Join(root, filepath.FromSlash(r.trace))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return errProtocolCompatibility
	}
	if !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
		return errors.New("Evidence must be a contained regular file")
	}
	leaf, err := os.Lstat(path)
	if err != nil {
		return errProtocolCompatibility
	}
	if !leaf.Mode().IsRegular() {
		return errors.New("Evidence must be a contained regular file")
	}
	file, err := openEvidenceInput(resolved)
	if err != nil {
		return errProtocolCompatibility
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(info, leaf) || !info.Mode().IsRegular() || info.Size() != r.plan.Bytes {
		return errors.New("Evidence file size mismatch")
	}
	digest := sha256.New()
	lines := bufio.NewScanner(io.TeeReader(io.LimitReader(cancellableFileReader{ctx, file}, r.plan.Bytes+1), digest))
	lines.Buffer(make([]byte, 64<<10), 4*65536+2)
	lines.Split(splitTraceLine)
	// A run emits the same small set of keys for each request. Clear the map
	// so omitted fields never inherit values from the preceding sample.
	sample := make(traceSample, 32)
	compact := newCompactHTTPRecord(r.plan)
	for lines.Scan() {
		line := lines.Bytes()
		// The compact reader only accepts a complete ASCII record shorter than
		// the format limit. It cannot bypass line length or Unicode checks.
		if compact != nil && len(line) < 65536 && compact.read(line) {
			if err := r.observe(compact.sample); err != nil {
				return err
			}
			continue
		}
		if !utf8.Valid(line) || escapedSurrogate.Match(line) {
			return errProtocolCompatibility
		}
		if len(line) == 0 {
			return errors.New("Invalid trace line length")
		}
		if len(line) >= 65536 {
			units := 0
			for _, c := range string(line) {
				units += utf16.RuneLen(c)
			}
			if units >= 65536 {
				return errors.New("Invalid trace line length")
			}
		}
		clear(sample)
		if json.Unmarshal(line, &sample) != nil || sample == nil {
			return errProtocolCompatibility
		}
		if err := r.observe(sample); err != nil {
			return err
		}
	}
	if err := lines.Err(); err != nil {
		return errProtocolCompatibility
	}
	if hex.EncodeToString(digest.Sum(nil)) != r.plan.SHA256 {
		return fmt.Errorf("Evidence hash mismatch: %s", r.trace)
	}
	for _, phase := range r.phases {
		phase.finish(len(r.plan.Pool))
	}
	return nil
}

type traceReply struct {
	Handled bool                   `json:"handled"`
	Phases  map[string]*tracePhase `json:"phases,omitempty"`
	Problem string                 `json:"problem,omitempty"`
}

func reduceHTTPTrace(ctx context.Context, root, id string, fact rawFileFact, raw json.RawMessage, windows *archiveWindows) traceReply {
	var plan traceRequest
	if escapedSurrogate.Match(raw) || json.Unmarshal(raw, &plan) != nil {
		return traceReply{}
	}
	plan.SHA256, plan.Bytes = fact.SHA256, fact.Bytes
	reader, ok := newRawTraceReader(plan, id)
	if !ok {
		return traceReply{}
	}
	if windows != nil && windows.problem == nil {
		for _, phase := range reader.phases {
			windows.attach(phase)
		}
	}
	err := reader.scan(ctx, root)
	if errors.Is(err, errProtocolCompatibility) {
		return traceReply{}
	}
	if err != nil {
		return traceReply{Handled: true, Problem: err.Error()}
	}
	return traceReply{Handled: true, Phases: reader.phases}
}
