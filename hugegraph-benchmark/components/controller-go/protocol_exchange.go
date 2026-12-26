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
	"io/fs"
	"math/big"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf16"
)

// The v1 schema is strict at every level. Check the typed JSON round trip
// before native validation so missing, extra, null and case-folded keys retain
// their original schema diagnostics through the compatibility reader.
var errProtocolCompatibility = errors.New("use the v1 schema reader")

func decodeProtocol(value any, dst any) (any, bool) {
	b, err := jsJSON(value)
	if err != nil || json.Unmarshal(b, dst) != nil {
		return nil, false
	}
	b, err = json.Marshal(dst)
	var checked any
	if err != nil || json.Unmarshal(b, &checked) != nil || !reflect.DeepEqual(checked, value) {
		return nil, false
	}
	return checked, true
}

func readProtocol(path string, dst any) (any, error) {
	raw, err := loaderJSONInput(path, 8<<20)
	if err != nil {
		return nil, err
	}
	var v any
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return nil, errProtocolCompatibility
	}
	// Hash the decoded protocol numbers: v1 JSON.stringify serializes -0 as 0.
	normalized, ok := decodeProtocol(v, dst)
	if !ok {
		return nil, errProtocolCompatibility
	}
	return normalized, nil
}

type namedProtocolArtifact struct {
	protocolArtifact
	Name string `json:"name"`
}
type wireTarget struct {
	TargetDigest string `json:"targetDigest"`
	Epoch        string `json:"epoch"`
}
type wireShard struct {
	ID      string `json:"id"`
	Records string `json:"records"`
}
type wireRequest struct {
	Version   int    `json:"protocolVersion"`
	Kind      string `json:"kind"`
	Suite     string `json:"suite"`
	RequestID string `json:"requestId"`
	AttemptID string `json:"attemptId"`
	Identity  struct {
		Plan      string `json:"planDigest"`
		Dataset   string `json:"datasetDigest"`
		Mapping   string `json:"mappingDigest"`
		Component string `json:"componentDigest"`
	} `json:"identity"`
	Stage      string                  `json:"stage"`
	Target     *wireTarget             `json:"target"`
	Shard      *wireShard              `json:"shard"`
	Repetition *int                    `json:"repetition"`
	Inputs     []namedProtocolArtifact `json:"inputs"`
	Budget     string                  `json:"outputBudgetBytes"`
}
type wireReceipt struct {
	Version       int                     `json:"protocolVersion"`
	Kind          string                  `json:"kind"`
	RequestID     string                  `json:"requestId"`
	AttemptID     string                  `json:"attemptId"`
	RequestDigest string                  `json:"requestDigest"`
	Status        string                  `json:"status"`
	Effect        string                  `json:"effect"`
	Records       *string                 `json:"records"`
	Artifacts     []namedProtocolArtifact `json:"artifacts"`
	Error         *wireReceiptError       `json:"error"`
}

type wireReceiptError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func validProtocolArtifact(a protocolArtifact) bool {
	return a.Path != "" && !strings.ContainsAny(a.Path, `\:`) && digestPattern.MatchString(a.SHA256) && protocolCount.MatchString(a.Bytes)
}
func validNamedArtifacts(list []namedProtocolArtifact, min int) bool {
	if list == nil || len(list) < min || len(list) > 32 {
		return false
	}
	for _, a := range list {
		if !validProtocolArtifact(a.protocolArtifact) || !taskName.MatchString(a.Name) {
			return false
		}
	}
	return true
}
func namedArtifactPaths(files []namedProtocolArtifact) ([]protocolArtifact, error) {
	paths := make([]protocolArtifact, 0, len(files))
	names := map[string]bool{}
	for _, a := range files {
		paths = append(paths, a.protocolArtifact)
		names[a.Name] = true
	}
	if err := checkArtifactPaths(paths); err != nil {
		return nil, err
	}
	if len(names) != len(files) {
		return nil, errors.New("Artifact names must be unique")
	}
	return paths, nil
}
func checkArtifactPaths(files []protocolArtifact) error {
	seen := map[string]bool{}
	for _, a := range files {
		// Wire paths use forward slashes even on Windows. Host-specific file
		// restrictions apply only when the caller requests an artifact read.
		if a.Path == "." || !fs.ValidPath(a.Path) {
			return errors.New("Artifact paths must be normalized relative paths without dot segments")
		}
		seen[a.Path] = true
	}
	if len(seen) != len(files) {
		return errors.New("Artifact paths must be unique")
	}
	return nil
}
func findNamed(files []namedProtocolArtifact, name string) *namedProtocolArtifact {
	for i := range files {
		if files[i].Name == name {
			return &files[i]
		}
	}
	return nil
}

