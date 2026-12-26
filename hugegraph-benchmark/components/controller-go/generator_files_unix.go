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
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var generatorPrefixes = []string{"components/http", "components/http-go", "dist", "benchmarks/http-serving-v0.1", "release", "package.json", "node_modules/commander", "node_modules/zod"}

func generatorFailure(message string) error {
	return errors.New("Error: GENERATOR_EVIDENCE: " + message)
}
func generatorAssetFailure(message string) error {
	return errors.New("Error: GENERATOR_ASSETS: " + message)
}

// npm can hoist either dependency independently. Inventory paths always use
// package-relative names regardless of where the physical package was found.
func generatorMembers(root string, names []string) (map[string]string, error) {
	out := map[string]string{}
	for _, prefix := range []string{"node_modules/commander", "node_modules/zod"} {
		if !slices.ContainsFunc(names, func(n string) bool { return n == prefix || strings.HasPrefix(n, prefix+"/") }) {
			continue
		}
		for dir := root; ; dir = filepath.Dir(dir) {
			path := filepath.Join(dir, prefix)
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) && filepath.Dir(dir) != dir {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				return nil, checkpointFault("GENERATOR_SOURCE_TYPE", "Frozen source must contain regular files only", 2)
			}
			out[prefix] = path
			break
		}
	}
	return out, nil
}
func generatorMember(root, name string, deps map[string]string) string {
	for prefix, physical := range deps {
		if name == prefix || strings.HasPrefix(name, prefix+"/") {
			return filepath.Join(physical, strings.TrimPrefix(name, prefix))
		}
	}
	return filepath.Join(root, name)
}
func generatorInventory(ctx context.Context, root string, prefixes []string) ([]presetFile, error) {
	deps, err := generatorMembers(root, prefixes)
	if err != nil {
		return nil, err
	}
	files := []presetFile{}
	buf := make([]byte, 64<<10)
	for _, prefix := range prefixes {
		base := generatorMember(root, prefix, deps)
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.Name() == "__pycache__" || strings.HasSuffix(d.Name(), ".pyc") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return checkpointFault("GENERATOR_SOURCE_TYPE", "Frozen source must contain regular files only", 2)
			}
			rel, err := filepath.Rel(base, path)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(filepath.Join(prefix, rel))
			limit := int64(8 << 20)
			if nativeStudyBinary.MatchString(name) {
				limit = 32 << 20
			}
			if info.Size() > limit || len(files) >= 20000 {
				return checkpointFault("GENERATOR_SOURCE_BOUND", "Source member or inventory exceeds its size limit", 2)
			}
			digest, err := confirmationFileHash(ctx, path, info.Size(), buf)
			if err != nil {
				return err
			}
			files = append(files, presetFile{name, int(info.Size()), digest})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(files, func(a, b presetFile) int { return compareProtocolNames(a.Path, b.Path) })
	return files, nil
}

// The delivery lock covers every output. The generator plan also lists selected
// package and asset members, which can share their parent with unrelated files.
func checkGeneratorInventory(ctx context.Context, root string, raw json.RawMessage, exact, source bool) error {
	var files []presetFile
	if json.Unmarshal(raw, &files) != nil || files == nil || len(files) > 20000 {
		return generatorFailure("inventory bound")
	}
	names := make([]string, len(files))
	seen := map[string]bool{}
	for i, f := range files {
		if !localArtifactPath(f.Path) || filepath.Clean(f.Path) != f.Path || seen[f.Path] || f.Bytes < 0 || !lowerHexDigest(f.SHA256) {
			return generatorFailure("inventory path")
		}
		seen[f.Path], names[i] = true, f.Path
	}
	var deps map[string]string
	var err error
	if source {
		deps, err = generatorMembers(root, names)
		if err != nil {
			return err
		}
	}
	buf := make([]byte, 64<<10)
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		digest, e := confirmationFileHash(ctx, generatorMember(root, f.Path, deps), int64(f.Bytes), buf)
		if e != nil || digest != f.SHA256 {
			return generatorFailure("inventory hash: " + f.Path)
		}
	}
	if exact {
		actual, err := studyNames(ctx, root, 64, 20001)
		if err != nil {
			return err
		}
		delete(seen, "delivery.lock.json")
		for _, name := range actual {
			if name == "delivery.lock.json" {
				continue
			}
			if !seen[name] {
				return generatorFailure("complete evidence inventory")
			}
			delete(seen, name)
		}
		if len(seen) > 0 {
			return generatorFailure("complete evidence inventory")
		}
	}
	return nil
}

type generatorAssets struct {
	manifestSHA string
	bodies      map[string][]byte
	entries     map[string]evidenceObject
}

func generatorAssetBytes(data []byte, encoding string) ([]byte, error) {
	if encoding == "identity" {
		return data, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, (2<<20)+1))
}

func readGeneratorAssets(root evidenceRoot, suite *httpSuite) (*generatorAssets, error) {
	m, raw, err := root.document("assets.json", 131072)
	if err != nil {
		return nil, err
	}
	if !evidenceFields(m, evidenceObject{"schemaVersion": 1.0, "kind": "http-generator-calibration-assets", "performanceAccepted": false}) || !evSame(m["suite"], evidenceObject{"suiteId": suite.ID, "version": suite.Version, "bundleSha256": suite.SHA}) {
		return nil, generatorAssetFailure("identity")
	}
	entries := asList(m["entries"])
	if len(entries) != 11 || len(suite.Cases) != 11 || len(suite.Questions) != 11 {
		return nil, generatorAssetFailure("full eleven required")
	}
	a := &generatorAssets{manifestSHA: evidenceSHA(raw), bodies: map[string][]byte{}, entries: map[string]evidenceObject{}}
	for i, v := range entries {
		row := asObject(v)
		c := suite.Cases[i]
		request, err := jsJSON(c.Body)
		if err != nil {
			return nil, err
		}
		if row["id"] != c.ID || row["requestUtf8"] != string(request) || row["requestSha256"] != evidenceSHA(request) || row["answerSha256"] != c.Checks[1].Digest {
			return nil, generatorAssetFailure("request/answer binding")
		}
		body, err := suiteResponse(evDecode(suite.Questions[i]))
		if err != nil {
			return nil, err
		}
		variants := asObject(row["variants"])
		if !evOnly(variants, "identity gzip") {
			return nil, generatorAssetFailure("encodings")
		}
		for _, encoding := range []string{"identity", "gzip"} {
			file := asObject(variants[encoding])
			name := c.ID + "." + encoding + ".bin"
			if file["path"] != name {
				return nil, generatorAssetFailure("asset path")
			}
			data, err := root.bytes(name, 2<<20)
			if err != nil {
				return nil, err
			}
			if !evFileMatches(file, data) {
				return nil, generatorAssetFailure("asset digest")
			}
			decoded, err := generatorAssetBytes(data, encoding)
			if err != nil || !bytes.Equal(decoded, body) {
				return nil, generatorAssetFailure("independent full answer")
			}
			a.bodies[c.ID+"/"+encoding] = data
		}
		a.entries[c.ID] = row
	}
	names, err := os.ReadDir(root.root)
	if err != nil {
		return nil, err
	}
	if len(names) != 1+2*len(entries) {
		return nil, generatorAssetFailure("asset inventory")
	}
	return a, nil
}
