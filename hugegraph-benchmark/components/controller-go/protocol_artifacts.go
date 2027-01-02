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
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type protocolArtifact struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  string `json:"bytes"`
}
type artifactFault struct {
	Dest    string `json:"dest,omitempty"`
	Message string `json:"message,omitempty"`
	Code    string `json:"code,omitempty"`
	Op      string `json:"op,omitempty"`
	Path    string `json:"path,omitempty"`
}

type presetFileError struct{ fault *artifactFault }

func (e presetFileError) Error() string { return loaderFileDiagnostic(e.fault) }

func artifactIO(op, path string, err error) *artifactFault {
	return &artifactFault{Code: filesystemCode(err), Op: op, Path: path, Message: err.Error()}
}

func publicFilesystemError(op, path string, err error) error {
	fault := artifactIO(op, path, err)
	if fault.Code == "UNKNOWN" {
		return errProtocolCompatibility
	}
	return presetFileError{fault}
}

// libuv uses the same English system-error descriptions on macOS and Linux.
func loaderFileDiagnostic(f *artifactFault) string {
	names := map[string]string{
		"ENOENT": "no such file or directory", "EEXIST": "file already exists", "ENOTDIR": "not a directory", "EISDIR": "illegal operation on a directory", "EACCES": "permission denied", "EPERM": "operation not permitted", "EROFS": "read-only file system", "ENOSPC": "no space left on device", "ENAMETOOLONG": "name too long", "ELOOP": "too many symbolic links encountered", "EMFILE": "too many open files", "ENFILE": "file table overflow", "EIO": "i/o error",
	}
	if name, ok := names[f.Code]; ok {
		return fmt.Sprintf("Error: %s: %s, %s '%s'", f.Code, name, f.Op, f.Path)
	}
	return "Error: " + f.Message
}

func verifyShardFile(ctx context.Context, base string, a protocolArtifact, buf []byte) *artifactFault {
	path := base
	var leaf os.FileInfo
	for _, part := range strings.Split(a.Path, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return artifactIO("lstat", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return &artifactFault{Message: "Artifact paths must not contain symbolic links"}
		}
		leaf = info
	}
	mismatch := func() *artifactFault { return &artifactFault{Message: "Artifact byte count/type mismatch: " + a.Path} }
	if !leaf.Mode().IsRegular() || strconv.FormatInt(leaf.Size(), 10) != a.Bytes {
		return mismatch()
	}
	f, err := openEvidenceInput(path)
	if err != nil {
		return artifactIO("open", path, err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return artifactIO("fstat", path, err)
	}
	if !os.SameFile(leaf, opened) || opened.Size() != leaf.Size() {
		return mismatch()
	}
	// Check the full resolved path before hashing the opened descriptor.
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return artifactIO("realpath", path, err)
	}
	if resolved != path {
		return &artifactFault{Message: "Artifact paths must not contain symbolic links"}
	}
	h := sha256.New()
	var n int64
	for n < opened.Size() {
		if ctx.Err() != nil {
			return &artifactFault{Message: "Artifact verification cancelled"}
		}
		k, e := f.Read(buf[:min(int64(len(buf)), opened.Size()-n)])
		h.Write(buf[:k])
		n += int64(k)
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return artifactIO("read", path, e)
		}
	}
	end, err := f.Stat()
	if err != nil {
		return artifactIO("fstat", path, err)
	}
	if n != leaf.Size() || end.Size() != n {
		return mismatch()
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 || !opened.ModTime().Equal(end.ModTime()) {
		return &artifactFault{Message: "Artifact checksum mismatch: " + a.Path}
	}
	return nil
}

func verifyProtocolInputs(r io.Reader, w io.Writer) error {
	var request struct {
		Root      string
		Artifacts []protocolArtifact
	}
	in := json.NewDecoder(r)
	if err := in.Decode(&request); err != nil {
		return err
	}
	ctx, cancel := whileConnected(in)
	defer cancel()
	fault := verifyArtifactSet(ctx, request.Root, request.Artifacts)
	return json.NewEncoder(w).Encode(map[string]any{"action": "done", "result": fault})
}

func verifyArtifactSet(ctx context.Context, root string, artifacts []protocolArtifact) *artifactFault {
	var fault *artifactFault
	// The caller supplies the canonical root. Recheck it in this process.
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		fault = artifactIO("realpath", root, err)
	}
	if fault == nil {
		buf := make([]byte, 128<<10)
		for _, a := range artifacts {
			// POSIX treats a backslash as part of a filename. Windows also
			// accepts it as a separator, outside the slash-delimited protocol.
			if a.Path == "." || !fs.ValidPath(a.Path) || !filepath.IsLocal(filepath.FromSlash(a.Path)) ||
				(filepath.Separator != '/' && strings.Contains(a.Path, "\\")) {
				fault = &artifactFault{Message: "Artifact paths must be normalized relative paths without dot segments"}
				break
			}
			if fault = verifyShardFile(ctx, base, a, buf); fault != nil {
				break
			}
		}
	}
	return fault
}
