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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"unicode/utf8"
)

func ackFile(path string, limit int64) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("Unbounded Loader evidence")
	}
	return info, nil
}
func sameAckFile(a, b os.FileInfo) bool {
	_, _, ca, have := loaderFileStamp(a)
	_, _, cb, _ := loaderFileStamp(b)
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && (!have || ca.Equal(cb))
}
func checkAckFile(path string, before os.FileInfo) error {
	after, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !sameAckFile(before, after) {
		return errors.New("Loader evidence changed")
	}
	return nil
}

// Hash and parse the same bounded bytes. Compare the opened file to the path
// before and after the read, including the change time used by the v1 reader.
func readAckJSON(dir, name string) (any, loaderEvidence, error) {
	path := filepath.Join(dir, name)
	var fact loaderEvidence
	info, err := ackFile(path, 65536)
	if err != nil {
		return nil, fact, err
	}
	// Preserve v1 change-time checks on platforms whose stamp comes from Node.
	if _, _, _, available := loaderFileStamp(info); !available {
		return nil, fact, errProtocolCompatibility
	}
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, fact, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, fact, err
	}
	if !sameAckFile(info, opened) {
		return nil, fact, errors.New("Loader evidence changed")
	}
	raw, err := io.ReadAll(io.LimitReader(f, opened.Size()+1))
	if err != nil {
		return nil, fact, err
	}
	if err := checkAckFile(path, info); err != nil {
		return nil, fact, err
	}
	if int64(len(raw)) != info.Size() {
		return nil, fact, errors.New("Loader evidence changed")
	}
	var value any
	if !utf8.Valid(raw) || escapedSurrogate.Match(raw) || json.Unmarshal(raw, &value) != nil {
		return nil, fact, errProtocolCompatibility
	}
	sum := sha256.Sum256(raw)
	return value, loaderEvidence{Path: name, Bytes: strconv.Itoa(len(raw)), SHA256: hex.EncodeToString(sum[:])}, nil
}

// The caller supplies the frozen request, category and log budget. The
// process result, submitted request, receipt and both logs come from disk.
func acknowledgeAttempt(dir, category string, maxLogBytes any, raw json.RawMessage) (loaderAck, error) {
	var exchange protocolExchange
	var request any
	if escapedSurrogate.Match(raw) || json.Unmarshal(raw, &request) != nil {
		return loaderAck{}, errProtocolCompatibility
	}
	frozen, ok := decodeProtocol(request, &exchange.Request)
	if !ok || !exchange.Request.hasSchema() {
		return loaderAck{}, errProtocolCompatibility
	}
	if err := exchange.Request.validate(); err != nil {
		return loaderAck{}, protocolFault(err)
	}
	if exchange.Request.Stage != "load" {
		return loaderAck{}, errors.New("A Loader request is required")
	}
	if !withinInt(maxLogBytes, 1, loaderLogLimit) {
		return loaderAck{}, errors.New("Invalid Loader log budget")
	}
	exchange.Digest, _ = valueDigest(frozen)
	process, pf, err := readAckJSON(dir, "process-result.json")
	if err != nil {
		return loaderAck{}, err
	}
	saved, qf, err := readAckJSON(dir, "request.json")
	if err != nil {
		return loaderAck{}, err
	}
	receipt, rf, err := readAckJSON(dir, "receipt.json")
	if err != nil {
		return loaderAck{}, err
	}
	exchange.Receipt = &wireReceipt{}
	if _, ok := decodeProtocol(receipt, exchange.Receipt); !ok || !exchange.Receipt.hasSchema() {
		return loaderAck{}, errProtocolCompatibility
	}
	if err := exchange.validateReceipt(); err != nil {
		return loaderAck{}, protocolFault(err)
	}
	p, ok := process.(map[string]any)
	if !ok {
		return loaderAck{}, errProtocolCompatibility
	}
	r := exchange.Receipt
	if p["executed"] != true || p["processExitCode"] != 0.0 || p["loadVerified"] != false || p["reason"] != "RECONCILIATION_REQUIRED" || p["nextAction"] != "reconcile" ||
		!reflect.DeepEqual(saved, frozen) || r.Effect != "unknown" || r.Error == nil || r.Error.Code != "RECONCILIATION_REQUIRED" {
		return loaderAck{}, errors.New("Loader acknowledgement or request differs")
	}
	var parts map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil {
		return loaderAck{}, err
	}
	ack := loaderAckInput{Directory: dir, Category: category, Records: exchange.Request.Shard.Records, RequestDigest: exchange.Digest, ShardID: exchange.Request.Shard.ID,
		Target: parts["target"], MaxLogBytes: int64(maxLogBytes.(float64)), Evidence: []loaderEvidence{pf, qf, rf}}
	for _, a := range exchange.Artifacts {
		ack.Artifacts = append(ack.Artifacts, loaderEvidence{Path: a.Path, Bytes: a.Bytes, SHA256: a.SHA256})
	}
	return acknowledgeLoader(ack)
}
func loaderAttemptAcknowledgement(dir string, in io.Reader, out io.Writer) int {
	var p struct {
		Request     json.RawMessage
		Category    string
		MaxLogBytes any
	}
	if err := json.NewDecoder(in).Decode(&p); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	ack, err := acknowledgeAttempt(dir, p.Category, p.MaxLogBytes, p.Request)
	var reply any = ack
	switch {
	case errors.Is(err, errProtocolCompatibility):
		return loaderContextCompatibility
	case err != nil:
		var f *workflowFault
		if errors.As(err, &f) {
			return commandError(f.Code, f.Message, f.ExitCode)
		}
		var file *os.PathError
		if errors.As(err, &file) {
			reply = map[string]any{"file": artifactIO(file.Op, file.Path, file.Err)}
		} else {
			reply = map[string]string{"issue": err.Error()}
		}
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(reply); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}
