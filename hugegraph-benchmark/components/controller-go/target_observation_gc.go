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
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"
)

var diagnosticRole = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
var gcPauseLine = regexp.MustCompile(`^\[([^\]]+)\](?:\[[^\]\n]*\])*[\s\v\p{Zs}\x{2028}\x{2029}\x{feff}]+GC\(([0-9]+)\) (Pause [^\n\r\x{2028}\x{2029}]+) ([0-9]+(?:\.[0-9]+)?)ms\r?\n$`)
var gcUnknown = regexp.MustCompile(`GC\([0-9]+\) Pause `)
var gcStart = regexp.MustCompile(`\[[^\]]*gc,start[^\]]*\]`)

type gcIdentity struct {
	role, id, title string
	end, duration   float64
}
type gcPause struct {
	Role     string  `json:"role"`
	ID       string  `json:"gcId"`
	Title    string  `json:"title"`
	Start    float64 `json:"start"`
	End      float64 `json:"end"`
	Duration float64 `json:"durationMs"`
	Path     string  `json:"path"`
	Offset   int     `json:"byteOffset"`
}
type gcLogSummary struct {
	Path     string `json:"path"`
	Role     string `json:"role"`
	Pauses   int    `json:"recognizedPauses"`
	Unknown  int    `json:"unknownPauseLines"`
	Verified bool   `json:"completeCaptureVerified"`
}
type gcObservations struct {
	pauses []gcPause
	logs   []gcLogSummary
	seen   map[gcIdentity]bool
}

func (gc *gcObservations) read(ctx context.Context, raw []byte, role, path string) error {
	summary := gcLogSummary{Path: path, Role: role}
	for offset := 0; offset < len(raw); {
		if err := ctx.Err(); err != nil {
			return err
		}
		data := raw[offset:]
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[:i+1]
		}
		if len(data) > 65536 {
			return observationError("GC line byte budget")
		}
		position := offset
		offset += len(data)
		if !gcUnknown.Match(data) {
			continue
		}
		m := gcPauseLine.FindStringSubmatch(string(data))
		if m == nil {
			if !gcStart.Match(data) {
				summary.Unknown++
			}
			continue
		}
		end, err := observationMillis(m[1])
		if err != nil {
			return err
		}
		duration, _ := strconv.ParseFloat(m[4], 64)
		if math.IsNaN(end) || duration > 86400000 {
			summary.Unknown++
			continue
		}
		identity := gcIdentity{role, m[2], m[3], end, duration}
		if gc.seen[identity] {
			return observationError("duplicate pause in provided logs")
		}
		gc.seen[identity] = true
		gc.pauses = append(gc.pauses, gcPause{role, m[2], m[3], end - duration, end, duration, path, position})
		summary.Pauses++
		if len(gc.pauses) > 100000 {
			return observationError("GC event count budget")
		}
	}
	gc.logs = append(gc.logs, summary)
	return nil
}
func (gc *gcObservations) overlap(start, end float64) json.RawMessage {
	examples := []gcPause{}
	count, sum := 0, 0.0
	for _, p := range gc.pauses {
		if p.Start < end && p.End > start {
			count++
			sum += max(0, min(end, p.End)-max(start, p.Start))
			if len(examples) < 8 {
				examples = append(examples, p)
			}
		}
	}
	result := map[string]any{"status": "unavailable", "loggedPauses": nil, "loggedPauseOverlapMs": nil, "examples": examples, "omittedExamples": max(0, count-8), "completeCaptureVerified": false}
	if len(gc.logs) > 0 {
		result["status"] = "provided-log-events-only"
		result["loggedPauses"] = count
		result["loggedPauseOverlapMs"] = sum
	}
	return orderedObjectJSON(result, "status loggedPauses loggedPauseOverlapMs examples omittedExamples completeCaptureVerified")
}

func isoObservationTime(ms float64) string {
	t := time.UnixMilli(int64(ms)).UTC()
	year := fmt.Sprintf("%04d", t.Year())
	if t.Year() < 0 || t.Year() > 9999 {
		year = fmt.Sprintf("%+07d", t.Year())
	}
	return year + t.Format("-01-02T15:04:05.000Z")
}
func observationSummary(ctx context.Context, windows []diagnosticWindow, host []hostObservation, gc gcObservations, gap float64, manifest, plan string) (json.RawMessage, error) {
	if len(windows)*(len(host)+len(gc.pauses)) > 50000000 {
		return nil, observationError("window association work budget")
	}
	rows := make([]json.RawMessage, 0, len(windows))
	for _, w := range windows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start, err := observationMillis(reportInputString(w.StartedAt))
		if err != nil {
			return nil, err
		}
		row := newGraphState()
		for _, f := range []struct {
			k string
			v json.RawMessage
		}{{"id", w.ID}, {"caseId", w.CaseID}, {"stage", w.Stage}} {
			if f.v != nil {
				row.set(f.k, f.v)
			}
		}
		var offset *float64
		if err := json.Unmarshal(w.Phase.Start.Offset, &offset); err != nil {
			offset = nil
		}
		if math.IsNaN(start) || offset == nil || *offset < 0 || !(w.DurationMs > 0) {
			row.set("phase", w.Phase.Name)
			row.set("status", "unknown")
			row.set("reason", "raw-wall-clock-window-unavailable")
		} else {
			start += *offset
			end := start + w.DurationMs
			if math.Abs(start) > 8.64e15 || math.Abs(end) > 8.64e15 {
				return nil, errProtocolCompatibility
			}
			if w.LoadID != nil {
				row.set("loadId", w.LoadID)
			}
			if w.Repeat != nil {
				row.set("repeat", w.Repeat)
			}
			row.set("phase", w.Phase.Name)
			row.set("status", "wall-clock-diagnostic-only")
			row.set("start", isoObservationTime(start))
			row.set("end", isoObservationTime(end))
			row.set("swap", swapObservation(host, start, end, gap))
			row.set("gc", gc.overlap(start, end))
		}
		rows = append(rows, row.wire())
	}
	return orderedObjectJSON(map[string]any{
		"schemaVersion": 1, "kind": "throughput-target-diagnostics-result", "manifestSha256": manifest, "planSha256": plan,
		"association":    "approximate-wall-clock; Go startedAt is not an exact clock-origin anchor; host/JVM association and clock error are unverified",
		"targetIdentity": "operator-supplied-unverified", "sampleCount": len(host), "logs": gc.logs, "rows": rows,
		"scope":               "Diagnostics only. Logged overlap sums process-role pauses, which may overlap each other. No causal attribution, zero-GC claim, automatic point exclusion or formal environment acceptance.",
		"performanceAccepted": false, "archive": "target-diagnostics/manifest.json",
	}, "schemaVersion kind manifestSha256 planSha256 association targetIdentity sampleCount logs rows scope performanceAccepted archive"), nil
}
