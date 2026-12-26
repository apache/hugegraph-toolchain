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

//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

// The same sealed evidence is read by comparison, calibration and capacity.
// The small protocol helpers here keep raw JSON numbers and missing/null
// fields separate from the typed records produced by the controller.
func evIssue(code string) error { return &studyProblem{code, code} }
func evCode(err error, fallback string) string {
	var issue *studyProblem
	if errors.As(err, &issue) {
		return issue.code
	}
	return fallback
}
func evAt(value any, path string) any {
	for _, key := range strings.Split(path, ".") {
		value = asObject(value)[key]
	}
	return value
}
func evText(v any, path string) string { return asText(evAt(v, path)) }
func evNumber(v any, path string) float64 {
	if n, ok := evAt(v, path).(float64); ok {
		return n
	}
	return math.NaN()
}
func evHas(o evidenceObject, key string) bool { _, ok := o[key]; return ok }
func evInt(v any, minimum float64) bool       { return withinInt(v, minimum, maxJSSafeInteger) }
func evSHA(v any) bool                        { return matchesString(digestPattern, v) }
func evFind(list any, key string, v any) evidenceObject {
	for _, r := range asList(list) {
		if row := asObject(r); row != nil && reflect.DeepEqual(row[key], v) {
			return row
		}
	}
	return nil
}
func evOnly(o evidenceObject, names string) bool { _, ok := loaderFields(o, names, ""); return ok }
func evSame(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	x, err := jsJSON(a)
	if err != nil {
		return false
	}
	y, err := jsJSON(b)
	if err != nil {
		return false
	}
	var u, v any
	return json.Unmarshal(x, &u) == nil && json.Unmarshal(y, &v) == nil && reflect.DeepEqual(u, v)
}
func evHash(v any) string {
	raw, err := jsJSON(v)
	if err != nil {
		return ""
	}
	digest, _ := comparisonDigest(raw)
	return digest
}
func evRecord(fields string, values ...any) json.RawMessage {
	keys := strings.Fields(fields)
	if len(keys) != len(values) {
		panic("incorrect static evidence field count: " + fields)
	}
	v := newGraphState()
	for i, key := range keys {
		v.set(key, values[i])
	}
	return v.wire()
}
func evDecode(raw []byte) evidenceObject {
	var obj evidenceObject
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	return obj
}
func evView(raw []byte) viewObject {
	var obj viewObject
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	return obj
}

var evidenceName = regexp.MustCompile(`^[A-Za-z0-9@._+-][A-Za-z0-9@._+/-]*$`)

func evValidName(name string) bool { return evidenceName.MatchString(name) && localArtifactPath(name) }
func evNs(v any) (*big.Int, error) {
	if evInt(v, 0) {
		return big.NewInt(int64(v.(float64))), nil
	}
	if n, err := nodeNanos(v); err == nil {
		return n, nil
	}
	return nil, evIssue("UNSAFE_MONOTONIC_TIMESTAMP")
}

type evWindow struct{ start, end *big.Int }

func (w evWindow) duration() *big.Int { return new(big.Int).Sub(w.end, w.start) }
func (w evWindow) fits(maxMs float64) bool {
	if !(maxMs >= 0) || w.end.Cmp(w.start) < 0 {
		return false
	}
	maxNs, _ := new(big.Float).SetFloat64(math.Ceil(maxMs * 1e6)).Int(nil)
	return maxNs != nil && w.duration().Cmp(maxNs) <= 0
}
func evSpan(start, end any, maxMs float64, code string) (evWindow, error) {
	var w evWindow
	var err error
	if w.start, err = evNs(start); err != nil {
		return w, err
	}
	if w.end, err = evNs(end); err != nil {
		return w, err
	}
	if !w.fits(maxMs) {
		return w, evIssue(code)
	}
	return w, nil
}

type evidenceRoot struct {
	ctx  context.Context
	root string
}

