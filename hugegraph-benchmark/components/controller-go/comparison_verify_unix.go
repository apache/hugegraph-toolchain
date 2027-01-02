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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var lockedStudyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

func validStudyPath(name string) bool {
	return lockedStudyName.MatchString(name) && filepath.Clean(name) == name
}

// Bound both traversal and retained bytes. Never follow an input symlink or
// accept an unlocked file because it happens to be in the right directory.
func studyNames(ctx context.Context, root string, maxDepth, limit int) ([]string, error) {
	var paths []string
	var visit func(string, int) error
	visit = func(prefix string, depth int) error {
		if depth > maxDepth {
			return comparisonIssue("LOCK", "Unexpected nested plan content")
		}
		dir, err := os.Open(filepath.Join(root, prefix))
		if err != nil {
			return err
		}
		defer dir.Close()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := dir.ReadDir(64)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			for _, d := range entries {
				path := filepath.Join(prefix, d.Name())
				info, err := d.Info()
				if err != nil {
					return err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return comparisonIssue("LOCK", "Symlinks are forbidden in frozen plans")
				}
				if info.IsDir() {
					if err := visit(path, depth+1); err != nil {
						return err
					}
				} else {
					if !info.Mode().IsRegular() {
						return comparisonIssue("LOCK", "Frozen plans contain only regular files")
					}
					paths = append(paths, path)
					if len(paths) > limit {
						return comparisonIssue("LOCK", "Unexpected plan inventory size")
					}
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
		}
	}
	if err := visit("", 0); err != nil {
		return nil, err
	}
	slices.Sort(paths)
	return paths, nil
}

type comparisonLock struct {
	SchemaVersion                   int
	Kind, PlanDigest, ContentDigest string
	Files                           []presetFile
}

func readComparisonLock(ctx context.Context, root string) (*comparisonLock, studyFiles, error) {
	raw, err := studyRead(ctx, filepath.Join(root, "plan.lock.json"), 1<<20)
	if err != nil {
		return nil, nil, err
	}
	wire, err := comparisonJSON(raw, "plan lock")
	if err != nil {
		return nil, nil, err
	}
	var lock comparisonLock
	var obj viewObject
	if json.Unmarshal(wire, &lock) != nil || json.Unmarshal(wire, &obj) != nil || lock.SchemaVersion != 1 || lock.Kind != "http-comparison-content-lock" || lock.Files == nil || len(lock.Files) > 128 {
		return nil, nil, comparisonIssue("LOCK", "Invalid plan content lock")
	}
	sum, err := comparisonDigest(obj["files"])
	if err != nil || sum != lock.ContentDigest {
		return nil, nil, comparisonIssue("LOCK", "Invalid plan content lock")
	}
	total := int64(0)
	names := []string{"plan.lock.json"}
	seen := map[string]bool{"plan.lock.json": true}
	for _, f := range lock.Files {
		if !validStudyPath(f.Path) || seen[f.Path] || !digestPattern.MatchString(f.SHA256) || f.Bytes < 0 || f.Bytes > 64<<20 {
			return nil, nil, comparisonIssue("LOCK", "Invalid or duplicate locked path")
		}
		names = append(names, f.Path)
		seen[f.Path] = true
		total += int64(f.Bytes)
	}
	got, err := studyNames(ctx, root, 4, 128)
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(names)
	if !slices.Equal(names, got) {
		return nil, nil, comparisonIssue("LOCK", "Missing or unlisted plan content")
	}
	if total > 64<<20 {
		return nil, nil, comparisonIssue("OUTPUT_BUDGET", "Plan inventory exceeds 64 MiB")
	}
	files := studyFiles{}
	for _, entry := range lock.Files {
		data, err := studyRead(ctx, filepath.Join(root, entry.Path), 64<<20)
		if err != nil {
			return nil, nil, err
		}
		if actual := lockedFile(entry.Path, data); actual != entry {
			return nil, nil, comparisonIssue("LOCK", "Locked content changed")
		}
		files[entry.Path] = data
	}
	return &lock, files, nil
}

func verifyComparison(ctx context.Context, dist, root string) (json.RawMessage, error) {
	lock, files, err := readComparisonLock(ctx, root)
	if err != nil {
		return nil, err
	}
	return verifyLockedComparison(ctx, dist, root, lock, files)
}

func verifyLockedComparison(ctx context.Context, dist, root string, lock *comparisonLock, files studyFiles) (json.RawMessage, error) {
	s, err := readComparisonSpec(files["request.json"])
	if err != nil {
		return nil, err
	}
	implementation, err := studyImplementation(ctx, dist)
	if err != nil {
		return nil, err
	}
	if !evidenceEqual(implementation, files["implementation.json"]) {
		return nil, comparisonIssue("IMPLEMENTATION", "Current planner/contracts differ; use the frozen implementation or create a new plan")
	}
	contracts := installedConfigContracts(dist)
	p, err := comparisonProfileInput(contracts, files["inputs/profile.source.json"])
	if err != nil {
		return nil, err
	}
	suite, err := p.suiteFiles(ctx, root, files, false)
	if err != nil {
		return nil, err
	}
	if err = s.sharedInputs(ctx, files, root, false); err != nil {
		return nil, err
	}
	targets, err := p.targetFiles(ctx, root, files, false)
	if err != nil {
		return nil, err
	}
	expected, _ := jsJSON(targets)
	if !evidenceEqual(expected, files["target-files.json"]) {
		return nil, comparisonIssue("TARGET_EVIDENCE", "Target input references differ")
	}
	var inputs []presetFile
	for _, f := range lock.Files {
		if strings.HasPrefix(f.Path, "inputs/") || strings.HasPrefix(f.Path, "target/") || strings.HasPrefix(f.Path, "benchmark/") {
			inputs = append(inputs, f)
		}
	}
	// Required members have each been read and checked above, including
	// targets in the order declared by the original HTTP profile.
	if len(inputs) != 2+len(targets)+len(suiteEvidenceNames)+1 {
		return nil, comparisonIssue("LOCK", "Unexpected frozen source inventory")
	}
	built, err := s.build(p, inputs, targets, implementation)
	if err != nil {
		return nil, err
	}
	if err = checkedArmProfiles(contracts, built, suite); err != nil {
		return nil, err
	}
	if !evidenceEqual(files["plan.json"], built.plan) || built.digest != lock.PlanDigest {
		return nil, comparisonIssue("PLAN_CHANGED", "Schedule, conditions, identities, policy or budget differs from frozen inputs")
	}
	if s.version == 3 && len(lock.Files) != len(inputs)+len(s.arms)+4 {
		return nil, comparisonIssue("LOCK", "Version 3 plan contains undeclared profiles or members")
	}
	for arm, raw := range built.profiles {
		if !bytes.Equal(files["profiles/"+arm+".json"], raw) {
			return nil, comparisonIssue("PROFILE_CHANGED", "Arm profiles differ from the declared single-variable experiment")
		}
	}
	return built.summary("", lock.ContentDigest), nil
}

func comparisonEnvelope(data json.RawMessage, err error) (json.RawMessage, error) {
	if err == nil {
		return orderedObjectJSON(evidenceObject{"ok": true, "data": data}, "ok data"), nil
	}
	issue := &studyProblem{}
	if !errors.As(err, &issue) {
		issue = &studyProblem{"COMPARISON_IO_OR_CONTRACT_ERROR", "Plan cannot be read or written safely"}
	}
	failure := orderedObjectJSON(evidenceObject{"code": issue.code, "message": issue.message, "retryable": false, "nextAction": "Inspect inputs and partial evidence; use a new output directory for a new attempt"}, "code message retryable nextAction")
	f := checkpointFault("HTTP_COMPARISON_FAILED", "Comparison component failed; inspect its diagnostic and the same attempt", 6)
	f.Details = orderedObjectJSON(evidenceObject{"ok": false, "error": failure}, "ok error")
	return nil, f
}

// Honor explicit external adapters. A stock SDK, CLI or an installation
// without Node uses the same native freeze and independently recomputed plan.
func (r comparisonRequest) planner(ctx context.Context, dist string) (json.RawMessage, bool, error) {
	args := r.Args
	var data json.RawMessage
	var err error
	switch {
	case len(args) == 2 && args[0] == "--verify":
		dir, e := configAbs(args[1])
		if e != nil {
			return nil, false, nil
		}
		data, err = verifyComparison(ctx, dist, dir)
	case len(args) == 6:
		flags := map[string]string{}
		for i := 0; i < len(args); i += 2 {
			name, e := configAbs(args[i+1])
			if e != nil {
				return nil, false, nil
			}
			flags[args[i]] = name
		}
		if flags["--input"] == "" || flags["--out"] == "" || flags["--http-plan"] == "" {
			return nil, false, nil
		}
		data, err = freezeComparison(ctx, dist, flags["--input"], flags["--http-plan"], flags["--out"])
	default:
		return nil, false, nil
	}
	wire, err := comparisonEnvelope(data, err)
	return wire, true, err
}