var requiredInputs = map[string][]string{
	"convert": {"source"}, "load": {"shard"}, "validate": {"reference", "driver-config"},
	"restore": {"restore-config"}, "measure": {"driver-config", "restoration"},
}
var requiredOutput = map[string]string{"convert": "shard", "load": "commit-proof", "validate": "validation", "restore": "restoration", "measure": "measurements"}

func (r *wireRequest) hasSchema() bool {
	ids := r.Identity
	return r.Version == 1 && r.Kind == "sf100-request" &&
		(r.Suite == "hgbench-snb-interactive-v1-sf100" || r.Suite == "hgbench-graph-query-v0.1") &&
		taskName.MatchString(r.RequestID) && taskName.MatchString(r.AttemptID) &&
		digestPattern.MatchString(ids.Plan) && digestPattern.MatchString(ids.Dataset) &&
		digestPattern.MatchString(ids.Mapping) && digestPattern.MatchString(ids.Component) &&
		requiredInputs[r.Stage] != nil && (r.Target == nil || r.Target.valid()) &&
		(r.Shard == nil || taskName.MatchString(r.Shard.ID) && protocolCount.MatchString(r.Shard.Records)) &&
		(r.Repetition == nil || *r.Repetition >= 0 && *r.Repetition <= 99) &&
		validNamedArtifacts(r.Inputs, 1) && protocolBudget.MatchString(r.Budget)
}
func (t wireTarget) valid() bool {
	return digestPattern.MatchString(t.TargetDigest) && taskName.MatchString(t.Epoch)
}
func (r *wireRequest) validate() error {
	if r.Suite == "hgbench-graph-query-v0.1" && r.Stage != "load" {
		return errors.New("The graph-query Loader protocol only dispatches load requests")
	}
	if _, err := namedArtifactPaths(r.Inputs); err != nil {
		return err
	}
	if (r.Stage == "convert" || r.Stage == "load") != (r.Shard != nil) {
		return errors.New("Only convert/load requests must name a shard")
	}
	if (r.Stage == "convert") != (r.Target == nil) {
		return errors.New("Convert has no target; database stages require target identity and epoch")
	}
	if (r.Stage == "measure" || r.Stage == "restore") != (r.Repetition != nil) {
		return errors.New("Restore/measure require a repetition; other stages must use null")
	}
	for _, name := range requiredInputs[r.Stage] {
		if findNamed(r.Inputs, name) == nil {
			return errors.New("Missing input: " + name)
		}
	}
	return nil
}
func (r *wireReceipt) hasSchema() bool {
	return r.Version == 1 && r.Kind == "sf100-receipt" && taskName.MatchString(r.RequestID) && taskName.MatchString(r.AttemptID) &&
		digestPattern.MatchString(r.RequestDigest) && slices.Contains([]string{"completed", "failed", "cancelled"}, r.Status) &&
		slices.Contains([]string{"none", "committed", "unknown"}, r.Effect) && (r.Records == nil || protocolCount.MatchString(*r.Records)) &&
		validNamedArtifacts(r.Artifacts, 0) && (r.Error == nil || taskName.MatchString(r.Error.Code) && r.Error.Message != "" && len(utf16.Encode([]rune(r.Error.Message))) <= 4096)
}

type protocolExchange struct {
	Request   wireRequest
	Digest    string
	Receipt   *wireReceipt
	Artifacts []protocolArtifact
}