func (r evidenceRoot) child(name string) evidenceRoot {
	return evidenceRoot{r.ctx, filepath.Join(r.root, name)}
}
func (r evidenceRoot) bytes(name string, cap int64) ([]byte, error) {
	if !evValidName(name) {
		return nil, evIssue("EVIDENCE_PATH")
	}
	raw, err := calibrationRead(r.ctx, filepath.Join(r.root, name), cap)
	switch evCode(err, "") {
	case "CALIBRATION_INPUT_FILE":
		return nil, evIssue("EVIDENCE_FILE_BUDGET")
	case "CALIBRATION_INPUT_CHANGED":
		return nil, evIssue("EVIDENCE_CHANGED")
	}
	return raw, err
}
func (r evidenceRoot) document(name string, cap int64) (evidenceObject, []byte, error) {
	raw, err := r.bytes(name, cap)
	if err != nil && evCode(err, "") != "" {
		return nil, nil, err
	}
	var obj evidenceObject
	if err != nil || !utf8.Valid(raw) || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, nil, &studyProblem{"EVIDENCE_JSON", "Missing or invalid bounded JSON evidence"}
	}
	return obj, raw, nil
}
func (r evidenceRoot) object(name string) (evidenceObject, error) {
	obj, _, err := r.document(name, 8<<20)
	return obj, err
}
func (r evidenceRoot) checkFile(name string, size int64) (string, error) {
	if !evValidName(name) {
		return "", evIssue("EVIDENCE_PATH")
	}
	f, err := openEvidenceInput(filepath.Join(r.root, name))
	if err != nil {
		return "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !before.Mode().IsRegular() || before.Size() != size {
		return "", evIssue("EVIDENCE_FILE_SIZE")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(cancellableFileReader{r.ctx, f}, size+1))
	if err != nil {
		return "", err
	}
	after, err := f.Stat()
	if err != nil {
		return "", err
	}
	if n != size || !sameAckFile(before, after) {
		return "", evIssue("EVIDENCE_CHANGED")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type executionInventory struct {
	lockSHA, contentDigest string
	total                  int64
	files                  map[string]presetFile
}

func (r evidenceRoot) verifyNames(expected map[string]presetFile) error {
	var count int
	var visit func(string, int) error
	visit = func(prefix string, depth int) error {
		if depth > 12 {
			return evIssue("EVIDENCE_TREE_DEPTH")
		}
		d, err := os.OpenFile(filepath.Join(r.root, prefix), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			return evIssue("EVIDENCE_DIRECTORY")
		}
		defer d.Close()
		for {
			if err := r.ctx.Err(); err != nil {
				return err
			}
			entries, err := d.ReadDir(64)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			for _, e := range entries {
				name := filepath.Join(prefix, e.Name())
				if !evValidName(name) {
					return evIssue("EVIDENCE_PATH")
				}
				info, err := e.Info()
				if err != nil {
					return err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return evIssue("EVIDENCE_SYMLINK")
				}
				if info.IsDir() {
					if err := visit(name, depth+1); err != nil {
						return err
					}
					continue
				}
				count++
				if !info.Mode().IsRegular() || count > 100000 {
					return evIssue("EVIDENCE_FILE_INVENTORY")
				}
				if _, ok := expected[name]; !ok && name != "execution.lock.json" {
					return evIssue("EXECUTION_INVENTORY")
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
		}
	}
	if err := visit("", 1); err != nil {
		return err
	}
	if count != len(expected)+1 {
		return evIssue("EXECUTION_INVENTORY")
	}
	return nil
}

func (r evidenceRoot) executionLock(plan evidenceObject) (*executionInventory, error) {
	lock, raw, err := r.document("execution.lock.json", 16<<20)
	if err != nil {
		return nil, err
	}
	list := asList(lock["files"])
	if !evidenceFields(lock, evidenceObject{"schemaVersion": 1.0, "kind": "http-comparison-execution-lock", "planDigest": plan["planDigest"]}) || list == nil || len(list) > 100000 {
		return nil, evIssue("EXECUTION_LOCK")
	}
	inv := &executionInventory{lockSHA: evidenceSHA(raw), contentDigest: asText(lock["contentDigest"]), total: int64(len(raw)), files: map[string]presetFile{}}
	for _, entry := range list {
		f := asObject(entry)
		name := asText(f["path"])
		if !evValidName(name) {
			return nil, evIssue("EVIDENCE_PATH")
		}
		if _, exists := inv.files[name]; exists || name == "execution.lock.json" || !evInt(f["bytes"], 0) || !evSHA(f["sha256"]) {
			return nil, evIssue("EXECUTION_LOCK")
		}
		n := int64(evidenceNumber(f, "bytes"))
		if n > maxJSSafeInteger-inv.total {
			return nil, evIssue("EXECUTION_EVIDENCE_BUDGET")
		}
		inv.total += n
		inv.files[name] = presetFile{name, int(n), asText(f["sha256"])}
	}
	if !(float64(inv.total) <= evNumber(plan, "budgets.maxTotalEvidenceBytes")) {
		return nil, evIssue("EXECUTION_EVIDENCE_BUDGET")
	}
	if err := r.verifyNames(inv.files); err != nil {
		return nil, err
	}
	if !evSHA(inv.contentDigest) || evHash(list) != inv.contentDigest {
		return nil, evIssue("EXECUTION_CONTENT_DIGEST")
	}
	for _, entry := range list {
		f := inv.files[evText(entry, "path")]
		sha, err := r.checkFile(f.Path, int64(f.Bytes))
		if err != nil {
			return nil, err
		}
		if sha != f.SHA256 {
			return nil, evIssue("EXECUTION_FILE_DIGEST")
		}
	}
	if _, ok := inv.files["execution.json"]; !ok {
		return nil, evIssue("EXECUTION_REGISTRATION_MISSING")
	}
	return inv, nil
}
