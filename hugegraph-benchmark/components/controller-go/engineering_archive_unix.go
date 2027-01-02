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
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A/A005 is a closed historical experiment. Verify only the published
// archive and review, without running programs or commands found in them.
const (
	aa005Review      = "local-review-v1"
	aa005Cohort      = "remote/run/cohort"
	aa005Plan        = aa005Cohort + "/calibration"
	aa005ManifestSHA = "a558e81bb9f8011f971de232d2afc11d26462d4ac9e842a38ab99d67dad158fe"
	aa005TransferSHA = "7819184488c7f8b388205495ef983e1d2efea122f97253256a3adfd663805914"
	aa005ReviewSHA   = "906787ab788dc6dd2ab6ea679ae1e009c1f80c42edfcd3ee341ed2e2ce94bf07"
	aa005PlanSHA     = "f56e1aba36c173d0d6b747c236227f04143fbe021a7ed5eda60afd8e8aa90300"
	aa005Method      = "prior independently replayed immutable evidence chain, no new raw analysis"
)

var aa005Executions = []string{"41b2084da3776375082f07f0d3b740a91ef34fe430bcee2312a075bb8b62223b", "58ee197e49c4feb3c53df382b48bc00704eb0b1d27aa947bea59ff9c856be595"}
var aa005IDs = []string{"http-aa-cohort-005-e1", "http-aa-cohort-005-e2"}

type aa005Archive struct {
	gateChecks
	ctx       context.Context
	root      string
	identity  os.FileInfo
	files     map[string]presetFile
	stamps    map[string]os.FileInfo
	trees     map[string][]string
	buffer    []byte
	used, cap int64
}

