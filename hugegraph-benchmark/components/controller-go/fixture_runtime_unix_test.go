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
	"testing"
)

func TestFixtureNodeVersionFollowsLauncher(t *testing.T) {
	t.Setenv("HGBENCH_LAUNCHER_NODE_VERSION", "")
	t.Setenv("HGBENCH_NPM_NODE", "")
	if got := fixtureNodeVersion(context.Background()); got != "" {
		t.Fatal(got)
	}
	program := filepath.Join(t.TempDir(), "node")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n[ \"$1\" = -p ] && [ \"$2\" = process.version ] && echo v22.19.0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HGBENCH_NPM_NODE", program)
	if got := fixtureNodeVersion(context.Background()); got != "v22.19.0" {
		t.Fatal(got)
	}
	t.Setenv("HGBENCH_LAUNCHER_NODE_VERSION", "v22.20.0")
	if got := fixtureNodeVersion(context.Background()); got != "v22.20.0" {
		t.Fatal(got)
	}
}