func (e *protocolExchange) validateReceipt() error {
	r, q := e.Receipt, &e.Request
	artifacts, err := namedArtifactPaths(r.Artifacts)
	if err != nil {
		return err
	}
	e.Artifacts = artifacts
	if r.RequestDigest != e.Digest || r.RequestID != q.RequestID || r.AttemptID != q.AttemptID {
		return errors.New("Receipt belongs to another immutable request/attempt")
	}
	if (r.Status == "completed") != (r.Error == nil) {
		return errors.New("Completed receipts must have no error; failed/cancelled receipts require an error")
	}
	if r.Status == "completed" {
		if r.Effect != "committed" {
			return errors.New("Completed operation must declare its outputs/effects committed")
		}
		if name := requiredOutput[q.Stage]; findNamed(r.Artifacts, name) == nil {
			return errors.New("Completed receipt requires " + name)
		}
		if q.Shard != nil && (r.Records == nil || *r.Records != q.Shard.Records) {
			return errors.New("Completed shard record count differs from the request")
		}
	}
	if r.Effect == "none" && r.Records != nil && *r.Records != "0" {
		return errors.New("No-effect receipt cannot declare applied records")
	}
	var total, entry big.Int
	for _, a := range artifacts {
		entry.SetString(a.Bytes, 10)
		total.Add(&total, &entry)
	}
	limit, _ := new(big.Int).SetString(q.Budget, 10)
	if total.Cmp(limit) > 0 {
		return errors.New("Receipt artifacts exceed the output byte budget")
	}
	return nil
}

func readExchange(request, receipt string) (protocolExchange, error) {
	var e protocolExchange
	v, err := readProtocol(request, &e.Request)
	if err != nil {
		return e, err
	}
	if !e.Request.hasSchema() {
		return e, errProtocolCompatibility
	}
	if err := e.Request.validate(); err != nil {
		return e, err
	}
	e.Digest, _ = valueDigest(v)
	if receipt == "" {
		return e, nil
	}
	err = e.readReceipt(receipt)
	return e, err
}

func (e *protocolExchange) readReceipt(path string) error {
	e.Receipt = &wireReceipt{}
	if _, err := readProtocol(path, e.Receipt); err != nil {
		return err
	}
	if !e.Receipt.hasSchema() {
		return errProtocolCompatibility
	}
	return e.validateReceipt()
}

func verifyExchangeFiles(ctx context.Context, root string, files []protocolArtifact) error {
	base, err := filepath.Abs(root)
	if err != nil {
		return errProtocolCompatibility
	}
	if fault := verifyArtifactSet(ctx, base, files); fault != nil {
		if fault.Code != "" {
			return errProtocolCompatibility
		} // retain platform-specific filesystem diagnostics
		return errors.New(fault.Message)
	}
	return nil
}

type exchangeResult struct {
	RequestDigest         string  `json:"requestDigest"`
	Stage                 string  `json:"stage"`
	RequestValid          bool    `json:"requestValid"`
	ReceiptValid          *bool   `json:"receiptValid"`
	ReceiptStatus         *string `json:"receiptStatus"`
	ArtifactBytesVerified bool    `json:"artifactBytesVerified"`
	Executed              bool    `json:"executed"`
	LiveDatabaseVerified  bool    `json:"liveDatabaseVerified"`
	BenchmarkValid        bool    `json:"benchmarkValid"`
	Scope                 string  `json:"scope"`
}

func (e *protocolExchange) inspect(ctx context.Context, root string) (exchangeResult, error) {
	result := exchangeResult{RequestDigest: e.Digest, Stage: e.Request.Stage, RequestValid: true, Scope: "request-and-receipt-metadata-only"}
	if e.Receipt != nil {
		result.ReceiptValid = &result.RequestValid
		result.ReceiptStatus = &e.Receipt.Status
	}
	if root != "" {
		if e.Receipt == nil {
			return result, errors.New("Artifact verification requires a receipt")
		}
		if err := verifyExchangeFiles(ctx, root, e.Artifacts); err != nil {
			return result, err
		}
		result.ArtifactBytesVerified = true
		result.Scope = "request-receipt-and-local-artifact-integrity"
	}
	return result, nil
}
