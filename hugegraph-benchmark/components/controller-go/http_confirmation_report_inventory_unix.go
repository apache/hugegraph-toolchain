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
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

var confirmationFileName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

type confirmationReportInventory struct {
	Root                  string
	MaxBytes              int64
	RemainingMilliseconds float64
	Files                 []presetFile
	Lock                  presetFile
}

func confirmationFileHash(ctx context.Context, path string, size int64, buf []byte) (string, error) {
	f, err := openEvidenceInput(path)
	if err != nil {
		return "", presetFileError{artifactIO("open", path, err)}
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", presetFileError{artifactIO("fstat", path, err)}
	}
	changed := confirmationFault("SOURCE_CHANGED", nil)
	if !before.Mode().IsRegular() || before.Size() != size {
		return "", changed
	}
	sum := sha256.New()
	var used int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		used += int64(n)
		if used > size {
			return "", changed
		}
		sum.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", presetFileError{artifactIO("read", path, err)}
		}
	}
	after, err := f.Stat()
	if err != nil {
		return "", presetFileError{artifactIO("fstat", path, err)}
	}
	if used != size || !sameAckFile(before, after) {
		return "", changed
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// Compare against the original locked snapshot twice, before and after
// independent replay. Even on mismatch, traverse to the end so a later budget
// or filesystem error has the original diagnostic precedence.
func (r confirmationReportInventory) matches(ctx context.Context) (bool, error) {
	expected := make(map[string]presetFile, len(r.Files)+1)
	match := true
	for i, f := range r.Files {
		if f.Path == r.Lock.Path || i > 0 && r.Files[i-1].Path >= f.Path {
			match = false
		}
		expected[f.Path] = f
	}
	expected[r.Lock.Path] = r.Lock
	buf := make([]byte, 64<<10)
	entries := 0
	var total int64
	var walk func(string, int) error
	walk = func(prefix string, depth int) error {
		if depth > 16 {
			return confirmationFault("REPORT_BUDGET", nil)
		}
		dir := filepath.Join(r.Root, prefix)
		f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return presetFileError{artifactIO("opendir", dir, err)}
		}
		defer f.Close()
		for {
			names, err := f.Readdirnames(32)
			if err != nil && err != io.EOF {
				return presetFileError{artifactIO("readdir", dir, err)}
			}
			for _, name := range names {
				if err := ctx.Err(); err != nil {
					return err
				}
				entries++
				if entries > 20000 {
					return confirmationFault("REPORT_BUDGET", nil)
				}
				if !confirmationFileName.MatchString(name) || name == "." || name == ".." {
					return confirmationFault("REPORT_PATH", nil)
				}
				rel := filepath.Join(prefix, name)
				path := filepath.Join(r.Root, rel)
				info, err := os.Lstat(path)
				if err != nil {
					return presetFileError{artifactIO("lstat", path, err)}
				}
				if info.IsDir() {
					if err = walk(rel, depth+1); err != nil {
						return err
					}
					continue
				}
				if !info.Mode().IsRegular() {
					return confirmationFault("REPORT_TYPE", nil)
				}
				total += info.Size()
				if total > r.MaxBytes || info.Size() > 32<<20 {
					return confirmationFault("REPORT_BUDGET", nil)
				}
				digest, err := confirmationFileHash(ctx, path, info.Size(), buf)
				if err != nil {
					return err
				}
				v, ok := expected[rel]
				if !ok || int64(v.Bytes) != info.Size() || v.SHA256 != digest {
					match = false
				}
				delete(expected, rel)
			}
			if err == io.EOF {
				return nil
			}
		}
	}
	if err := walk("", 0); err != nil {
		return false, err
	}
	return match && len(expected) == 0, nil
}

func confirmationReportInventorySDK() int {
	in := json.NewDecoder(os.Stdin)
	var r confirmationReportInventory
	if in.Decode(&r) != nil || !filepath.IsAbs(r.Root) || r.Lock.Path != "evidence.lock.json" || r.MaxBytes < 1<<20 || r.MaxBytes > 8<<30 || len(r.Files) > 20000 || r.RemainingMilliseconds > 86400000 {
		return commandError("INTERNAL_ERROR", "Invalid confirmation report inventory request", 6)
	}
	parent, stop := whileConnected(in)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, time.Duration(r.RemainingMilliseconds*float64(time.Millisecond)))
	defer cancel()
	ok, err := r.matches(ctx)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		err = confirmationFault("SOURCE_DEADLINE", nil)
	}
	if err != nil {
		return presetSDKResult("http.capacity.confirmation.inventory", nil, err)
	}
	return output("http.capacity.confirmation.inventory", ok, false)
}
