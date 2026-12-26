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
	"encoding/json"
	"strconv"
)

// This recognizes only the compact success record emitted by http-go's Record
// for a fixed HTTP case. Every field still goes through the common trace checks.
// Graph records, other serializations and mismatches use the full JSON reader.
type compactHTTPRecord struct {
	sample traceSample
	checks []byte
}

func newCompactHTTPRecord(plan traceRequest) *compactHTTPRecord {
	if !plan.Go || plan.Pool != nil {
		return nil
	}
	type check struct {
		Present bool   `json:"present"`
		SHA256  string `json:"sha256"`
	}
	checks := make([]check, 0, len(plan.Checks))
	values := make([]any, 0, len(plan.Checks))
	for _, digest := range plan.Checks {
		if !lowerHexDigest(digest) {
			return nil
		}
		checks = append(checks, check{true, digest})
		values = append(values, map[string]any{"present": true, "sha256": digest})
	}
	encoded, _ := json.Marshal(checks)
	return &compactHTTPRecord{traceSample{"schemaVersion": 2.0, "engine": "go-http-v1", "completeResponse": true, "outcome": "ok", "checkDigests": values}, encoded}
}

type compactFieldCursor []byte

func (c *compactFieldCursor) take(prefix string) bool {
	if !bytes.HasPrefix(*c, []byte(prefix)) {
		return false
	}
	*c = (*c)[len(prefix):]
	return true
}

// Accept a positive JSON decimal or zero. A different number spelling is
// handled by encoding/json. The caller consumes the following delimiter.
func (c *compactFieldCursor) number() (float64, bool) {
	raw := *c
	n := 0
	for n < len(raw) && raw[n] >= '0' && raw[n] <= '9' {
		n++
	}
	if n == 0 || (n > 1 && raw[0] == '0') {
		return 0, false
	}
	if n < len(raw) && raw[n] == '.' {
		n++
		start := n
		for n < len(raw) && raw[n] >= '0' && raw[n] <= '9' {
			n++
		}
		if n == start {
			return 0, false
		}
	}
	v, e := strconv.ParseFloat(string(raw[:n]), 64)
	if e != nil {
		return 0, false
	}
	*c = raw[n:]
	return v, true
}

var compactTimings = []struct {
	prefix, key string
	nullable    bool
}{
	{`,"sequence":`, "sequence", false}, {`,"scheduledMs":`, "scheduledMs", false},
	{`,"sentMs":`, "sentMs", false}, {`,"socketMs":`, "socketMs", true}, {`,"endMs":`, "endMs", false},
	{`,"validationMs":`, "validationMs", false}, {`,"decodeMs":`, "decodeMs", true}, {`,"decodedBytes":`, "decodedBytes", false},
}

func (r *compactHTTPRecord) read(line []byte) bool {
	c := compactFieldCursor(line)
	if !c.take(`{"schemaVersion":2,"engine":"go-http-v1","phase":`) {
		return false
	}
	switch {
	case c.take(`"measurement"`):
		r.sample["phase"] = "measurement"
	case c.take(`"warmup"`):
		r.sample["phase"] = "warmup"
	default:
		return false
	}
	for _, field := range compactTimings {
		if !c.take(field.prefix) {
			return false
		}
		if field.nullable && c.take("null") {
			r.sample[field.key] = nil
			continue
		}
		v, ok := c.number()
		if !ok {
			return false
		}
		r.sample[field.key] = v
	}
	switch {
	case c.take(`,"responseEncoding":"identity","bytes":`):
		r.sample["responseEncoding"] = "identity"
	case c.take(`,"responseEncoding":"gzip","bytes":`):
		r.sample["responseEncoding"] = "gzip"
	default:
		return false
	}
	size, ok := c.number()
	if !ok || !c.take(`,"status":`) {
		return false
	}
	r.sample["bytes"] = size
	status, ok := c.number()
	if !ok || !c.take(`,"bodySha256":"`) || len(c) < 64 {
		return false
	}
	r.sample["status"] = status
	// Only pass plain ASCII hex to the common validator. An escape or quote
	// inside a would-be digest must go through JSON string decoding.
	digest := c[:64]
	if !lowerHexDigest(digest) {
		return false
	}
	r.sample["bodySha256"] = string(digest)
	c = c[64:]
	if !c.take(`","checkDigests":`) || !bytes.HasPrefix(c, r.checks) {
		return false
	}
	c = c[len(r.checks):]
	if !c.take(`,"completeResponse":true,"reusedSocket":`) || !(c.take("true") || c.take("false") || c.take("null")) {
		return false
	}
	switch {
	case c.take(`,"late":false`):
		r.sample["late"] = false
	case c.take(`,"late":true`):
		r.sample["late"] = true
	default:
		return false
	}
	return bytes.Equal(c, []byte(`,"outcome":"ok"}`))
}

func lowerHexDigest[T ~string | ~[]byte](v T) bool {
	if len(v) != 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
