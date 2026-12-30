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
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Return ordered JSON for the public report. Unknown legacy shapes are read by
// the source SDK, which also preserves its original JSON parser diagnostics.
type bundleEvidenceReply struct {
	Handled bool              `json:"handled"`
	Problem string            `json:"problem,omitempty"`
	Answers []json.RawMessage `json:"answers,omitempty"`
	Release json.RawMessage   `json:"release,omitempty"`
}

func bundleFailure(reason string) bundleEvidenceReply {
	return bundleEvidenceReply{Handled: true, Problem: reason}
}

func bundleReadFailure(err error) bundleEvidenceReply {
	if err == nil {
		return bundleEvidenceReply{Handled: true}
	}
	if errors.Is(err, errProtocolCompatibility) {
		return bundleEvidenceReply{}
	}
	return bundleFailure(err.Error())
}

var executorSourcePath = regexp.MustCompile(`^(?:[a-zA-Z0-9_-]+/)*[a-zA-Z0-9_.-]+$`)

func (r *runEvidenceReader) registration(ctx context.Context) bundleEvidenceReply {
	if err := r.loadProfile(ctx); err != nil {
		return bundleReadFailure(err)
	}
	_, reg, err := r.object(ctx, "executor.json", 8<<20)
	if err != nil {
		return bundleReadFailure(err)
	}
	if proof := verifyExecutorRegistration(reg, r.profile); !proof.Handled || proof.Problem != "" {
		return proof
	}
	_, impl, err := r.object(ctx, "implementation.json", 8<<20)
	if err != nil {
		return bundleReadFailure(err)
	}
	if impl["schemaVersion"] != 2.0 || impl["engine"] != "go-http-v1" || !reflect.DeepEqual(impl["executor"], reg) {
		return bundleFailure("Go implementation registration differs")
	}
	return bundleEvidenceReply{Handled: true}
}

// Live admission and archived replay must bind the same source inventory.
func verifyExecutorRegistration(reg, profile map[string]any) bundleEvidenceReply {
	if reg["schemaVersion"] != 1.0 || reg["kind"] != "http-go-executor-registration" {
		return bundleFailure("HTTP_GO: invalid registration")
	}
	policy := evidenceChild(evidenceChild(profile, "executor"), "binary")
	if policy == nil {
		return bundleEvidenceReply{}
	}
	if issue := validateObservedGoBinary(evidenceChild(reg, "identity"), policy); issue != "" {
		if issue == evidenceCompatibility {
			return bundleEvidenceReply{}
		}
		return bundleFailure("HTTP_GO: " + issue)
	}
	members, ok := reg["sourceFiles"].([]any)
	const invalid = "HTTP_GO: source registration differs"
	if !ok || len(members) == 0 || len(members) > 64 {
		return bundleFailure(invalid)
	}
	var total float64
	var previous string
	for _, value := range members {
		file, ok := value.(map[string]any)
		if !ok {
			return bundleEvidenceReply{}
		}
		path, _ := file["path"].(string)
		if !executorSourcePath.MatchString(path) || !(strings.HasSuffix(path, ".go") || path == "go.mod") ||
			!withinInt(file["bytes"], 0, 8<<20) || path <= previous {
			return bundleFailure(invalid)
		}
		// Extension keys can require JavaScript canonical ordering.
		if len(file) != 3 {
			return bundleEvidenceReply{}
		}
		if _, ok := file["sha256"].(string); !ok {
			return bundleEvidenceReply{}
		}
		if !matchesString(digestPattern, file["sha256"]) {
			return bundleFailure(invalid)
		}
		total += evidenceNumber(file, "bytes")
		previous = path
	}
	sha, err := valueDigest(members)
	if _, ok := reg["toolchainLockSha256"].(string); !ok {
		return bundleEvidenceReply{}
	}
	if err != nil || total > 8<<20 || sha != policy["sourceSha256"] || !matchesString(digestPattern, reg["toolchainLockSha256"]) {
		return bundleFailure(invalid)
	}
	return bundleEvidenceReply{Handled: true}
}

var suiteEvidenceNames = [...]string{
	"catalog.json", "answers.json", "protocol.json", "scoring-policy.json",
	"calibration-plan.json", "release.json", "spec.md", "reference.mjs",
}

// Select the first matching row, as specified by the source reader.
func indexSuiteRows(rows []any) (map[string]map[string]any, bool) {
	byID := map[string]map[string]any{}
	for _, v := range rows {
		row, ok := v.(map[string]any)
		id, idOK := row["id"].(string)
		if !ok || !idOK {
			return nil, false
		}
		if byID[id] == nil {
			byID[id] = row
		}
	}
	return byID, true
}

