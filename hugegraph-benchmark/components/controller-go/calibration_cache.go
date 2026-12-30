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
	"io"
	"os"
	"path/filepath"
	"reflect"
	"unicode/utf8"
)

type calibrationSource func(step, dest any) error

func (s calibrationSource) digest(raw json.RawMessage) (string, error) {
	return sourceValueDigest(raw, func(step planSourceStep, dest any) error { return s(step, dest) })
}

type calibrationRepresentative struct {
	CaseID string `json:"caseId"`
	Rate   int    `json:"rate"`
}
type calibrationCacheRequest struct {
	File, Key       string
	Identity, Graph json.RawMessage
	Representatives []calibrationRepresentative
}
type calibrationReplay struct {
	WarmupMs, DurationMs, Rate int
	CaseIDs                    []string
	Runs, Graph                json.RawMessage
	TraversalSource            string
}

// The analyzer authenticates the retained run independently. Reuse is decided
// only after both of its original representatives and the provider files agree.
func (p calibrationCacheRequest) check(source calibrationSource) (json.RawMessage, error) {
	raw, err := configFile(p.File, 1<<20)
	var c map[string]any
	needsSource := errors.Is(err, errProtocolCompatibility)
	if err == nil {
		needsSource = json.Unmarshal(raw, &c) != nil || c == nil
		// The original Zod record omits a top-level prototype setter.
		if _, present := c["__proto__"]; present {
			needsSource = true
		}
	}
	if needsSource {
		if err = source(map[string]string{"action": "read-cache"}, &raw); err != nil {
			return nil, err
		}
		c = nil
		err = json.Unmarshal(raw, &c)
	}
	if err != nil {
		return nil, err
	}
	cached, err := readGraphState(raw)
	if err != nil {
		return nil, err
	}
	if c["key"] != p.Key {
		return nil, errors.New("cache identity/status")
	}
	digest := source.digest
	equalDigest := func(a, b json.RawMessage) (bool, error) {
		x, err := digest(a)
		if err != nil {
			return false, err
		}
		y, err := digest(b)
		return x == y, err
	}
	same, err := equalDigest(cached.get("identity"), p.Identity)
	if err != nil {
		return nil, err
	}
	if !same || (c["status"] != "passed" && c["status"] != "limited") {
		return nil, errors.New("cache identity/status")
	}
	records, _ := c["records"].([]any)
	if len(records) != 2 || len(p.Representatives) != 2 || !jsTruthy(c["providerRoot"]) {
		return nil, errors.New("cache coverage missing")
	}
	var identity struct{ TraversalSource string }
	if err := json.Unmarshal(p.Identity, &identity); err != nil {
		return nil, err
	}
	for i, item := range records {
		if item == nil {
			// Let the source runtime describe the failed property access.
			var unused string
			if err := source(map[string]any{"action": "record-id", "record": item}, &unused); err != nil {
				return nil, err
			}
			return nil, errors.New("cache coverage changed")
		}
		rec, _ := item.(map[string]any)
		expected := p.Representatives[i]
		if rec["caseId"] != expected.CaseID || rec["rate"] != float64(expected.Rate) {
			return nil, errors.New("cache coverage changed")
		}
		step := map[string]any{"action": "analyze"}
		if dir, present := rec["rawDirectory"]; present {
			step["directory"] = dir
		}
		var replay calibrationReplay
		if err = source(step, &replay); err != nil {
			return nil, err
		}
		var rows []struct {
			throughputObservation
			DecodedBodyBytes map[string]any
		}
		if replay.TraversalSource != identity.TraversalSource {
			return nil, errors.New("cache traversal source differs")
		}
		if replay.WarmupMs != 10000 || replay.DurationMs != 30000 || replay.Rate != expected.Rate || len(replay.CaseIDs) != 1 || replay.CaseIDs[0] != expected.CaseID || json.Unmarshal(replay.Runs, &rows) != nil || len(rows) != 1 {
			return nil, errors.New("cache raw verification")
		}
		sum, err := digest(replay.Runs)
		if err != nil {
			return nil, err
		}
		if sum != rec["rowsSha256"] || jsTruthy(rec["passed"]) != rows[0].health().Eligible {
			return nil, errors.New("cache raw verification")
		}
		if len(p.Graph) != 0 {
			cachedMax, hasCached := rec["maxDecodedBytes"]
			maxBytes, hasMax := rows[0].DecodedBodyBytes["max"]
			if hasCached != hasMax || !reflect.DeepEqual(cachedMax, maxBytes) {
				return nil, errors.New("cache raw verification")
			}
			same, err = equalDigest(replay.Graph, p.Graph)
			if err != nil {
				return nil, err
			}
			if !same {
				return nil, errors.New("cache raw verification")
			}
		}
	}
	root, ok := c["providerRoot"].(string)
	if !ok {
		// Preserve path.join's error for old malformed, truthy path values.
		if err = source(map[string]any{"action": "provider-path", "root": c["providerRoot"]}, &root); err != nil {
			return nil, err
		}
	}
	summary, samples, err := readProviderEvidence(root)
	if err != nil {
		return nil, err
	}
	// The historical hash covers the JSON string of the UTF-8 text, including
	// its trailing newline, rather than just the bytes of the provider file.
	for _, file := range []struct {
		raw  []byte
		want any
	}{{summary, c["providerSummarySha256"]}, {samples, c["providerSamplesSha256"]}} {
		sum, err := providerTextDigest(source, file.raw)
		if err != nil {
			return nil, err
		}
		if sum != file.want {
			return nil, errors.New("cache provider evidence changed")
		}
	}
	cached.set("reused", true)
	return cached.wire(), nil
}

func providerTextDigest(source calibrationSource, raw []byte) (string, error) {
	if utf8.Valid(raw) {
		return valueDigest(string(raw))
	}
	var sum string
	err := source(map[string]any{"action": "digest-text", "bytes": raw}, &sum)
	return sum, err
}

func readProviderEvidence(root string) ([]byte, []byte, error) {
	dir := filepath.Join(root, "provider")
	summary, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		return nil, nil, err
	}
	samples, err := os.ReadFile(filepath.Join(dir, "samples.ndjson"))
	return summary, samples, err
}

func calibrationProtocol(input io.Reader, output io.Writer, finish bool) error {
	in, out := json.NewDecoder(input), json.NewEncoder(output)
	out.SetEscapeHTML(false)
	source := calibrationSource(func(step, dest any) error {
		if err := out.Encode(step); err != nil {
			return err
		}
		return in.Decode(dest)
	})
	var record any
	var err error
	if finish {
		var request calibrationFinishRequest
		if err = in.Decode(&request); err == nil {
			record, err = request.finish(source)
		}
	} else {
		var request calibrationCacheRequest
		if err = in.Decode(&request); err == nil {
			record, err = request.check(source)
		}
	}
	var file *os.PathError
	var config *configProblem
	switch {
	case err == nil:
		return out.Encode(map[string]any{"action": "done", "result": record})
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrClosedPipe):
		return err
	case errors.As(err, &file):
		return out.Encode(map[string]any{"action": "file-error", "fault": artifactIO(file.Op, file.Path, file.Err)})
	case errors.As(err, &config):
		return out.Encode(map[string]any{"action": "error", "code": config.Code, "message": config.Message, "exitCode": config.ExitCode})
	default:
		return out.Encode(map[string]any{"action": "error", "code": "THROUGHPUT_CACHE", "message": err.Error(), "exitCode": 2})
	}
}
