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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

type studyFiles map[string][]byte

func lockedFile(path string, raw []byte) presetFile {
	return presetFile{path, len(raw), evidenceSHA(raw)}
}
func (f studyFiles) inventory() []presetFile {
	rows := make([]presetFile, 0, len(f))
	for k, v := range f {
		rows = append(rows, lockedFile(k, v))
	}
	slices.SortFunc(rows, func(a, b presetFile) int { return strings.Compare(a.Path, b.Path) })
	return rows
}
func (f studyFiles) doc(name string, v any) error {
	raw, err := jsJSONLine(v, true)
	if err == nil {
		f[name] = raw
	}
	return err
}

func studyRead(ctx context.Context, name string, bound int64) ([]byte, error) {
	failure := comparisonIssue("FILE", "Input is missing, inaccessible, or a symlink")
	f, err := openEvidenceInput(name)
	if err != nil {
		return nil, failure
	}
	defer f.Close()
	first, err := f.Stat()
	if err != nil {
		return nil, failure
	}
	if !first.Mode().IsRegular() || first.Size() > bound {
		return nil, comparisonIssue("FILE", "Input must be a bounded regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(cancellableFileReader{ctx, f}, first.Size()+1))
	if err != nil {
		return nil, failure
	}
	after, err := f.Stat()
	if err != nil {
		return nil, failure
	}
	if int64(len(raw)) != first.Size() || !sameAckFile(first, after) {
		return nil, comparisonIssue("FILE_CHANGED", "Input changed while it was read")
	}
	return raw, nil
}
func resolveStudyFile(root, name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(root, name)
}

func (f studyFiles) publish(ctx context.Context, root, lock string, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Mkdir(root, 0700); err != nil {
		return comparisonIssue("OUTPUT_EXISTS", "Choose a new output directory with an existing parent")
	}
	for _, item := range f.inventory() {
		path := filepath.Join(root, item.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := publishWorkflowBytes(ctx, path, f[item.Path]); err != nil {
			return err
		}
	}
	return publishWorkflowBytes(ctx, filepath.Join(root, lock), raw)
}

func evidenceEqual(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y) && presetJSONCompatible(x) && presetJSONCompatible(y)
}

func checkedDependencyLock(root string, pkgRaw, lockRaw []byte) error {
	invalid := errors.New("Release dependency-lock binding differs")
	var pkg, lock evidenceObject
	if json.Unmarshal(pkgRaw, &pkg) != nil || json.Unmarshal(lockRaw, &lock) != nil {
		return invalid
	}
	meta := evidenceChild(evidenceChild(pkg, "hgbenchRelease"), "dependencyLock")
	dir, err := os.Lstat(filepath.Join(root, "release"))
	if err != nil || !dir.IsDir() || len(meta) != 3 || meta["path"] != "release/dependency-lock.json" || meta["sha256"] != evidenceSHA(lockRaw) || meta["bytes"] != float64(len(lockRaw)) || lock["lockfileVersion"] != 3.0 {
		return invalid
	}
	declared := evidenceChild(evidenceChild(lock, "packages"), "")
	if declared == nil || !nonemptyString(pkg["name"]) || !nonemptyString(pkg["version"]) || pkg["name"] != lock["name"] || pkg["version"] != lock["version"] {
		return invalid
	}
	for _, k := range []string{"name", "version", "license", "bin", "engines", "dependencies", "devDependencies"} {
		v, ok := pkg[k]
		w, exists := declared[k]
		if ok != exists || !reflect.DeepEqual(v, w) {
			return invalid
		}
	}
	return nil
}

// The implementation list is part of the v1-v3 cross-reader protocol. Keep
// the same source contracts as the independently runnable reference verifier.
func studyImplementation(ctx context.Context, dist string) (json.RawMessage, error) {
	root := filepath.Dir(dist)
	var entries []presetFile
	files := studyFiles{}
	for _, name := range []string{
		"components/http/comparison-plan.mjs", "components/http/dependency-lock.mjs", "components/http/common.mjs",
		"components/http/suite-evidence.mjs", "components/paired/core.mjs", "src/http-contracts.ts",
		"dist/http-contracts.js", "package.json", "release/dependency-lock.json",
	} {
		raw, err := studyRead(ctx, filepath.Join(root, name), 8<<20)
		if err != nil {
			return nil, err
		}
		files[name] = raw
		entries = append(entries, lockedFile(name, raw))
	}
	if err := checkedDependencyLock(root, files["package.json"], files["release/dependency-lock.json"]); err != nil {
		return nil, err
	}
	return orderedObjectJSON(evidenceObject{
		"kind": "http-comparison-planner-implementation", "files": entries,
		"dependencyNote": "package lock identifies dependencies; target runtime and installed-package integrity require controller verification",
	}, "kind files dependencyNote"), nil
}

func hasModeSetting(value any) bool {
	switch item := value.(type) {
	case evidenceObject:
		for k, v := range item {
			if k == "rest_execution_mode" || strings.HasSuffix(k, ".rest_execution_mode") || hasModeSetting(v) {
				return true
			}
		}
	case []any:
		for _, v := range item {
			if hasModeSetting(v) {
				return true
			}
		}
	}
	return false
}

func (s *comparisonSpec) sharedInputs(ctx context.Context, files studyFiles, dir string, freeze bool) error {
	for _, role := range sharedRoles {
		name := "inputs/" + role + ".json"
		entry := evidenceChild(s.shared, role)
		path := asText(entry["path"])
		if freeze {
			raw, err := studyRead(ctx, resolveStudyFile(dir, path), 8<<20)
			if err != nil {
				return err
			}
			files[name] = raw
		}
		if !freeze && path != name || files[name] == nil || entry["sha256"] != evidenceSHA(files[name]) {
			if freeze {
				return comparisonIssue("IDENTITY", "Shared identity file digest differs")
			}
			return comparisonIssue("IDENTITY", "Shared evidence identity differs")
		}
		data, err := comparisonJSON(files[name], role)
		if err != nil {
			return err
		}
		var obj evidenceObject
		if json.Unmarshal(data, &obj) != nil || obj == nil {
			return comparisonIssue("IDENTITY", "Shared identity evidence must be a JSON object")
		}
		if role == "settings" && hasModeSetting(obj) {
			return comparisonIssue("SETTINGS", "Shared settings must omit rest_execution_mode; it is injected only from the declared arm")
		}
	}
	return nil
}
func (p *comparisonProfile) suiteFiles(ctx context.Context, dir string, files studyFiles, freeze bool) (*httpSuite, error) {
	invalid := comparisonIssue("SUITE", "Frozen suite content, questions or answers differ")
	folder := filepath.Join(dir, "benchmark")
	suite, err := materializeHTTPSuite(folder)
	if err != nil {
		return nil, invalid
	}
	if err := p.verify(suite); err != nil {
		return nil, err
	}
	name := "benchmark/bundle.lock.json"
	if freeze {
		files[name], err = studyRead(ctx, filepath.Join(dir, name), 1<<20)
		if err != nil {
			return nil, err
		}
	}
	var lock struct{ Files []presetFile }
	if evidenceSHA(files[name]) != suite.SHA || json.Unmarshal(files[name], &lock) != nil {
		return nil, invalid
	}
	for _, entry := range lock.Files {
		name := "benchmark/" + entry.Path
		if freeze {
			files[name], err = studyRead(ctx, filepath.Join(dir, name), 2<<20)
			if err != nil {
				return nil, err
			}
		}
		if lockedFile(entry.Path, files[name]) != entry {
			return nil, comparisonIssue("SUITE", "Suite changed while it was copied")
		}
	}
	return suite, nil
}

func (p *comparisonProfile) targetFiles(ctx context.Context, dir string, files studyFiles, freeze bool) ([]presetFile, error) {
	name := "inputs/target-evidence.source.json"
	var err error
	if freeze {
		files[name], err = studyRead(ctx, filepath.Join(dir, "target-evidence.json"), 1<<20)
		if err != nil {
			return nil, err
		}
	}
	label := "source target evidence"
	if freeze {
		label = "target evidence"
	}
	raw, err := comparisonJSON(files[name], label)
	if err != nil {
		return nil, err
	}
	var m struct {
		SchemaVersion int
		Kind          string
		Files         []presetFile
	}
	if json.Unmarshal(raw, &m) != nil || m.SchemaVersion != 1 || m.Kind != "operator-supplied-target-evidence" || m.Files == nil || len(m.Files) > 32 {
		return nil, comparisonIssue("TARGET_EVIDENCE", "Unsupported HTTP target evidence manifest")
	}
	var targets []presetFile
	size := 0
	sourcePaths := []string{}
	for _, entry := range m.Files {
		sourcePaths = append(sourcePaths, entry.Path)
	}
	if !slices.Equal(sourcePaths, p.attachments) {
		if freeze {
			return nil, comparisonIssue("TARGET_EVIDENCE", "Profile and target-evidence inventory differ")
		}
		return nil, comparisonIssue("TARGET_EVIDENCE", "Original target evidence inventory differs from the source profile")
	}
	for i, entry := range m.Files {
		path := fmt.Sprintf("target/%03d.json", i)
		if freeze {
			files[path], err = studyRead(ctx, resolveStudyFile(dir, entry.Path), 8<<20)
			if err != nil {
				return nil, err
			}
		}
		actual := lockedFile(path, files[path])
		if files[path] == nil || entry.Bytes != actual.Bytes || entry.SHA256 != actual.SHA256 {
			if freeze {
				return nil, comparisonIssue("TARGET_EVIDENCE", "Target evidence file changed")
			}
			return nil, comparisonIssue("TARGET_EVIDENCE", "Original target evidence digests differ from the frozen attachments")
		}
		size += actual.Bytes
		if size > 32<<20 {
			return nil, comparisonIssue("TARGET_EVIDENCE", "Combined target evidence exceeds 32 MiB")
		}
		targets = append(targets, actual)
	}
	for _, role := range sharedRoles {
		name := "inputs/" + role + ".json"
		targets = append(targets, lockedFile(name, files[name]))
	}
	return targets, nil
}

func checkedArmProfiles(contracts map[string]json.RawMessage, built *frozenStudy, suite *httpSuite) error {
	for _, raw := range built.profiles {
		arm, err := comparisonProfileInput(contracts, raw)
		if err != nil {
			return err
		}
		if err := arm.verify(suite); err != nil {
			return err
		}
	}
	return nil
}
func (study *frozenStudy) summary(root, sha string) json.RawMessage {
	info := evidenceObject{"planDigest": study.digest, "contentDigest": sha, "armCount": study.count, "estimate": study.estimate,
		"samplingBounds": study.bounds, "executed": false, "performanceAccepted": false}
	if root != "" {
		info["directory"] = root
		info["nextAction"] = "Verify this plan, then bind its digest to a new controller execution before dispatch"
	} else {
		info["verified"] = true
	}
	return orderedObjectJSON(info, "directory verified planDigest contentDigest armCount estimate samplingBounds executed performanceAccepted nextAction")
}

func freezeComparison(ctx context.Context, dist, input, dir, out string) (json.RawMessage, error) {
	raw, err := studyRead(ctx, input, 256<<10)
	if err != nil {
		return nil, err
	}
	s, err := readComparisonSpec(raw)
	if err != nil {
		return nil, err
	}
	profile, err := studyRead(ctx, filepath.Join(dir, "profile.json"), 4<<20)
	if err != nil {
		return nil, err
	}
	contracts := installedConfigContracts(dist)
	p, err := comparisonProfileInput(contracts, profile)
	if err != nil {
		return nil, err
	}
	files := studyFiles{"inputs/profile.source.json": profile}
	suite, err := p.suiteFiles(ctx, dir, files, true)
	if err != nil {
		return nil, err
	}
	if err := s.sharedInputs(ctx, files, filepath.Dir(input), true); err != nil {
		return nil, err
	}
	targets, err := p.targetFiles(ctx, dir, files, true)
	if err != nil {
		return nil, err
	}
	implementation, err := studyImplementation(ctx, dist)
	if err != nil {
		return nil, err
	}
	built, err := s.build(p, files.inventory(), targets, implementation)
	if err != nil {
		return nil, err
	}
	if err := checkedArmProfiles(contracts, built, suite); err != nil {
		return nil, err
	}
	for name, value := range (evidenceObject{"request.json": built.request, "target-files.json": targets, "implementation.json": implementation, "plan.json": built.plan}) {
		if err := files.doc(name, value); err != nil {
			return nil, err
		}
	}
	for arm, profile := range built.profiles {
		files["profiles/"+arm+".json"] = profile
	}
	entries := files.inventory()
	size := 0
	for _, r := range entries {
		size += r.Bytes
	}
	if size > 64<<20 {
		return nil, comparisonIssue("OUTPUT_BUDGET", "Frozen plan exceeds 64 MiB")
	}
	sum := s.hash(entries)
	if s.hashError != nil {
		return nil, s.hashError
	}
	lock := orderedObjectJSON(evidenceObject{"schemaVersion": 1, "kind": "http-comparison-content-lock", "planDigest": built.digest, "contentDigest": sum, "files": entries}, "schemaVersion kind planDigest contentDigest files")
	encoded, err := prettyHTTPDocument(lock)
	if err != nil {
		return nil, err
	}
	if err := files.publish(ctx, out, "plan.lock.json", encoded); err != nil {
		return nil, err
	}
	return built.summary(out, sum), nil
}
