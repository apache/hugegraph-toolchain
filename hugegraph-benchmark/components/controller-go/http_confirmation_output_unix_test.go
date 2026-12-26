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
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConfirmationDestinationSeparatesMissingSourceThroughSymlink(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "data")
	if err = os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err = os.Symlink(data, alias); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(data, "next")
	if _, err = confirmationDestination(out, nil, []string{filepath.Join(alias, "next", "not-created")}); err == nil {
		t.Fatal("overlapping output accepted")
	}
	var f *workflowFault
	if !errors.As(err, &f) || f.Code != "HTTP_CONFIRMATION_OUTPUT_OVERLAP" {
		t.Fatal(err)
	}
	dir, err := confirmationDestination(filepath.Join(alias, "next-run"), nil, []string{out})
	if err != nil || dir != filepath.Join(data, "next-run") {
		t.Fatalf("%s %v", dir, err)
	}
	if _, err = reserveConfirmation(dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err = reserveConfirmation(dir, false); !errors.As(err, &f) || f.ExitCode != 4 {
		t.Fatal(err)
	}
}
