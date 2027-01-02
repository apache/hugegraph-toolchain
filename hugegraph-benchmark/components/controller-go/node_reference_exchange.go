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
	"maps"
	"math/big"
	"reflect"
	"strings"
)

// Compare the archived source inventory without opening any recorded path.
func sanitySources(e, first, last map[string]any, origin string) (string, error) {
	clients, ok := e["clientSources"].([]any)
	names := [...]string{"runner-sanity.mjs", "phase-clock-reference.py", "clock-correlation.mjs"}
	if !ok || len(clients) != len(names) {
		return "", directClockFault("SR_CLIENT_SOURCE_INVENTORY")
	}
	for _, v := range clients {
		f, _ := v.(map[string]any)
		if err := sanityFile(f, true); err != nil {
			return "", err
		}
	}
	for i, v := range clients {
		path := v.(map[string]any)["path"].(string)
		if path[strings.LastIndex(path, "/")+1:] != names[i] {
			return "", directClockFault("SR_CLIENT_SOURCE_INVENTORY")
		}
	}
	start, end := evidenceChild(first, "identity"), evidenceChild(last, "identity")
	for _, id := range []map[string]any{start, end} {
		if err := sanityReferenceIdentity(id, origin); err != nil {
			return "", err
		}
	}
	a, b := maps.Clone(start), maps.Clone(end)
	delete(a, "statRaw")
	delete(b, "statRaw")
	if !reflect.DeepEqual(a, b) {
		return "", directClockFault("SR_REFERENCE_IDENTITY_DRIFT")
	}
	if start["pid"] != e["peerPid"] || start["parentPid"] != e["callerPid"] {
		return "", directClockFault("SR_REFERENCE_PARENT")
	}
	files, ok := first["files"].([]any)
	if !ok && first["files"] == nil {
		return "", errProtocolCompatibility
	}
	if len(files) != 2 {
		return "", directClockFault("SR_REFERENCE_FILES")
	}
	for _, v := range files {
		f, _ := v.(map[string]any)
		if f == nil {
			return "", errProtocolCompatibility
		}
		if !matchesString(digestPattern, f["sha256"]) {
			return "", directClockFault("SR_REFERENCE_FILES")
		}
	}
	bare := make([]any, 0, len(files))
	for _, v := range files {
		f := v.(map[string]any)
		if err := sanityFile(f, true); err != nil {
			return "", err
		}
		copy := maps.Clone(f)
		delete(copy, "sha256")
		bare = append(bare, copy)
	}
	if !reflect.DeepEqual(files[0], clients[1]) {
		return "", directClockFault("SR_REFERENCE_SOURCE_BINDING")
	}
	if start["platform"] == "linux" && files[1].(map[string]any)["path"] != "/proc/self/exe" {
		return "", directClockFault("SR_REFERENCE_EXECUTABLE_BINDING")
	}
	after, ok := last["files"].([]any)
	if !ok {
		return "", errProtocolCompatibility
	}
	for _, v := range after {
		f, _ := v.(map[string]any)
		if err := sanityFile(f, false); err != nil {
			return "", err
		}
	}
	if !reflect.DeepEqual(bare, after) {
		return "", directClockFault("SR_REFERENCE_FILE_DRIFT")
	}
	return clients[2].(map[string]any)["sha256"].(string), nil
}

type sanityExchange struct {
	sent, received *big.Int
	anchor         nodeBoundary
	identity       map[string]any
	summary        json.RawMessage
}

