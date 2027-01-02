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
	"errors"
	"unicode/utf8"
)

type calibrationFinishRequest struct {
	Key, ProviderRoot string
	Graph             bool
	Identity          json.RawMessage
	Probes            []calibrationProbe
}
type calibrationProbe struct {
	CaseID, RawDirectory string
	Rate                 int
	Runs                 json.RawMessage
}
type calibrationRecordRow struct {
	CaseID          string          `json:"caseId"`
	Rate            int             `json:"rate"`
	RawDirectory    string          `json:"rawDirectory"`
	RowsSHA256      string          `json:"rowsSha256"`
	Passed          bool            `json:"passed"`
	MaxDecodedBytes json.RawMessage `json:"maxDecodedBytes"`
}
type lightCalibrationRecord struct {
	Key                   string                 `json:"key"`
	Identity              json.RawMessage        `json:"identity"`
	Records               []calibrationRecordRow `json:"records"`
	ProviderSummary       json.RawMessage        `json:"providerSummary"`
	ProviderHealthy       bool                   `json:"providerHealthy"`
	ProviderRoot          string                 `json:"providerRoot"`
	ProviderSummarySHA256 string                 `json:"providerSummarySha256"`
	ProviderSamplesSHA256 string                 `json:"providerSamplesSha256"`
	Status                string                 `json:"status"`
	Reused                bool                   `json:"reused"`
	Scope                 string                 `json:"scope"`
	PerformanceAccepted   bool                   `json:"performanceAccepted"`
}
type providerSample struct{ Index, ElapsedMs, AverageCpuCores, EventLoopUtilization *float64 }
type calibrationProvider struct {
	Summary   json.RawMessage
	ErrorFree bool
	Samples   []providerSample
}

func (p calibrationProvider) healthy() bool {
	if !p.ErrorFree {
		return false
	}
	for _, s := range p.Samples {
		if s.Index != nil && *s.Index > 0 && s.ElapsedMs != nil && *s.ElapsedMs >= 500 {
			if s.AverageCpuCores == nil || *s.AverageCpuCores >= 0.8 || s.EventLoopUtilization == nil || *s.EventLoopUtilization >= 0.8 {
				return false
			}
		}
	}
	return true
}

// Ordinary provider files are JSON.stringify output. Keep the original
// summary's key order and route nonstandard JSON/coercions to the source reader.
func readCalibrationProvider(summary, samples []byte) (calibrationProvider, bool) {
	var facts calibrationProvider
	var meta map[string]any
	if !utf8.Valid(summary) || !utf8.Valid(samples) || json.Unmarshal(summary, &meta) != nil || meta == nil {
		return facts, false
	}
	facts.Summary = bytes.TrimSpace(summary)
	facts.ErrorFree = meta["status"] == "completed"
	if facts.ErrorFree {
		counts, ok := meta["errors"].(map[string]any)
		if !ok {
			return facts, false
		}
		for _, count := range counts {
			if count != float64(0) {
				facts.ErrorFree = false
				break
			}
		}
	}
	for _, line := range bytes.Split(bytes.Trim(samples, ecmaWhitespace), []byte{'\n'}) {
		if !json.Valid(line) {
			return facts, false
		}
		if !facts.ErrorFree {
			continue
		}
		var data map[string]any
		if json.Unmarshal(line, &data) != nil {
			return facts, false
		}
		index, iOK := data["index"].(float64)
		elapsed, eOK := data["elapsedMs"].(float64)
		cpu, cOK := data["averageCpuCores"].(float64)
		elu, uOK := data["eventLoopUtilization"].(float64)
		if !iOK || !eOK || !cOK || !uOK {
			return facts, false
		}
		facts.Samples = append(facts.Samples, providerSample{&index, &elapsed, &cpu, &elu})
	}
	return facts, true
}

func (p calibrationFinishRequest) finish(source calibrationSource) (*lightCalibrationRecord, error) {
	if len(p.Probes) != 2 {
		return nil, errors.New("Invalid calibration representative count")
	}
	summary, samples, err := readProviderEvidence(p.ProviderRoot)
	if err != nil {
		// The source reader parses the summary before opening samples. Keep
		// that diagnostic when a damaged attempt is missing both inputs.
		if summary != nil && (!utf8.Valid(summary) || !json.Valid(summary)) {
			var ack struct{}
			if readErr := source(map[string]any{"action": "parse-summary", "bytes": summary}, &ack); readErr != nil {
				return nil, readErr
			}
		}
		return nil, err
	}
	provider, ok := readCalibrationProvider(summary, samples)
	if !ok {
		if err = source(map[string]any{"action": "provider-source", "summary": summary, "samples": samples}, &provider); err != nil {
			return nil, err
		}
	}
	r := &lightCalibrationRecord{Key: p.Key, Identity: p.Identity, ProviderRoot: p.ProviderRoot, ProviderSummary: provider.Summary, ProviderHealthy: provider.healthy(), Status: "passed",
		Scope: "Loopback fixed-response driver checks at stated rates/shapes; no target-network, graph-validator or all-workload certification"}
	if p.Graph {
		r.Scope = "Loopback frozen graph parameter selection, semantic projection and trace checks at stated rates/shapes; no storage/network or all-case certification"
	}
	if !r.ProviderHealthy {
		r.Status = "limited"
	}
	for _, probe := range p.Probes {
		var rows []struct {
			throughputObservation
			DecodedBodyBytes struct{ Max json.RawMessage }
		}
		if err = json.Unmarshal(probe.Runs, &rows); err != nil {
			return nil, err
		}
		sum, err := source.digest(probe.Runs)
		if err != nil {
			return nil, err
		}
		rec := calibrationRecordRow{CaseID: probe.CaseID, Rate: probe.Rate, RawDirectory: probe.RawDirectory, RowsSHA256: sum, Passed: true}
		if len(rows) > 0 {
			rec.MaxDecodedBytes = rows[0].DecodedBodyBytes.Max
		}
		for _, row := range rows {
			if !row.health().Eligible {
				rec.Passed = false
				r.Status = "limited"
				break
			}
		}
		r.Records = append(r.Records, rec)
	}
	r.ProviderSummarySHA256, err = providerTextDigest(source, summary)
	if err != nil {
		return nil, err
	}
	r.ProviderSamplesSHA256, err = providerTextDigest(source, samples)
	return r, err
}
