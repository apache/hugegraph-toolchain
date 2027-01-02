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
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

type observationError string

func (e observationError) Error() string { return "Error: TARGET_DIAGNOSTICS: " + string(e) }

// Keep observation filesystem failures distinct from report input and publication failures.
type observationFileError struct{ presetFileError }

type observationFiles struct {
	base        string
	bytes       int64
	paths       map[string]bool
	attachments []throughputAttachment
}

func observationHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func readObservationFile(ctx context.Context, path string, cap int64) ([]byte, error) {
	f, err := openEvidenceInput(path)
	if err != nil {
		return nil, publicFilesystemError("open", path, err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, publicFilesystemError("fstat", path, err)
	}
	if !before.Mode().IsRegular() || before.Size() > cap {
		return nil, observationError("file byte budget")
	}
	b, err := io.ReadAll(io.LimitReader(cancellableFileReader{ctx, f}, before.Size()+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, publicFilesystemError("read", path, err)
	}
	after, err := f.Stat()
	if err != nil {
		return nil, publicFilesystemError("fstat", path, err)
	}
	if !sameAckFile(before, after) || int64(len(b)) != before.Size() {
		return nil, observationError("input changed")
	}
	return b, nil
}

func exactObservationFields(obj map[string]any, keys ...string) bool {
	if len(obj) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := obj[key]; !ok {
			return false
		}
	}
	return true
}

func (f *observationFiles) artifact(ctx context.Context, fact map[string]any, tag string) ([]byte, error) {
	if !exactObservationFields(fact, "path", "bytes", "sha256", tag) {
		return nil, observationError("unexpected fields")
	}
	path, ok := fact["path"].(string)
	if !ok || !referenceText(path, 1, 2048) || !filepath.IsLocal(path) || strings.Contains(path, "\\") || f.paths[path] {
		return nil, observationError("unique relative input path")
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return nil, observationError("unique relative input path")
		}
	}
	if path == "manifest.json" {
		return nil, observationError("input collides with manifest")
	}
	for prior := range f.paths {
		if strings.HasPrefix(path, prior+"/") || strings.HasPrefix(prior, path+"/") {
			return nil, observationError("overlapping input paths")
		}
	}
	f.paths[path] = true
	target := filepath.Join(f.base, path)
	if strings.IndexByte(path, 0) >= 0 {
		return nil, errProtocolCompatibility
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return nil, publicFilesystemError("realpath", target, err)
	}
	if !strings.HasPrefix(resolved, f.base+string(os.PathSeparator)) {
		return nil, observationError("input escapes manifest directory")
	}
	digest, ok := fact["sha256"].(string)
	if !ok && fact["sha256"] != nil {
		return nil, errProtocolCompatibility
	}
	if !withinInt(fact["bytes"], 0, 32<<20) || !lowerHexDigest(digest) {
		return nil, observationError("input fact")
	}
	size := int64(evidenceNumber(fact, "bytes"))
	f.bytes += size
	if f.bytes > 64<<20 {
		return nil, observationError("combined input byte budget")
	}
	raw, err := readObservationFile(ctx, resolved, size)
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != size || observationHash(raw) != digest {
		return nil, observationError("input digest/size mismatch")
	}
	if !utf8.Valid(raw) {
		return nil, errProtocolCompatibility
	} // V8 retains the fatal TextDecoder diagnostic.
	f.attachments = append(f.attachments, throughputAttachment{path, raw})
	return bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), nil
}

func readTargetObservations(ctx context.Context, file, plan string, windows []diagnosticWindow) (result archiveDiagnostics, err error) {
	defer func() {
		var fileErr presetFileError
		if errors.As(err, &fileErr) {
			err = observationFileError{fileErr}
		}
	}()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return result, errProtocolCompatibility
	}
	raw, err := readObservationFile(ctx, file, 65536)
	if err != nil {
		return result, err
	}
	var value any
	if unpairedJSONSurrogate(raw) || !utf8.Valid(raw) || json.Unmarshal(raw, &value) != nil {
		return result, errProtocolCompatibility
	}
	m, _ := value.(map[string]any)
	if !exactObservationFields(m, "schemaVersion", "kind", "planSha256", "maxSampleGapMs", "hostSamples", "gcLogs") {
		return result, observationError("unexpected fields")
	}
	if m["schemaVersion"] != 1.0 || m["kind"] != "throughput-target-diagnostics" || m["planSha256"] != plan {
		return result, observationError("attempt plan binding")
	}
	if !withinInt(m["maxSampleGapMs"], 100, 60000) {
		return result, observationError("sample gap budget")
	}
	logs, ok := m["gcLogs"].([]any)
	if !ok || len(logs) > 16 || len(windows) > 1000 {
		return result, observationError("input/work budget")
	}
	absolute, err := configAbs(file)
	if err != nil {
		return result, err
	}
	base, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return result, publicFilesystemError("realpath", filepath.Dir(absolute), err)
	}
	files := observationFiles{base: base, paths: make(map[string]bool), attachments: []throughputAttachment{{"manifest.json", raw}}}
	var host []hostObservation
	if m["hostSamples"] != nil {
		fact, _ := m["hostSamples"].(map[string]any)
		format, _ := fact["format"].(string)
		switch format {
		case "sf100-host-guard-v1", "http-standalone-observer-v1", "http-resource-collector-v1":
		default:
			return result, observationError("host sample format")
		}
		data, err := files.artifact(ctx, fact, "format")
		if err != nil {
			return result, err
		}
		host, err = readHostObservations(ctx, data, format)
		if err != nil {
			return result, err
		}
	}
	gc := gcObservations{logs: []gcLogSummary{}, seen: make(map[gcIdentity]bool)}
	for _, v := range logs {
		if v == nil {
			return result, errProtocolCompatibility
		}
		fact, _ := v.(map[string]any)
		role, _ := fact["role"].(string)
		if !diagnosticRole.MatchString(role) {
			return result, observationError("GC role label")
		}
		data, err := files.artifact(ctx, fact, "role")
		if err != nil {
			return result, err
		}
		if err := gc.read(ctx, data, role, fact["path"].(string)); err != nil {
			return result, err
		}
	}
	summary, err := observationSummary(ctx, windows, host, gc, m["maxSampleGapMs"].(float64), observationHash(raw), plan)
	if err != nil {
		return result, err
	}
	return archiveDiagnostics{TargetDiagnostics: summary, Attachments: files.attachments}, nil
}

// JavaScript library callers receive their original filesystem error or plain Error.
func diagnosticSDKError(err error) (json.RawMessage, bool) {
	var file observationFileError
	if errors.As(err, &file) {
		return orderedObjectJSON(map[string]any{"file": file.fault}, "file"), true
	}
	var invalid observationError
	if errors.As(err, &invalid) {
		return orderedObjectJSON(map[string]any{"message": "TARGET_DIAGNOSTICS: " + string(invalid)}, "message"), true
	}
	return nil, false
}
