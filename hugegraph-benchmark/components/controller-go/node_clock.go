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
	"fmt"
	"maps"
	"math"
	"math/big"
	"reflect"
	"regexp"
)

type directClockFault string

func (e directClockFault) Error() string { return string(e) }

var nodeDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,24})$`)

func nodeNanos(v any) (*big.Int, error) {
	s, ok := v.(string)
	if !ok || !nodeDecimal.MatchString(s) {
		return nil, directClockFault("DIRECT_CLOCK_INTEGER_PRECISION")
	}
	n, _ := new(big.Int).SetString(s, 10)
	return n, nil
}

var pendingClockGates = []any{"runtime-provenance-lock", "host-python-clock", "host-namespace-binding", "raw-roundtrip-sanity", "predeclared-boundary-width", "component-source-lock"}
var legacyClockSummary = json.RawMessage(`{"available":false,"rawValidated":false,"verified":false,"reason":"legacy-no-phase-clock","hostAssociation":"unavailable","performanceAccepted":false}`)

type nodeBoundary struct {
	before, after *big.Int
	performance   float64
}

// Keep the machine-readable fault code while describing only the source and type, never the value.
func nodeClockInteger(v any, field, source string) (*big.Int, error) {
	n, err := nodeNanos(v)
	if err == nil {
		return n, nil
	}
	kind := "object"
	switch v.(type) {
	case nil:
		kind = "missing-or-null"
	case string:
		kind = "string"
	case float64:
		kind = "number"
	case bool:
		kind = "boolean"
	}
	return nil, fmt.Errorf("%w field=%s type=%s source=%s", err, field, kind, source)
}

func readNodeBoundary(b map[string]any, edge string) (nodeBoundary, error) {
	var out nodeBoundary
	if b == nil {
		return out, errProtocolCompatibility
	}
	out.performance = evidenceNumber(b, "performanceMs")
	if !(out.performance >= 0) {
		return out, directClockFault("DIRECT_CLOCK_BOUNDARY_ORDER")
	}
	var err error
	out.before, err = nodeClockInteger(b["hrtimeBeforeNs"], edge+".hrtimeBeforeNs", "process.hrtime.bigint")
	if err != nil {
		return out, err
	}
	out.after, err = nodeClockInteger(b["hrtimeAfterNs"], edge+".hrtimeAfterNs", "process.hrtime.bigint")
	if err != nil {
		return out, err
	}
	if out.before.Cmp(out.after) > 0 {
		return out, directClockFault("DIRECT_CLOCK_BOUNDARY_ORDER")
	}
	return out, nil
}
func nodeInterval(value any, field string) ([]*big.Int, error) {
	raw, ok := value.([]any)
	if !ok {
		return nil, errProtocolCompatibility
	}
	ns := make([]*big.Int, 0, len(raw))
	for _, v := range raw {
		n, err := nodeClockInteger(v, fmt.Sprintf("%s[%d]", field, len(ns)), "process.hrtime.bigint")
		if err != nil {
			return nil, err
		}
		ns = append(ns, n)
	}
	return ns, nil
}

func nodeClockEvidenceSize(runRaw json.RawMessage) (int, error) {
	var run viewObject
	if json.Unmarshal(runRaw, &run) != nil {
		return 0, errProtocolCompatibility
	}
	bare, err := readGraphState(run["phaseClock"])
	if err != nil {
		return 0, errProtocolCompatibility
	}
	bare.remove("evidenceBytes")
	var phases []viewObject
	if json.Unmarshal(run["phases"], &phases) != nil {
		return 0, errProtocolCompatibility
	}
	clocks := make([]json.RawMessage, len(phases))
	for i, p := range phases {
		clocks[i] = p["clock"]
	}
	// evidenceBytes counts the JS stringification of the original property
	// order, even when the archived file was pretty-printed.
	wire, err := reportInputJSON(orderedObjectJSON(map[string]any{"session": bare.wire(), "phases": clocks}, "session phases"))
	return len(wire), err
}

func nodePhaseClock(runRaw json.RawMessage, run, profile map[string]any) (json.RawMessage, error) {
	phases, ok := run["phases"].([]any)
	s, has := run["phaseClock"]
	if !has {
		if _, ok := profile["clockReference"]; ok {
			return nil, directClockFault("DIRECT_CLOCK_REFERENCE_REQUIRED")
		}
		if _, ok := run["clockReference"]; ok {
			return nil, directClockFault("DIRECT_CLOCK_REFERENCE_REQUIRED")
		}
		if !ok {
			return nil, directClockFault("DIRECT_CLOCK_MISSING_SESSION")
		}
		for _, v := range phases {
			p, ok := v.(map[string]any)
			if !ok {
				return nil, errProtocolCompatibility
			}
			if _, ok := p["clock"]; ok {
				return nil, directClockFault("DIRECT_CLOCK_MISSING_SESSION")
			}
		}
		return legacyClockSummary, nil
	}
	session, ok := s.(map[string]any)
	if !ok {
		return nil, errProtocolCompatibility
	}
	if !evidenceFields(session, map[string]any{"schemaVersion": 1.0, "kind": "http-direct-phase-clock-session", "verified": false, "performanceAccepted": false}) ||
		session["status"] != "raw-unverified" && session["status"] != "unavailable" || !matchesString(processNonce, session["sessionId"]) {
		return nil, directClockFault("DIRECT_CLOCK_SESSION_KIND")
	}
	if !reflect.DeepEqual(session["pendingGates"], pendingClockGates) {
		return nil, directClockFault("DIRECT_CLOCK_PENDING_GATES")
	}
	before, after := evidenceChild(session, "identityBefore"), evidenceChild(session, "identityAfter")
	for _, s := range []map[string]any{before, after} {
		if err := nodeSnapshot(s); err != nil {
			return nil, err
		}
	}
	runtime := evidenceChild(session, "runtime")
	if err := nodeClockRuntime(runtime); err != nil {
		return nil, err
	}
	if !sameClockField(runtime, before, "platform") || !sameClockField(runtime, before, "arch") {
		return nil, directClockFault("DIRECT_CLOCK_RUNTIME_IDENTITY")
	}
	if !evidenceFields(session, map[string]any{"contractCandidate": nodeContractCandidate(runtime, after)}) {
		return nil, directClockFault("DIRECT_CLOCK_CONTRACT_CANDIDATE")
	}
	status := "unavailable"
	if jsTruthy(runtime["files"]) && after["availability"] == "available" {
		status = "raw-unverified"
	}
	if session["status"] != status {
		return nil, directClockFault("DIRECT_CLOCK_AVAILABILITY")
	}
	identity := map[string]any{"id": run["id"], "caseId": run["caseId"], "loadId": run["loadId"], "repeat": run["repeat"], "probePhase": nil}
	if run["kind"] == "http-functional-probe" {
		if _, ok := run["phases"].([]any); !ok {
			return nil, errProtocolCompatibility
		}
		if len(phases) > 0 {
			p, _ := phases[0].(map[string]any)
			identity["probePhase"] = p["name"]
		}
	}
	if !reflect.DeepEqual(session["runIdentity"], identity) {
		return nil, directClockFault("DIRECT_CLOCK_RUN_BINDING")
	}
	stable := func(s map[string]any) map[string]any {
		v := maps.Clone(s)
		delete(v, "statRaw")
		delete(v, "statusRaw")
		return v
	}
	if !reflect.DeepEqual(stable(before), stable(after)) {
		return nil, directClockFault("DIRECT_CLOCK_IDENTITY_DRIFT")
	}
	if len(phases) < 1 || len(phases) > 2 {
		return nil, directClockFault("DIRECT_CLOCK_PHASES")
	}
	prep, err := nodeInterval(session["preparedIntervalNs"], "preparedIntervalNs")
	if err != nil {
		return nil, err
	}
	finish, err := nodeInterval(session["finishedIntervalNs"], "finishedIntervalNs")
	if err != nil {
		return nil, err
	}
	if len(prep) != 2 || len(finish) != 2 || prep[0].Cmp(prep[1]) > 0 || finish[0].Cmp(finish[1]) > 0 {
		return nil, directClockFault("DIRECT_CLOCK_SESSION_ORDER")
	}
	previous := prep[1]
	boundaries := make([]json.RawMessage, 0, len(phases))
	for _, v := range phases {
		phase, ok := v.(map[string]any)
		if !ok {
			return nil, errProtocolCompatibility
		}
		clock := evidenceChild(phase, "clock")
		if clock == nil || clock["sessionId"] != session["sessionId"] || !reflect.DeepEqual(clock["phase"], phase["name"]) {
			return nil, directClockFault("DIRECT_CLOCK_PHASE_BINDING")
		}
		if !evidenceFields(clock, map[string]any{"schemaVersion": 1.0, "kind": "http-direct-phase-clock", "status": "raw-unverified", "verified": false, "windowSemantics": "actual-phase-including-drain"}) {
			return nil, directClockFault("DIRECT_CLOCK_RAW_KIND")
		}
		start, err := readNodeBoundary(evidenceChild(clock, "start"), "start")
		if err != nil {
			return nil, err
		}
		end, err := readNodeBoundary(evidenceChild(clock, "end"), "end")
		if err != nil {
			return nil, err
		}
		if start.after.Cmp(end.before) > 0 || start.performance > end.performance {
			return nil, directClockFault("DIRECT_CLOCK_PHASE_ORDER")
		}
		elapsed := evidenceNumber(phase, "elapsedMs")
		if math.IsNaN(elapsed) || elapsed < 0 || elapsed != end.performance-start.performance {
			return nil, directClockFault("DIRECT_CLOCK_ELAPSED_MISMATCH")
		}
		if previous.Cmp(start.before) > 0 || end.after.Cmp(finish[0]) > 0 {
			return nil, directClockFault("DIRECT_CLOCK_SESSION_ORDER")
		}
		previous = end.after
		b := map[string]any{"startBracketWidthNs": new(big.Int).Sub(start.after, start.before).String(), "endBracketWidthNs": new(big.Int).Sub(end.after, end.before).String()}
		if name, ok := phase["name"]; ok {
			b["phase"] = name
		}
		boundaries = append(boundaries, orderedObjectJSON(b, "phase startBracketWidthNs endBracketWidthNs"))
	}
	size, err := nodeClockEvidenceSize(runRaw)
	if err != nil {
		return nil, err
	}
	if session["maxEvidenceBytes"] != 65536.0 || session["evidenceBytes"] != float64(size) || size > 65536 {
		return nil, directClockFault("DIRECT_CLOCK_EVIDENCE_BUDGET")
	}
	_, marker := session["clockReference"]
	_, rawRef := run["clockReference"]
	_, expected := profile["clockReference"]
	if !expected && (marker || rawRef) {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_UNEXPECTED")
	}
	result := map[string]any{"available": true, "rawValidated": true, "verified": false, "hostAssociation": "unverified", "pendingGates": pendingClockGates, "boundaries": boundaries, "performanceAccepted": false}
	if expected {
		if !jsTruthy(session["clockReference"]) || !jsTruthy(run["clockReference"]) {
			return nil, directClockFault("DIRECT_CLOCK_REFERENCE_REQUIRED")
		}
		reference, err := nodeClockReference(runRaw, run, session, profile, phases, prep, finish)
		if err != nil {
			return nil, err
		}
		result["clockReference"] = reference
	}
	return orderedObjectJSON(result, "available rawValidated verified hostAssociation pendingGates boundaries performanceAccepted clockReference"), nil
}

type nodeClockRecord struct {
	Handled bool            `json:"handled"`
	Run     json.RawMessage `json:"run,omitempty"`
	Clock   json.RawMessage `json:"clock,omitempty"`
	Problem string          `json:"problem,omitempty"`
	Code    string          `json:"code,omitempty"`
}

func (r *runEvidenceReader) readNodeClock(ctx context.Context, name string, cap int64) (json.RawMessage, map[string]any, json.RawMessage, error) {
	raw, run, err := r.object(ctx, name, cap)
	if err != nil {
		return nil, nil, nil, err
	}
	clock, err := nodePhaseClock(raw, run, r.profile)
	return raw, run, clock, err
}

func (r *runEvidenceReader) nodeClockRecord(ctx context.Context, name string) nodeClockRecord {
	if !rawGoRunName.MatchString(name) {
		return nodeClockRecord{}
	}
	if err := r.loadProfile(ctx); err != nil || r.profile["schemaVersion"] != 1.0 {
		return nodeClockRecord{}
	}
	raw, _, clock, err := r.readNodeClock(ctx, name, 8<<20)
	if errors.Is(err, errProtocolCompatibility) {
		return nodeClockRecord{}
	}
	if err != nil {
		var code directClockFault
		errors.As(err, &code)
		return nodeClockRecord{Handled: true, Problem: err.Error(), Code: string(code)}
	}
	return nodeClockRecord{Handled: true, Run: raw, Clock: clock}
}
