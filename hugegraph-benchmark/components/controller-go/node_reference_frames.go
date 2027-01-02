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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
)

var sanityPending = []any{"external-runtime-source-lock", "host-collector-namespace-binding", "predeclared-quality-thresholds"}
var sanityFrameKinds = [...]string{"init", "ready", "sample", "challenge", "anchor", "receipt", "sample", "challenge", "anchor", "receipt", "finish", "finished"}
var sanityFrameKeys = map[string]string{
	"init": "kind binding", "ready": "kind binding identity files", "sample": "kind binding stage",
	"challenge": "kind binding stage sequence nonce", "anchor": "kind binding stage sequence nonce anchor",
	"receipt": "kind binding stage sequence sentMonotonicNs receivedMonotonicNs challengeRaw responseRaw challengeSha256 responseSha256",
	"finish":  "kind binding", "finished": "kind binding identity files performanceAccepted",
}

// The reference protocol bounds nesting and forbids duplicate names even when
// their JSON escape spellings differ. Its receipts refer to the original bytes.
func sanityJSONKeys(d *json.Decoder, depth int) error {
	token, err := d.Token()
	if err != nil {
		return directClockFault("SR_INVALID_JSON")
	}
	delim, nested := token.(json.Delim)
	if !nested {
		return nil
	}
	if depth >= 32 {
		return directClockFault("SR_JSON_DEPTH")
	}
	var seen map[string]bool
	if delim == '{' {
		seen = make(map[string]bool)
	}
	for d.More() {
		if seen != nil {
			key, err := d.Token()
			if err != nil {
				return directClockFault("SR_INVALID_JSON")
			}
			name, ok := key.(string)
			if !ok {
				return directClockFault("SR_INVALID_JSON")
			}
			if seen[name] {
				return directClockFault("SR_DUPLICATE_JSON_KEY")
			}
			seen[name] = true
		}
		if err := sanityJSONKeys(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func parseSanityFrame(raw string) (map[string]any, error) {
	body := []byte(strings.TrimPrefix(raw, "\uFEFF"))
	if !json.Valid(body) {
		return nil, directClockFault("SR_INVALID_JSON")
	}
	var value any
	if json.Unmarshal(body, &value) != nil {
		return nil, directClockFault("SR_NONFINITE_JSON")
	}
	if unpairedJSONSurrogate(body) {
		return nil, errProtocolCompatibility
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := sanityJSONKeys(d, 0); err != nil {
		return nil, err
	}
	obj, _ := value.(map[string]any)
	if value == nil {
		return nil, errProtocolCompatibility
	}
	return obj, nil
}

func referenceFrameDigest(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

type sanityFrame struct {
	obj         map[string]any
	raw, digest string
}

func readSanityFrames(e map[string]any, evidenceRaw json.RawMessage) ([]sanityFrame, error) {
	if !evidenceFields(e, map[string]any{"schemaVersion": 1.0, "kind": "http-runner-sanity-raw", "status": "completed", "verified": false, "performanceAccepted": false, "failure": nil}) {
		return nil, directClockFault("SR_RAW_KIND")
	}
	spec, binding := evidenceChild(e, "spec"), evidenceChild(e, "binding")
	if err := sanitySpec(spec); err != nil {
		return nil, err
	}
	if err := sanityBinding(binding); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(e["pendingGates"], sanityPending) {
		return nil, directClockFault("SR_PENDING_GATES")
	}
	records, ok := e["frames"].([]any)
	if !ok && e["frames"] == nil {
		return nil, errProtocolCompatibility
	}
	if len(records) != 12 || !evidenceFields(e, map[string]any{"sourceOrigin": spec["sourceOrigin"], "partialStdout": "", "stderrBytes": 0.0, "stderrRetainedBytes": 0.0, "stderr": "", "stderrSha256": referenceFrameDigest("")}) {
		return nil, directClockFault("SR_RAW_FRAMES")
	}
	terminal := evidenceChild(e, "terminal")
	if terminal == nil {
		return nil, errProtocolCompatibility
	}
	if !evidenceFields(terminal, map[string]any{"closed": true, "stdoutEof": true, "stderrEof": true, "exitCode": 0.0, "signal": nil, "forced": false, "termSent": false, "killSent": false}) {
		return nil, directClockFault("SR_RAW_TERMINAL")
	}
	frames := make([]sanityFrame, len(records))
	total := 0
	for i, v := range records {
		f, _ := v.(map[string]any)
		raw, ok := f["raw"].(string)
		if !ok {
			return nil, errProtocolCompatibility
		}
		digest := referenceFrameDigest(raw)
		if float64(len(raw)) != evidenceNumber(f, "bytes") || float64(len(raw)) > evidenceNumber(spec, "maxFrameBytes") || digest != f["sha256"] || !strings.HasSuffix(raw, "\n") || strings.Contains(raw[:len(raw)-1], "\n") {
			return nil, directClockFault("SR_FRAME_DIGEST")
		}
		directions := [2]string{"node-to-python", "python-to-node"}
		if f["direction"] != directions[i%2] {
			return nil, directClockFault("SR_FRAME_DIRECTION")
		}
		if i%2 == 0 && f["writeCompleted"] != true {
			return nil, directClockFault("SR_FRAME_WRITE")
		}
		obj, err := parseSanityFrame(raw)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(obj["binding"], binding) {
			return nil, directClockFault("SR_FRAME_BINDING")
		}
		kind, _ := obj["kind"].(string)
		keys, ok := sanityFrameKeys[kind]
		if !ok {
			return nil, directClockFault("SR_FRAME_KIND")
		}
		if err := sanityFields(obj, keys, "SR_FRAME_FIELDS"); err != nil {
			return nil, err
		}
		total += len(raw)
		frames[i] = sanityFrame{obj, raw, digest}
	}
	normalized, err := reportInputJSON(evidenceRaw)
	if err != nil {
		return nil, err
	}
	limit := evidenceNumber(spec, "maxRawBytes")
	if float64(total) != e["wireBytes"] || float64(total) > limit || float64(len(normalized)) > 4*limit+65536 {
		return nil, directClockFault("SR_RAW_BYTE_BUDGET")
	}
	for i, f := range frames {
		if f.obj["kind"] != sanityFrameKinds[i] {
			return nil, directClockFault("SR_FRAME_SEQUENCE")
		}
	}
	return frames, nil
}
