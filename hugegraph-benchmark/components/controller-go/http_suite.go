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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type suiteAnswer struct {
	data    json.RawMessage
	ID      string `json:"id"`
	SHA     string `json:"canonicalSha256"`
	Bytes   int    `json:"resultDataCanonicalBytes"`
	Rows    int    `json:"resultRows"`
	Payload *int   `json:"payloadUtf8Bytes"`
}
type suiteCheck struct {
	Pointer string `json:"pointer"`
	Equals  int    `json:"equals,omitempty"`
	Digest  string `json:"canonicalSha256,omitempty"`
}
type suiteCase struct {
	ID     string          `json:"id"`
	Body   json.RawMessage `json:"body"`
	Status int             `json:"expectedStatus"`
	Checks []suiteCheck    `json:"checks"`
}

var httpTraversalSource = regexp.MustCompile(`^__g_[A-Za-z0-9_]+-[A-Za-z0-9_]+$`)

func validHTTPSource(source string) bool {
	return len(source) <= 128 && httpTraversalSource.MatchString(source)
}

// Bind only the transport alias. Keep the locked catalog, scripts, answers and
// the default request bytes unchanged. The request order also keys the provider.
func httpCaseBody(raw json.RawMessage, source string) (json.RawMessage, error) {
	if source == "" {
		return raw, nil
	}
	if !validHTTPSource(source) {
		return nil, invalidConfig("HTTP_TRAVERSAL_SOURCE", "Expected __g_<space>-<graph>")
	}
	body, err := readGraphState(raw)
	if err != nil || body.get("aliases") != nil {
		return nil, errors.New("Invalid HTTP catalog request")
	}
	body.set("aliases", map[string]string{"g": source})
	return body.wire(), nil
}

type httpSuite struct {
	ID          string            `json:"suiteId"`
	Version     string            `json:"version"`
	SHA         string            `json:"bundleSha256"`
	Files       []string          `json:"files"`
	Questions   []json.RawMessage `json:"questions"`
	Cases       []suiteCase       `json:"cases"`
	Protocol    json.RawMessage   `json:"protocol"`
	Scoring     json.RawMessage   `json:"scoring"`
	Calibration json.RawMessage   `json:"calibration"`
	Release     json.RawMessage   `json:"release"`
	Accepted    bool              `json:"performanceAccepted"`
	Executed    bool              `json:"executed"`
}

// Independent answer calculation uses the published bindings. Query text is
// carried into the output profile without evaluating it or contacting a graph.
func httpSuiteAnswer(item map[string]any) (suiteAnswer, error) {
	id, ok := item["id"].(string)
	if !ok {
		return suiteAnswer{}, errProtocolCompatibility
	}
	a := suiteAnswer{ID: id, Rows: 1}
	b := evidenceChild(evidenceChild(item, "body"), "bindings")
	if b == nil {
		return a, errProtocolCompatibility
	}
	var data any
	switch item["oracle"] {
	case "sum":
		x, xOK := b["x"].(float64)
		y, yOK := b["y"].(float64)
		if !xOK || !yOK {
			return a, errProtocolCompatibility
		}
		data = []float64{x + y}
	case "map":
		x, ok := b["x"].(float64)
		if !ok {
			return a, errProtocolCompatibility
		}
		data = []any{map[string]any{"id": x, "name": "hgbench", "values": []int{1, 2, 3}, "active": true}}
	case "rows":
		if !withinInt(b["n"], 1, 4096) {
			return a, errors.New("Invalid row bound")
		}
		type row struct {
			Active bool   `json:"active"`
			ID     int    `json:"id"`
			Name   string `json:"name"`
			Value  int    `json:"value"`
		}
		rows := make([]row, int(evidenceNumber(b, "n")))
		for i := range rows {
			rows[i] = row{i%2 == 0, i, "hgbench", i * 3}
		}
		a.Rows = len(rows)
		data = rows
	case "string", "unicode":
		if !withinInt(b["n"], 1, 1048576) {
			return a, errors.New("Invalid string bound")
		}
		unit := "x"
		if item["oracle"] == "unicode" {
			unit, ok = b["text"].(string)
			if !ok {
				return a, errProtocolCompatibility
			}
		}
		n := int(evidenceNumber(b, "n"))
		if len(unit) > (8<<20)/n {
			return a, errProtocolCompatibility
		}
		payload := strings.Repeat(unit, n)
		if item["shape"] == "single-string" {
			size := len(payload)
			a.Payload = &size
		}
		data = []string{payload}
	default:
		return a, errors.New("Unknown oracle")
	}
	if item["shape"] == "single-string" && a.Payload == nil {
		return a, errProtocolCompatibility
	}
	raw, err := jsJSON(data)
	if err != nil {
		return a, errProtocolCompatibility
	}
	a.data = raw
	a.Bytes = len(raw)
	a.SHA = fmt.Sprintf("%x", sha256.Sum256(raw))
	return a, nil
}