func readSanityExchange(frames []sanityFrame, i int, e map[string]any, origin, component string) (sanityExchange, error) {
	var x sanityExchange
	stage := [2]string{"pre", "post"}[i]
	base := 2 + 4*i
	challenge, response, receipt := frames[base+1], frames[base+2], frames[base+3].obj
	for j, f := range frames[base : base+4] {
		if f.obj["stage"] != stage || j > 0 && f.obj["sequence"] != float64(i) {
			return x, directClockFault("SR_EXCHANGE_BINDING")
		}
	}
	nonce := challenge.obj["nonce"]
	if !matchesString(processNonce, nonce) || response.obj["nonce"] != nonce {
		return x, directClockFault("SR_EXCHANGE_BINDING")
	}
	if receipt["challengeRaw"] != challenge.raw {
		return x, directClockFault("SR_CHALLENGE_RAW")
	}
	if receipt["responseRaw"] != response.raw {
		return x, directClockFault("SR_RESPONSE_RAW")
	}
	if receipt["challengeSha256"] != challenge.digest || receipt["responseSha256"] != response.digest {
		return x, directClockFault("SR_RECEIPT_DIGEST")
	}
	anchor := evidenceChild(response.obj, "anchor")
	if anchor == nil {
		return x, errProtocolCompatibility
	}
	x.anchor.performance = evidenceNumber(anchor, "performanceMs")
	if !evidenceFields(anchor, map[string]any{"kind": "http-clock-anchor", "schemaVersion": 1.0, "sessionId": evidenceChild(e, "binding")["sessionId"], "sequence": float64(i), "nonce": nonce}) || !(x.anchor.performance >= 0) {
		return x, directClockFault("SR_ANCHOR_BINDING")
	}
	x.identity = evidenceChild(anchor, "identityBefore")
	after := evidenceChild(anchor, "identityAfter")
	for _, id := range []map[string]any{x.identity, after} {
		if err := sanityNodeIdentity(id, origin, component); err != nil {
			return x, err
		}
	}
	if !reflect.DeepEqual(x.identity, after) {
		return x, directClockFault("SR_NODE_IDENTITY_DRIFT")
	}
	if x.identity["pid"] != e["callerPid"] {
		return x, directClockFault("SR_ACTUAL_CALLER")
	}
	var err error
	if x.sent, err = sanityUint(receipt["sentMonotonicNs"]); err != nil {
		return x, err
	}
	if x.received, err = sanityUint(receipt["receivedMonotonicNs"]); err != nil {
		return x, err
	}
	if x.anchor.before, err = sanityUint(anchor["hrtimeBeforeNs"]); err != nil {
		return x, err
	}
	if x.anchor.after, err = sanityUint(anchor["hrtimeAfterNs"]); err != nil {
		return x, err
	}
	if x.sent.Cmp(x.received) > 0 || x.anchor.before.Cmp(x.anchor.after) > 0 {
		return x, directClockFault("SR_EXCHANGE_TIME_ORDER")
	}
	var contained any
	if origin == "linux-procfs" {
		ref := evidenceChild(frames[1].obj, "identity")
		for _, k := range []string{"bootId", "timeNamespace", "timeForChildrenNamespace", "timeOffsets"} {
			if !sameClockField(x.identity, ref, k) {
				return x, directClockFault("SR_PEER_NAMESPACE_MISMATCH")
			}
		}
		if x.sent.Cmp(x.anchor.before) > 0 || x.anchor.after.Cmp(x.received) > 0 {
			return x, directClockFault("SR_OBSERVED_CLOCK_INCOMPATIBLE")
		}
		contained = true
	}
	x.summary = orderedObjectJSON(map[string]any{"stage": stage, "roundTripNs": new(big.Int).Sub(x.received, x.sent).String(), "localBracketNs": new(big.Int).Sub(x.anchor.after, x.anchor.before).String(), "observedContainment": contained}, "stage roundTripNs localBracketNs observedContainment")
	return x, nil
}

func sanityExchanges(e map[string]any, raw json.RawMessage) ([2]sanityExchange, error) {
	var samples [2]sanityExchange
	frames, err := readSanityFrames(e, raw)
	if err != nil {
		return samples, err
	}
	origin := e["sourceOrigin"].(string)
	component, err := sanitySources(e, frames[1].obj, frames[11].obj, origin)
	if err != nil {
		return samples, err
	}
	for i := range samples {
		samples[i], err = readSanityExchange(frames, i, e, origin, component)
		if err != nil {
			return samples, err
		}
	}
	pre, post := samples[0], samples[1]
	if !reflect.DeepEqual(pre.identity, post.identity) {
		return samples, directClockFault("SR_NODE_IDENTITY_DRIFT")
	}
	if frames[3].obj["nonce"] == frames[7].obj["nonce"] {
		return samples, directClockFault("SR_NONCE_REUSE")
	}
	if pre.received.Cmp(post.sent) > 0 || pre.anchor.after.Cmp(post.anchor.before) > 0 || pre.anchor.performance > post.anchor.performance {
		return samples, directClockFault("SR_PRE_POST_ORDER")
	}
	return samples, nil
}
