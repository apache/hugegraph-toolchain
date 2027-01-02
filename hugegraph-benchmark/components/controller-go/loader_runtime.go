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
	"fmt"
	"io"
	"os"
	"time"
)

func runtimeSignature(info os.FileInfo, sha string) string {
	dev, ino, changed, ok := loaderFileStamp(info)
	modified := info.ModTime()
	if !ok || !time.Unix(0, modified.UnixNano()).Equal(modified) || !time.Unix(0, changed.UnixNano()).Equal(changed) {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d:%d:%d:%d", sha, dev, ino, info.Size(), modified.UnixNano(), changed.UnixNano())
}
func verifyRuntimeFile(ctx context.Context, f controllerFile, cached string, buf []byte) (string, *artifactFault) {
	changed := &artifactFault{Code: "LOADER_COMPONENT_CHANGED", Message: "Tracked runtime file changed: " + f.Path}
	prior, err := os.Lstat(f.Path)
	if err != nil {
		return "", artifactIO("lstat", f.Path, err)
	}
	if !prior.Mode().IsRegular() {
		return "", changed
	}
	stamp := runtimeSignature(prior, f.SHA256)
	if stamp != "" && stamp == cached {
		return stamp, nil
	}
	file, err := openEvidenceInput(f.Path)
	if err != nil {
		return "", artifactIO("open", f.Path, err)
	}
	defer file.Close()
	same := func(other os.FileInfo) bool {
		return other.Mode().IsRegular() && os.SameFile(prior, other) && prior.Size() == other.Size() &&
			prior.ModTime().Equal(other.ModTime()) && runtimeSignature(other, f.SHA256) == stamp
	}
	opened, err := file.Stat()
	if err != nil {
		return "", artifactIO("fstat", f.Path, err)
	}
	if !same(opened) {
		return "", changed
	}
	h := sha256.New()
	n, err := io.CopyBuffer(h, cancellableFileReader{ctx, file}, buf)
	if err != nil {
		return "", artifactIO("read", f.Path, err)
	}
	if n != prior.Size() || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return "", changed
	}
	after, err := os.Lstat(f.Path)
	if err != nil {
		return "", artifactIO("lstat", f.Path, err)
	}
	if !same(after) {
		return "", changed
	}
	return stamp, nil
}

type checkedRuntime struct {
	Signatures []string       `json:"signatures,omitempty"`
	Fault      *artifactFault `json:"fault,omitempty"`
}

// A signature is reused only within the caller's import session. Keep entries
// positional so the SDK retains the exact original path as its cache key.
func checkLoaderRuntime(ctx context.Context, files []controllerFile, cached []string) checkedRuntime {
	var result checkedRuntime
	buf := make([]byte, 128<<10)
	for i, f := range files {
		if ctx.Err() != nil {
			result.Fault = &artifactFault{Message: "Loader runtime verification cancelled"}
			return result
		}
		var saved string
		if i < len(cached) {
			saved = cached[i]
		}
		stamp, fault := verifyRuntimeFile(ctx, f, saved, buf)
		if fault != nil {
			result.Fault = fault
			break
		}
		if cached != nil {
			result.Signatures = append(result.Signatures, stamp)
		}
	}
	return result
}

type loaderInputs struct {
	Root   string             `json:"root"`
	Inputs []protocolArtifact `json:"inputs"`
	Files  []controllerFile   `json:"files"`
	Cached []string           `json:"cached,omitempty"`
}

func (input loaderInputs) verify(ctx context.Context) checkedRuntime {
	if fault := verifyArtifactSet(ctx, input.Root, input.Inputs); fault != nil {
		return checkedRuntime{Fault: fault}
	}
	return checkLoaderRuntime(ctx, input.Files, input.Cached)
}