func aa005Member(name string) bool {
	return name != "" && len(name) <= 4096 && !filepath.IsAbs(name) && !strings.ContainsAny(name, "\x00\\") && strings.Count(name, "/") < 32 && localArtifactPath(name)
}
func (a *aa005Archive) alive() bool {
	if a.ctx.Err() != nil {
		a.need(false, "CANCELLED")
	}
	return a.err == nil
}
func (a *aa005Archive) stat(name string) os.FileInfo {
	a.need(aa005Member(name), "MEMBER")
	if !a.alive() {
		return nil
	}
	path := a.root
	parts := strings.Split(name, "/")
	for _, seg := range parts[:len(parts)-1] {
		path = filepath.Join(path, seg)
		info, err := os.Lstat(path)
		a.check(err)
		if err != nil || !info.IsDir() {
			a.need(false, "DIRECTORY")
			return nil
		}
	}
	st, err := os.Lstat(filepath.Join(a.root, name))
	a.check(err)
	if err != nil || !st.Mode().IsRegular() {
		a.need(false, "REGULAR_FILE")
		return nil
	}
	return st
}
func (a *aa005Archive) loadFile(name string, want *presetFile, collect bool) []byte {
	st := a.stat(name)
	if st == nil {
		return nil
	}
	size := st.Size()
	a.need(size >= 0 && size <= a.cap-a.used, "INPUT_BYTES")
	a.need(!collect || size <= 16<<20, "METADATA_BYTES")
	a.need(want == nil || int(size) == want.Bytes, "FILE_SIZE")
	if a.err != nil {
		return nil
	}
	path := filepath.Join(a.root, name)
	var data []byte
	var digest string
	var err error
	if collect {
		data, err = calibrationRead(a.ctx, path, size)
		digest = evidenceSHA(data)
	} else {
		digest, err = confirmationFileHash(a.ctx, path, size, a.buffer)
	}
	a.check(err)
	a.used += size
	after := a.stat(name)
	a.need(after != nil && sameAckFile(st, after) && st.Mode() == after.Mode(), "INPUT_CHANGED")
	a.need(want == nil || want.SHA256 == digest, "FILE_SHA256")
	if previous := a.stamps[name]; previous != nil {
		a.need(sameAckFile(st, previous) && st.Mode() == previous.Mode() && a.files[name].SHA256 == digest, "INPUT_CHANGED")
	}
	if a.err != nil {
		return nil
	}
	a.files[name], a.stamps[name] = presetFile{name, int(size), digest}, st
	return data
}
func (a *aa005Archive) json(name string, pin ...string) evidenceObject {
	var expected *presetFile
	if prev, ok := a.files[name]; ok {
		expected = &prev
	}
	data := a.loadFile(name, expected, true)
	if len(pin) > 0 && pin[0] != "" {
		a.need(a.files[name].SHA256 == pin[0], "PIN")
	}
	if a.err == nil {
		obj := evDecode(data)
		a.need(obj != nil, "JSON")
		return obj
	}
	return evidenceObject{}
}
func (a *aa005Archive) tree(dir string, expected []string, code string) {
	if !a.alive() {
		return
	}
	root := filepath.Join(a.root, dir)
	names := []string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !a.alive() {
			return a.err
		}
		if path == root {
			if !d.IsDir() {
				return evIssue("AA005_DIRECTORY")
			}
			return nil
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !aa005Member(name) {
			return evIssue("AA005_MEMBER")
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return evIssue("AA005_REGULAR_FILE")
		}
		if len(names) >= 10000 {
			return evIssue("AA005_INVENTORY_MEMBERS")
		}
		names = append(names, name)
		return nil
	})
	a.check(err)
	slices.Sort(names)
	slices.Sort(expected)
	a.need(slices.Equal(names, expected), code)
	if a.err == nil {
		a.trees[dir] = expected
	}
}
func (a *aa005Archive) rows(dir string, lock evidenceObject, count int) []string {
	rows := asList(lock["files"])
	a.need(len(rows) > 0 && len(rows) <= 10000, "LOCK_FILES")
	a.need(len(rows) == count, "LOCK_COUNT")
	names := []string{}
	seen := map[string]bool{}
	for _, v := range rows {
		if !a.alive() {
			break
		}
		row := asObject(v)
		name := asText(row["path"])
		a.need(aa005Member(name), "MEMBER")
		a.need(!seen[name] && evInt(row["bytes"], 0) && evSHA(row["sha256"]), "LOCK_ENTRY")
		if a.err != nil {
			break
		}
		seen[name] = true
		names = append(names, name)
		path := dir + "/" + name
		want := presetFile{path, int(evNumber(row, "bytes")), asText(row["sha256"])}
		if prev, ok := a.files[path]; ok {
			a.need(prev == want, "LOCK_CHAIN")
		} else {
			a.loadFile(path, &want, false)
		}
	}
	return names
}
func (a *aa005Archive) lock(path, pin, kind string, count int, extras ...string) evidenceObject {
	lock := a.json(path, pin)
	a.need(lock["schemaVersion"] == 1. && (kind == "" || lock["kind"] == kind), "LOCK_KIND")
	if evHas(lock, "contentDigest") {
		a.need(evHash(lock["files"]) == lock["contentDigest"], "CONTENT_DIGEST")
	}
	dir := filepath.Dir(path)
	names := a.rows(dir, lock, count)
	a.tree(dir, append(append(names, filepath.Base(path)), extras...), "EXACT_INVENTORY")
	return lock
}
func (a *aa005Archive) checkCommand(path, command string) evidenceObject {
	record := a.json(aa005Review + "/" + path + "-command.json")
	a.need(evidenceFields(record, evidenceObject{"exitCode": 0., "failure": nil}), "REPLAY_COMMAND")
	reply := evDecode([]byte(asText(record["stdout"])))
	a.need(reply["ok"] == true && reply["command"] == command, "REPLAY_REPLY")
	return asObject(reply["data"])
}
func (a *aa005Archive) finish() error {
	if !a.alive() {
		return a.err
	}
	root, err := os.Lstat(a.root)
	a.need(err == nil && root.IsDir() && os.SameFile(a.identity, root), "INPUT_CHANGED")
	for path, stamp := range a.stamps {
		if !a.alive() {
			return a.err
		}
		st := a.stat(path)
		a.need(st != nil && st.Mode() == stamp.Mode() && sameAckFile(stamp, st), "INPUT_CHANGED")
	}
	for path, names := range a.trees {
		a.tree(path, names, "INPUT_CHANGED")
	}
	a.alive()
	return a.err
}
func aa005Check(ctx context.Context, root string, cap int64) (engineeringPart, evidenceObject, error) {
	if cap < 1 || cap > 2<<30 {
		return engineeringPart{}, nil, evIssue("AA005_BYTES_ARGUMENT")
	}
	info, err := os.Lstat(root)
	if err != nil {
		return engineeringPart{}, nil, err
	}
	if !info.IsDir() {
		return engineeringPart{}, nil, evIssue("AA005_EVIDENCE_ROOT")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return engineeringPart{}, nil, err
	}
	a := &aa005Archive{gateChecks: gateChecks{prefix: "AA005"}, ctx: ctx, root: root, identity: info, files: map[string]presetFile{}, stamps: map[string]os.FileInfo{}, trees: map[string][]string{}, buffer: make([]byte, 1<<20), cap: cap}
	return a.verify()
}
