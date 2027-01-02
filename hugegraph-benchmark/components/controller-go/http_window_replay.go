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
	"math"
)

// A diagnostic subscribes to validated trace records during the ordinary
// evidence pass. No second scan and no externally supplied "verified" rows.
func (w *archiveWindows) attach(p *tracePhase) {
	switch w.mode {
	case "driver-cost":
		p.cost = &driverPhaseCost{}
	case "completion-windows":
		if p.name != "measurement" {
			return
		}
		if p.duration < 1 || p.duration > 300000 || math.Trunc(p.duration) != p.duration || p.elapsed < 0 {
			w.problem = errors.New("HTTP_COMPLETION_WINDOWS: invalid measurement duration")
			return
		}
		n := int(math.Ceil(p.duration / float64(w.policy.Width)))
		w.buckets += n + 1
		if w.buckets > 20000 {
			w.problem = errors.New("HTTP_COMPLETION_WINDOWS: combined window budget exceeded")
			return
		}
		p.completion = &completionPhase{width: float64(w.policy.Width), duration: p.duration, windows: make([]completionBucket, n+1)}
	default:
		p.windows = newArrivalPhase(p, w.policy.Width)
		p.windows.detailed = w.mode == "phase-windows"
		if w.completion != nil {
			w.completion.attach(p)
			if w.completion.problem != nil {
				w.problem = w.completion.problem
			}
		}
	}
}
func (p *tracePhase) addDiagnostics(sample traceSample) {
	if p.windows != nil {
		p.windows.add(sample)
	}
	if p.completion != nil {
		p.completion.add(sample)
	}
	if p.cost != nil {
		p.cost.add(sample)
	}
}

func (w *archiveWindows) diagnosticRow(names []string, phases map[string]*tracePhase, src, analysis json.RawMessage) error {
	var raw, row viewObject
	if json.Unmarshal(src, &raw) != nil || json.Unmarshal(analysis, &row) != nil {
		return errProtocolCompatibility
	}
	var saved []viewObject
	if json.Unmarshal(raw["phases"], &saved) != nil || len(saved) != len(names) {
		return errProtocolCompatibility
	}
	record := newGraphState()
	raw.copyTo(record, "id caseId loadId repeat")
	var parts []json.RawMessage
	count := 0
	for i, name := range names {
		p := phases[name]
		count += p.Scheduled
		var part json.RawMessage
		var err error
		switch w.mode {
		case "phase-windows":
			p.windows.source = saved[i]
			part, err = p.windows.report(w.policy, p)
		case "driver-cost":
			part, err = p.cost.report(p)
		}
		if err != nil {
			return err
		}
		if part != nil {
			parts = append(parts, part)
		}
	}
	w.records += count
	switch w.mode {
	case "phase-windows":
		record.set("phases", parts)
	case "driver-cost":
		record.set("phases", parts)
		if err := driverTraceProduction(record, raw, src, count); err != nil {
			return err
		}
		record.set("qualityIssues", row["issues"])
	case "completion-windows":
		if w.records > 500000 {
			return errors.New("HTTP_COMPLETION_WINDOWS: trace record budget exceeded")
		}
		p := phases["measurement"]
		if p == nil || p.completion == nil {
			return errors.New("HTTP_COMPLETION_WINDOWS: measurement phase unavailable")
		}
		if err := p.completion.report(w.policy, p, record); err != nil {
			return err
		}
		record.set("qualityIssues", row["issues"])
		record.set("driverWholePhaseIncludingDrain", row["driver"])
	}
	wire, err := reportInputJSON(record.wire())
	if err != nil {
		return err
	}
	w.runs = append(w.runs, wire)
	if w.completion != nil {
		return w.completion.diagnosticRow(names, phases, src, analysis)
	}
	return nil
}
