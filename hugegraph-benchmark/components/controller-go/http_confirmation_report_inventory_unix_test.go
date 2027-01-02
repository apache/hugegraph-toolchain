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
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConfirmationReportInventoryRechecksBytesWithinDeadline(t *testing.T) {
	dir := t.TempDir()
	add := func(path, data string) presetFile {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return presetFile{path, len(data), capacitySHA([]byte(data))}
	}
	a := add("a.json", "first")
	b := add("b.json", "second")
	lock := add("evidence.lock.json", "lock")
	req := confirmationReportInventory{Root: dir, MaxBytes: int64(a.Bytes + b.Bytes + lock.Bytes), Files: []presetFile{a, b}, Lock: lock}
	check := func(expected bool, code string) {
		t.Helper()
		ok, err := req.matches(context.Background())
		if code == "" {
			if err != nil || ok != expected {
				t.Fatalf("expected %v, got %v, %v", expected, ok, err)
			}
			return
		}
		var fault *workflowFault
		if !errors.As(err, &fault) || fault.Code != "HTTP_CONFIRMATION_"+code {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
	check(true, "")
	req.Files = []presetFile{b, a}
	check(false, "")
	req.Files = []presetFile{a, a, b}
	check(false, "")
	req.Files = []presetFile{a, b}
	add("b.json", "Second")
	check(false, "")
	req.MaxBytes--
	check(false, "REPORT_BUDGET")
	req.MaxBytes++
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := req.matches(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("deadline owner lost cancellation: %v", err)
	}
	if err := os.Symlink(filepath.Join(dir, "a.json"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	check(false, "REPORT_TYPE")
	if err := os.Remove(filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	add("invalid name", "")
	check(false, "REPORT_PATH")
}
