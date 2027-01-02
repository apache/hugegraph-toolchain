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

import "encoding/json"

// Only phases from accepted, re-read stages may be associated with host/JVM
// attachments. Send compact clock facts so the observer never reopens a trace.
type diagnosticWindow struct {
	ID         json.RawMessage `json:"id,omitempty"`
	CaseID     json.RawMessage `json:"caseId,omitempty"`
	Stage      json.RawMessage `json:"stage,omitempty"`
	LoadID     json.RawMessage `json:"loadId,omitempty"`
	Repeat     json.RawMessage `json:"repeat,omitempty"`
	StartedAt  json.RawMessage `json:"startedAt,omitempty"`
	DurationMs float64         `json:"durationMs"`
	Phase      diagnosticPhase `json:"phase"`
}
type diagnosticPhase struct {
	Name  string `json:"name"`
	Start struct {
		Offset json.RawMessage `json:"sinceOriginMs,omitempty"`
	} `json:"start"`
}

func (s *reportStageReplay) diagnosticWindows() ([]diagnosticWindow, error) {
	windows := []diagnosticWindow{}
	for i, index := range s.Accepted {
		var stage struct{ Stage json.RawMessage }
		var a struct {
			Profile struct{ DurationMs, WarmupMs float64 }
			Runs    []struct {
				ID, CaseID, LoadID, Repeat json.RawMessage
				Diagnostics                struct{ StartedAt json.RawMessage }
				PhaseClock                 struct{ Phases []diagnosticPhase }
			}
		}
		if json.Unmarshal(s.Stages[index], &stage) != nil || json.Unmarshal(s.analyses[i], &a) != nil {
			return nil, errProtocolCompatibility
		}
		for _, r := range a.Runs {
			for _, phase := range r.PhaseClock.Phases {
				var duration float64
				switch phase.Name {
				case "measurement":
					duration = a.Profile.DurationMs
				case "warmup":
					duration = a.Profile.WarmupMs
				}
				if duration > 0 {
					windows = append(windows, diagnosticWindow{r.ID, r.CaseID, stage.Stage, r.LoadID, r.Repeat, r.Diagnostics.StartedAt, duration, phase})
					if len(windows) > 1000 {
						return windows, nil
					} // Enough to trigger the observer's input/work budget.
				}
			}
		}
	}
	return windows, nil
}