func materializeHTTPSuite(root string) (*httpSuite, error) {
	lockRaw, ok := readProtocolMetadata(filepath.Join(root, "bundle.lock.json"), 2<<20)
	if !ok {
		return nil, errProtocolCompatibility
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	var lock struct {
		SchemaVersion int
		Kind, Version string
		Files         []struct {
			Path, SHA256 string
			Bytes        int
		}
	}
	if json.Unmarshal(lockRaw, &lock) != nil || lock.Files == nil {
		return nil, errProtocolCompatibility
	}
	names := make([]string, 0, len(lock.Files))
	for _, f := range lock.Files {
		names = append(names, f.Path)
	}
	expected := slices.Clone(suiteEvidenceNames[:])
	slices.Sort(expected)
	slices.Sort(names)
	if lock.SchemaVersion != 1 || lock.Kind != "http-serving-bundle" || !slices.Equal(names, expected) {
		return nil, errors.New("HTTP suite file inventory differs")
	}
	members := map[string]json.RawMessage{}
	buffer := make([]byte, 32<<10)
	for _, f := range lock.Files {
		bad := fmt.Errorf("HTTP suite file mismatch: %s", f.Path)
		if f.Bytes < 0 || f.Bytes > 2<<20 {
			return nil, bad
		}
		fact := map[string]any{"bytes": float64(f.Bytes), "sha256": f.SHA256}
		var dst bytes.Buffer
		problem, err := streamRawHTTPFile(context.Background(), root, f.Path, fact, buffer, &dst)
		if err != nil {
			return nil, errProtocolCompatibility
		}
		if problem != "" {
			return nil, bad
		}
		if strings.HasSuffix(f.Path, ".json") {
			raw := dst.Bytes()
			if !utf8.Valid(raw) || !json.Valid(raw) || escapedSurrogate.Match(raw) {
				return nil, errProtocolCompatibility
			}
			members[f.Path] = raw
		}
	}
	if lock.Version != "0.1.0-draft.1" && lock.Version != "0.1.0-draft.2" {
		return nil, errProtocolCompatibility
	}
	var catalog struct {
		SuiteID, Version string
		Cases            []json.RawMessage
	}
	var answers struct{ Cases []json.RawMessage }
	if json.Unmarshal(members["catalog.json"], &catalog) != nil || json.Unmarshal(members["answers.json"], &answers) != nil {
		return nil, errProtocolCompatibility
	}
	invalid := errors.New("HTTP suite answer/identity mismatch")
	if catalog.SuiteID != "hgbench-http-serving-v0.1" || catalog.Version != lock.Version || len(catalog.Cases) != 11 {
		return nil, invalid
	}
	s := httpSuite{
		ID: catalog.SuiteID, Version: catalog.Version, SHA: fmt.Sprintf("%x", sha256.Sum256(lockRaw)),
		Files:    append([]string{"bundle.lock.json"}, suiteEvidenceNames[:]...),
		Protocol: members["protocol.json"], Scoring: members["scoring-policy.json"],
		Calibration: members["calibration-plan.json"], Release: members["release.json"],
	}
	seen := map[string]bool{}
	items := make([]map[string]any, len(catalog.Cases))
	for i, raw := range catalog.Cases {
		if json.Unmarshal(raw, &items[i]) != nil || items[i] == nil {
			return nil, errProtocolCompatibility
		}
		id, ok := items[i]["id"].(string)
		if !ok {
			return nil, errProtocolCompatibility
		}
		if seen[id] {
			return nil, invalid
		}
		seen[id] = true
	}
	// The v1 reference computes all answers before checking equality.
	matched := len(answers.Cases) == len(catalog.Cases)
	for i, item := range items {
		a, err := httpSuiteAnswer(item)
		if err != nil {
			return nil, err
		}
		q, err := readGraphState(catalog.Cases[i])
		if err != nil {
			return nil, errProtocolCompatibility
		}
		if i < len(answers.Cases) {
			q.set("answer", answers.Cases[i])
		}
		s.Questions = append(s.Questions, q.wire())
		s.Cases = append(s.Cases, suiteCase{ID: a.ID, Body: q.get("body"), Status: 200, Checks: []suiteCheck{
			{Pointer: "/status/code", Equals: 200},
			{Pointer: "/result/data", Digest: a.SHA},
		}})
		// Compare structure rather than the source file's order/whitespace.
		if i >= len(answers.Cases) {
			continue
		}
		var observed map[string]any
		var payload any
		if a.Payload != nil {
			payload = float64(*a.Payload)
		}
		if json.Unmarshal(answers.Cases[i], &observed) != nil || len(observed) != 5 || !evidenceFields(observed, map[string]any{
			"id": a.ID, "canonicalSha256": a.SHA, "resultDataCanonicalBytes": float64(a.Bytes),
			"resultRows": float64(a.Rows), "payloadUtf8Bytes": payload,
		}) {
			matched = false
		}
	}
	if !matched {
		return nil, invalid
	}
	return &s, nil
}

// The public command and the SDK use the same verified materialization.
// For unusual broken checkouts the original reference supplies its parser/OS diagnostic.
func httpSuiteCommand(dist, id string, require, pretty, internal bool) (int, bool) {
	root := filepath.Join(filepath.Dir(dist), "benchmarks", "http-serving-v0.1")
	s, err := materializeHTTPSuite(root)
	if errors.Is(err, errProtocolCompatibility) {
		if internal {
			fmt.Println(`{"handled":false}`)
			return 0, true
		}
		return 0, false
	}
	if err != nil {
		problem := suiteConfigProblem(err)
		if internal {
			var details struct{ Diagnostic string }
			_ = json.Unmarshal(problem.Details, &details)
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"handled": true, "diagnostic": details.Diagnostic})
			return 0, true
		}
		return detailedCommandError(problem.Code, problem.Message, problem.ExitCode, false, problem.Details), true
	}
	if internal {
		out := json.NewEncoder(os.Stdout)
		out.SetEscapeHTML(false)
		if out.Encode(struct {
			Handled bool       `json:"handled"`
			Data    *httpSuite `json:"data"`
		}{true, s}) != nil {
			return 6, true
		}
		return 0, true
	}
	if require {
		return detailedCommandError("HTTP_SUITE_RELEASE_NOT_READY", "Formal HTTP calibration and reproduction remain", 3, false, s.Release), true
	}
	if id != "" {
		for i, c := range s.Cases {
			if c.ID == id {
				return output("http.suite", s.Questions[i], pretty), true
			}
		}
		return usageError("HTTP_SUITE_CASE_UNKNOWN", "Unknown HTTP case: "+id), true
	}
	return output("http.suite", s, pretty), true
}
