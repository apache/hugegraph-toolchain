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
	"io"
	"path/filepath"
)

type analysisFrame struct {
	Action, ID string
	Settings   json.RawMessage
}

// A closed input cancels ongoing hashing even if the caller disappears in the
// middle of a large trace. Frames are processed sequentially within one raw root.
func rawHTTPAnalysisCommand(directory string, input io.Reader, output io.Writer) int {
	root, err := filepath.EvalSymlinks(directory)
	if err != nil || !filepath.IsAbs(root) {
		return 6
	}
	in, out := json.NewDecoder(input), json.NewEncoder(output)
	out.SetEscapeHTML(false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames := make(chan analysisFrame)
	go func() {
		defer close(frames)
		defer cancel()
		for {
			var frame analysisFrame
			if in.Decode(&frame) != nil {
				return
			}
			select {
			case frames <- frame:
			case <-ctx.Done():
				return
			}
		}
	}()
	var inventory *rawInventoryReply
	var records runEvidenceReader
	for frame := range frames {
		var result any
		switch frame.Action {
		case "inventory":
			if inventory != nil {
				return 6
			}
			inv := readRawHTTPInventory(ctx, root)
			result = &inv
			inventory = &inv
			records = runEvidenceReader{root: root, inventory: &inv}
		case "trace":
			if inventory == nil {
				return 6
			}
			fact, ok := inventory.members["traces/"+frame.ID+".ndjson"]
			if !ok || !httpTraceID.MatchString(frame.ID) {
				return 6
			}
			result = reduceHTTPTrace(ctx, root, frame.ID, fact, frame.Settings, nil)
		case "analyze-go", "replay":
			if inventory == nil {
				return 6
			}
			data, err := records.replayStage(ctx, frame.Action == "analyze-go")
			var clockFault directClockFault
			switch {
			case errors.Is(err, errProtocolCompatibility):
				result = map[string]any{"handled": false}
			case errors.As(err, &clockFault):
				result = map[string]any{"handled": true, "problem": clockFault.Error(), "code": clockFault.Error()}
			case err != nil:
				result = bundleFailure(err.Error())
			default:
				result = map[string]any{"handled": true, "data": data}
			}
		case "target":
			if inventory == nil {
				return 6
			}
			result = bundleReadFailure(records.target(ctx))
		case "registration", "suite":
			if inventory == nil {
				return 6
			}
			if frame.Action == "registration" {
				result = records.registration(ctx)
			} else {
				result = records.suite(ctx)
			}
		case "probe":
			if inventory == nil {
				return 6
			}
			result = records.probe(ctx, frame.ID, frame.Settings)
		case "go-rows":
			if inventory == nil {
				return 6
			}
			var used int64
			if json.Unmarshal(frame.Settings, &used) != nil || used < 0 {
				return 6
			}
			rows, err := records.replayRows(ctx, used, rawRunner{goHTTP: true})
			switch {
			case errors.Is(err, errProtocolCompatibility):
				result = map[string]any{"handled": false}
			case err != nil:
				result = bundleFailure(err.Error())
			default:
				result = map[string]any{"handled": true, "data": rows}
			}
		case "node-clock":
			if inventory == nil {
				return 6
			}
			result = records.nodeClockRecord(ctx, frame.ID)
		case "run-evidence":
			if inventory == nil {
				return 6
			}
			result = records.run(ctx, frame.ID)
		case "summary":
			if inventory == nil {
				return 6
			}
			result = summarizeRawHTTP(frame.Settings, inventory.execution)
		default:
			return 6
		}
		if ctx.Err() != nil {
			return 0
		}
		if err := out.Encode(result); err != nil {
			return 6
		}
	}
	return 0
}
