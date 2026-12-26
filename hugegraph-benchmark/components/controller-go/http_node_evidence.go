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
	"errors"
	"sort"
)

func nodeRunnerSource(implementation map[string]any) (json.RawMessage, error) {
	files, _ := implementation["files"].([]any)
	var selected []map[string]any
	for _, v := range files {
		if v == nil {
			return nil, errProtocolCompatibility
		}
		f, _ := v.(map[string]any)
		switch f["file"] {
		case "runner.mjs", "trace-writer.mjs", "common.mjs", "direct-phase-clock.mjs", "runner-sanity.mjs":
			selected = append(selected, f)
		}
	}
	if len(selected) != 5 {
		return nil, nil
	}
	sort.SliceStable(selected, func(i, j int) bool { return selected[i]["file"].(string) < selected[j]["file"].(string) })
	raw, err := jsJSON(selected)
	if err != nil {
		return nil, err
	}
	digest, err := comparisonDigest(raw)
	if err != nil {
		return nil, err
	}
	return jsJSON(digest)
}

func verifyNodeWriter(run map[string]any, size int64) error {
	v, exists := run["traceWriter"]
	if !exists {
		return nil
	}
	const prefix = "HTTP_TRACE_WRITER: "
	w, _ := v.(map[string]any)
	if !evidenceFields(w, map[string]any{"mode": "async-bounded-v1", "complete": true}) {
		return errors.New(prefix + "missing completed writer receipt")
	}
	if _, exists := run["evidenceWriteMs"]; exists {
		return errors.New(prefix + "ambiguous synchronous and asynchronous cost metadata")
	}
	for _, k := range []string{"maximumPendingBytes", "peakPendingBytes", "enqueuedBytes", "persistedBytes", "records", "writeCalls"} {
		if !withinInt(w[k], 0, maxJSSafeInteger) {
			return errors.New(prefix + "invalid " + k)
		}
	}
	peak := evidenceNumber(w, "peakPendingBytes")
	if limit := evidenceNumber(w, "maximumPendingBytes"); limit > 1<<20 || peak > limit {
		return errors.New(prefix + "pending budget differs")
	}
	if w["enqueuedBytes"] != float64(size) || w["persistedBytes"] != float64(size) {
		return errors.New(prefix + "trace receipt accounting differs")
	}
	phases, ok := run["phases"].([]any)
	if !ok {
		return errProtocolCompatibility
	}
	var records float64
	for _, v := range phases {
		phase, ok := v.(map[string]any)
		if !ok {
			return errProtocolCompatibility
		}
		n, ok := phase["scheduled"].(float64)
		if !ok {
			return errProtocolCompatibility
		}
		records += n
	}
	if w["records"] != records {
		return errors.New(prefix + "trace receipt accounting differs")
	}
	if evidenceNumber(w, "writeCalls") < records || size != 0 && peak == 0 {
		return errors.New(prefix + "write receipt count differs")
	}
	for _, k := range []string{"serializationAndEnqueueMs", "asynchronousWriteWaitMs", "finalFlushWaitMs", "finalSyncMs"} {
		if !(evidenceNumber(w, k) >= 0) {
			return errors.New(prefix + "invalid " + k)
		}
	}
	return nil
}

type rawRunner struct {
	goHTTP     bool
	nodeSource json.RawMessage
}
