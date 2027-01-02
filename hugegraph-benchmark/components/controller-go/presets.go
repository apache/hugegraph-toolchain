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
	"fmt"
	"io"
)

type throughputSettings struct {
	MaxRequestsPerPhase int   `json:"maxRequestsPerPhase"`
	MaxTraceBytes       int64 `json:"maxTraceBytes"`
	MaxTotalTraceBytes  int64 `json:"maxTotalTraceBytes"`
	MinFreeBytes        int64 `json:"minFreeBytes"`
	windowSettings
	PlateauGain float64 `json:"plateauGain"`
}

func presetSettings(track, preset string) (throughputSettings, bool) {
	s := throughputSettings{MaxRequestsPerPhase: 1000000, MaxTraceBytes: 1 << 30,
		MaxTotalTraceBytes: 8 << 30, MinFreeBytes: 2 << 30, PlateauGain: 0.05}
	if track != "http" && track != "graph" {
		return s, false
	}
	switch preset {
	case "quick":
		s.Concurrency = []int{1, 4, 16}
		s.ExploreWarmupMs, s.ExploreDurationMs = 2000, 8000
		s.ConfirmWarmupMs, s.ConfirmDurationMs = 5000, 30000
		s.ConfirmRepeats = 1
		if track == "graph" {
			s.ExploreWarmupMs, s.ExploreDurationMs = 5000, 15000
			s.ConfirmDurationMs = 60000
		}
	case "standard":
		s.Concurrency = []int{1, 2, 4, 8, 16, 32}
		s.ExploreWarmupMs, s.ExploreDurationMs = 5000, 10000
		s.ConfirmWarmupMs, s.ConfirmDurationMs = 5000, 30000
		s.ConfirmRepeats, s.ConfirmNeighbors = 3, true
		if track == "graph" {
			s.ExploreWarmupMs, s.ExploreDurationMs = 10000, 20000
			s.ConfirmWarmupMs, s.ConfirmDurationMs = 15000, 60000
		}
	default:
		return s, false
	}
	return s, true
}

func writeSettings(args []string, r io.Reader, w io.Writer) error {
	out := json.NewEncoder(w)
	if len(args) == 0 {
		all := map[string]map[string]throughputSettings{}
		for _, track := range []string{"http", "graph"} {
			all[track] = map[string]throughputSettings{}
			for _, preset := range []string{"quick", "standard"} {
				all[track][preset], _ = presetSettings(track, preset)
			}
		}
		return out.Encode(all)
	}
	if len(args) != 2 {
		return fmt.Errorf("expected track and preset")
	}
	s, ok := presetSettings(args[0], args[1])
	if !ok {
		return fmt.Errorf("unknown track or preset")
	}
	// Override only supplied fields. In particular zero warmup and false neighbors are explicit settings.
	in := json.NewDecoder(r)
	in.DisallowUnknownFields()
	if err := in.Decode(&s); err != nil {
		return err
	}
	return out.Encode(s)
}
