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
	"encoding/json"
	"math/big"
	"reflect"
)

// Bind the verified reference transcript back to this run, its frozen profile
// and the two intervals that enclose the actual measured phases.
func nodeClockReference(runRaw json.RawMessage, run, session, profile map[string]any, phases []any, prep, finish []*big.Int) (json.RawMessage, error) {
	marker, e := evidenceChild(session, "clockReference"), evidenceChild(run, "clockReference")
	if err := sanityFields(marker, "required profileDigest specDigest maxEvidenceBytes", "DIRECT_CLOCK_REFERENCE_MARKER"); err != nil {
		return nil, err
	}
	if marker["required"] != true {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_MARKER")
	}
	if e == nil {
		return nil, errProtocolCompatibility
	}
	var original viewObject
	if json.Unmarshal(runRaw, &original) != nil {
		return nil, errProtocolCompatibility
	}
	samples, err := sanityExchanges(e, original["clockReference"])
	if err != nil {
		return nil, err
	}
	spec, binding := evidenceChild(e, "spec"), evidenceChild(e, "binding")
	digestOf := func(obj map[string]any) (string, error) {
		raw, err := jsJSON(obj)
		if err != nil {
			return "", err
		}
		return comparisonDigest(raw)
	}
	specDigest, err := digestOf(spec)
	if err != nil {
		return nil, err
	}
	if !evidenceFields(marker, map[string]any{"maxEvidenceBytes": 4*evidenceNumber(spec, "maxRawBytes") + 65536, "profileDigest": binding["profileDigest"], "specDigest": specDigest}) {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_MARKER")
	}
	profileDigest, err := digestOf(profile)
	if err != nil {
		return nil, err
	}
	expected := evidenceChild(profile, "clockReference")
	if marker["profileDigest"] != profileDigest || !reflect.DeepEqual(spec, expected["spec"]) {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_PROFILE")
	}
	if !sameClockField(binding, session, "sessionId") {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_SESSION")
	}
	if !sameClockField(binding, session, "runIdentity") {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_RUN")
	}
	direct := evidenceChild(session, "identityBefore")
	if direct["pid"] != e["callerPid"] {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_PID")
	}
	pre, post := samples[0], samples[1]
	identity := pre.identity
	rt, anchorRT := evidenceChild(session, "runtime"), evidenceChild(identity, "runtime")
	if identity["platform"] != rt["platform"] || anchorRT["version"] != rt["node"] || anchorRT["uv"] != rt["uv"] {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_RUNTIME")
	}
	if files := evidenceChild(rt, "files"); files != nil {
		exe := evidenceChild(files, "executable")
		if anchorRT["executableSha256"] != exe["sha256"] || anchorRT["executable"] != exe["reportedPath"] {
			return nil, directClockFault("DIRECT_CLOCK_REFERENCE_RUNTIME")
		}
	}
	if e["sourceOrigin"] == "linux-procfs" {
		ns := evidenceChild(direct, "namespaces")
		for _, pair := range [][2]any{{direct["bootId"], identity["bootId"]}, {direct["startTimeTicks"], identity["startTimeTicks"]}, {ns["time"], identity["timeNamespace"]}, {ns["time_for_children"], identity["timeForChildrenNamespace"]}, {direct["timeOffsets"], identity["timeOffsets"]}} {
			if pair[0] != nil && !reflect.DeepEqual(pair[0], pair[1]) {
				return nil, directClockFault("DIRECT_CLOCK_REFERENCE_IDENTITY")
			}
		}
	}
	boundary := func(i int, k string) float64 {
		p := phases[i].(map[string]any)
		return evidenceNumber(evidenceChild(evidenceChild(p, "clock"), k), "performanceMs")
	}
	if prep[0].Cmp(pre.anchor.before) > 0 || pre.anchor.after.Cmp(prep[1]) > 0 || finish[0].Cmp(post.anchor.before) > 0 || post.anchor.after.Cmp(finish[1]) > 0 || pre.anchor.performance > boundary(0, "start") || boundary(len(phases)-1, "end") > post.anchor.performance {
		return nil, directClockFault("DIRECT_CLOCK_REFERENCE_ENCLOSURE")
	}
	return orderedObjectJSON(map[string]any{"rawSanity": "passed", "sourceOrigin": e["sourceOrigin"], "verified": false, "hostAssociation": "unverified", "pendingGates": sanityPending, "performanceAccepted": false, "samples": []json.RawMessage{pre.summary, post.summary}}, "rawSanity sourceOrigin verified hostAssociation pendingGates performanceAccepted samples"), nil
}
