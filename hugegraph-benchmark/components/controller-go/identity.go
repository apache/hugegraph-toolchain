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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode/utf16"
)

var escapedSurrogate = regexp.MustCompile(`\\u[dD][89a-fA-F][0-9a-fA-F]{2}`)

func filesystemCode(err error) string {
	for _, e := range []struct {
		code syscall.Errno
		name string
	}{
		{syscall.EEXIST, "EEXIST"}, {syscall.ENOTDIR, "ENOTDIR"}, {syscall.EISDIR, "EISDIR"}, {syscall.EACCES, "EACCES"}, {syscall.EPERM, "EPERM"}, {syscall.ENOENT, "ENOENT"}, {syscall.EROFS, "EROFS"}, {syscall.ENOSPC, "ENOSPC"}, {syscall.ENAMETOOLONG, "ENAMETOOLONG"}, {syscall.ELOOP, "ELOOP"}, {syscall.EMFILE, "EMFILE"}, {syscall.ENFILE, "ENFILE"}, {syscall.EIO, "EIO"},
	} {
		if errors.Is(err, e.code) {
			return e.name
		}
	}
	return "UNKNOWN"
}

func localArtifactPath(path string) bool {
	return fs.ValidPath(path) && path != "." && !strings.Contains(path, "\\") && filepath.IsLocal(filepath.FromSlash(path))
}

func fileDigest(path string) (string, int64, error) {
	return fileDigestContext(context.Background(), path)
}

func fileDigestContext(ctx context.Context, path string) (string, int64, error) {
	raw, n, err := fileHashBytes(ctx, path)
	return hex.EncodeToString(raw), n, err
}

func fileHashBytes(ctx context.Context, path string) ([]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, cancellableFileReader{ctx, f})
	return hash.Sum(nil), n, err
}

type controllerFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func controllerFiles(ctx context.Context, dist string) ([]controllerFile, error) {
	names := []string{"cli", "legacy-cli", "command-registry", "command-catalog", "native-controller", "native-task-plan", "native-schedule", "contracts", "io", "plans", "components", "store", "worker", "sf100", "sf100-protocol", "sf100-checkpoints", "sf100-loader", "benchmark-spec", "task-contracts", "task-list", "tasks"}
	paths := make([]string, 0, len(names)+3)
	for _, name := range names {
		paths = append(paths, filepath.Join(dist, name+".js"))
	}
	bin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	bin, err = filepath.EvalSymlinks(bin)
	if err != nil {
		return nil, err
	}
	paths = append(paths, filepath.Join(dist, "command-catalog.json"), filepath.Join(filepath.Dir(dist), "components/controller-go/commands.json"), bin)
	var files []controllerFile
	for _, p := range paths {
		sum, _, err := fileDigestContext(ctx, p)
		if err != nil {
			return nil, err
		}
		files = append(files, controllerFile{p, sum})
	}
	return files, nil
}

// v1 uses ECMAScript's UTF-16 lexical order, including for paths outside the BMP.
func sortJSPaths(paths []string) {
	slices.SortFunc(paths, func(a, b string) int { return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b))) })
}

type buildIdentity struct {
	Version         string `json:"version"`
	BuildID         string `json:"buildId"`
	SourceSHA256    string `json:"sourceSha256"`
	State           string `json:"state"`
	ReportVersion   int    `json:"reportVersion"`
	HTTPRawVersions []int  `json:"httpRawVersions"`
}

// Use the report format's original file inventory and hash path NUL digest
// records. Recompute the identity so a modified release is shown as development.
func identifyBuild(root string) (buildIdentity, error) {
	var id buildIdentity
	files := []string{"package.json", "release/dependency-lock.json", "tools/hgbench.sh", "tools/install-launcher.mjs"}
	for _, dir := range []string{"src", "dist", "components"} {
		base := filepath.Join(root, dir)
		info, err := os.Lstat(base)
		if err != nil {
			return id, err
		}
		if !info.IsDir() {
			return id, fs.ErrInvalid
		}
		err = filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			switch filepath.Ext(entry.Name()) {
			case ".ts", ".js", ".mjs", ".json", ".go", ".py", ".map", ".mod", ".sum":
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return id, err
		}
	}
	sortJSPaths(files)
	hash := sha256.New()
	for _, name := range files {
		raw, _, err := fileHashBytes(context.Background(), filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return id, err
		}
		io.WriteString(hash, name+"\x00")
		hash.Write(raw)
	}
	pkg, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return id, err
	}
	var manifest struct{ Version string }
	if err = json.Unmarshal(pkg, &manifest); err != nil {
		return id, err
	}
	id = buildIdentity{Version: manifest.Version, SourceSHA256: hex.EncodeToString(hash.Sum(nil)), State: "development", ReportVersion: 2, HTTPRawVersions: []int{1, 2, 3}}
	id.BuildID = "sha256:" + id.SourceSHA256
	raw, err := os.ReadFile(filepath.Join(root, "release", "build.json"))
	if errors.Is(err, os.ErrNotExist) {
		return id, nil
	}
	if err != nil {
		return id, err
	}
	var stamp struct{ SourceSHA256 string }
	if err = json.Unmarshal(raw, &stamp); err != nil {
		return id, err
	}
	if stamp.SourceSHA256 == id.SourceSHA256 {
		id.State = "release"
	}
	return id, nil
}