func (r *runEvidenceReader) suite(ctx context.Context) bundleEvidenceReply {
	if err := r.loadProfile(ctx); err != nil {
		return bundleReadFailure(err)
	}
	binding := evidenceChild(r.profile, "benchmark")
	if binding == nil {
		return bundleEvidenceReply{}
	}
	const lockPath = "benchmark/bundle.lock.json"
	_, lock, err := r.object(ctx, lockPath, 8<<20)
	if err != nil {
		return bundleReadFailure(err)
	}
	const invalidInventory = "HTTP benchmark bundle identity/inventory mismatch"
	if binding["bundleSha256"] != r.inventory.members[lockPath].SHA256 || lock["kind"] != "http-serving-bundle" || lock["schemaVersion"] != 1.0 {
		return bundleFailure(invalidInventory)
	}
	files, ok := lock["files"].([]any)
	if !ok {
		return bundleEvidenceReply{}
	}
	names := map[string]bool{}
	for _, value := range files {
		file, ok := value.(map[string]any)
		if !ok {
			return bundleEvidenceReply{}
		}
		path, _ := file["path"].(string)
		names[path] = true
	}
	if len(files) != len(suiteEvidenceNames) {
		return bundleFailure(invalidInventory)
	}
	for _, path := range suiteEvidenceNames {
		if !names[path] {
			return bundleFailure(invalidInventory)
		}
	}
	for _, v := range files {
		file := v.(map[string]any)
		fact, present := r.inventory.members["benchmark/"+file["path"].(string)]
		if !present || fact.Bytes > 2<<20 || file["bytes"] != float64(fact.Bytes) || file["sha256"] != fact.SHA256 {
			return bundleFailure("HTTP benchmark file mismatch")
		}
	}

	_, catalog, err := r.object(ctx, "benchmark/catalog.json", 2<<20)
	if err != nil {
		return bundleReadFailure(err)
	}
	raw, answers, err := r.object(ctx, "benchmark/answers.json", 2<<20)
	if err != nil {
		return bundleReadFailure(err)
	}
	// Absent identity fields have different equality semantics in legacy JS objects.
	for _, key := range []string{"version", "suiteId"} {
		if _, ok := catalog[key].(string); !ok {
			return bundleEvidenceReply{}
		}
	}
	ids, ok := binding["caseIds"].([]any)
	if !ok || !evidenceFields(binding, map[string]any{"version": catalog["version"], "suiteId": catalog["suiteId"]}) {
		return bundleFailure("HTTP benchmark binding mismatch")
	}
	selected := map[string]bool{}
	for _, v := range ids {
		id, ok := v.(string)
		if !ok {
			return bundleEvidenceReply{}
		}
		if selected[id] {
			return bundleFailure("HTTP benchmark binding mismatch")
		}
		selected[id] = true
	}
	questions, ok := catalog["cases"].([]any)
	items, itemsOK := answers["cases"].([]any)
	if !ok || !itemsOK {
		return bundleEvidenceReply{}
	}
	byQuestion, ok := indexSuiteRows(questions)
	byAnswer, valid := indexSuiteRows(items)
	if !ok || !valid {
		return bundleEvidenceReply{}
	}
	source, _ := binding["traversalSource"].(string)
	if _, declared := binding["traversalSource"]; declared && !validHTTPSource(source) {
		return bundleFailure("Invalid HTTP traversal source")
	}
	cases := make([]any, 0, len(ids))
	for _, v := range ids {
		id := v.(string)
		q, a := byQuestion[id], byAnswer[id]
		if q == nil || a == nil {
			return bundleFailure("Unknown HTTP benchmark case")
		}
		body, bodyOK := q["body"]
		sha, shaOK := a["canonicalSha256"]
		if !bodyOK || !shaOK {
			return bundleEvidenceReply{}
		}
		if source != "" {
			request, ok := body.(map[string]any)
			if _, exists := request["aliases"]; !ok || exists {
				return bundleFailure("Invalid HTTP catalog request")
			}
			request["aliases"] = map[string]any{"g": source}
		}
		cases = append(cases, map[string]any{"id": id, "body": body, "expectedStatus": 200.0, "checks": []any{
			map[string]any{"pointer": "/status/code", "equals": 200.0},
			map[string]any{"pointer": "/result/data", "canonicalSha256": sha},
		}})
	}
	coverage := "full"
	for id := range byQuestion {
		if !selected[id] {
			coverage = "subset"
			break
		}
	}
	if !reflect.DeepEqual(cases, r.profile["cases"]) || binding["coverage"] != coverage {
		return bundleFailure("HTTP benchmark question/answer/coverage mismatch")
	}
	// Retain each answer's key order, including fields added in old bundles.
	var envelope map[string]json.RawMessage
	var original []json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil || json.Unmarshal(envelope["cases"], &original) != nil {
		return bundleEvidenceReply{}
	}
	release, err := r.member(ctx, "benchmark/release.json", 2<<20)
	if err != nil {
		return bundleReadFailure(err)
	}
	if !utf8.Valid(release) || !json.Valid(release) || escapedSurrogate.Match(release) {
		return bundleEvidenceReply{}
	}
	proof := bundleEvidenceReply{Handled: true, Release: release}
	for i, v := range items {
		if selected[v.(map[string]any)["id"].(string)] {
			proof.Answers = append(proof.Answers, original[i])
		}
	}
	return proof
}
