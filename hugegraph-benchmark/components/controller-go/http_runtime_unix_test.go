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
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRuntimePublicJSON(t *testing.T) {
	for _, pair := range [][2]string{
		{`{"x":1.0,"2":"two","1":"one","x":4.0}`, `{"1":"one","2":"two","x":4}`},
		{`[9007199254740993,1e309,-0.0,"\u4e2d","\ud83d\ude00"]`, `[9007199254740992,null,0,"中","😀"]`},
		{`{"detail":"\ud800"}`, `{"detail":"\ud800"}`},
	} {
		if got := string(runtimeWireValue(json.RawMessage(pair[0]))); got != pair[1] {
			t.Fatalf("got %s, want %s", got, pair[1])
		}
	}
}
func TestRuntimeDeadlineStopsComponent(t *testing.T) {
	dir := t.TempDir()
	py := filepath.Join(dir, "python")
	if err := os.WriteFile(py, []byte("#!/bin/sh\nexec sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HGBENCH_PYTHON", py)
	_, err := runRuntimeComponent(context.Background(), dir, []string{"describe"}, 50*time.Millisecond, 100*time.Millisecond)
	var fault *workflowFault
	if !errors.As(err, &fault) || fault.Code != "HTTP_RUNTIME_TIMEOUT" || fault.ExitCode != 6 {
		t.Fatalf("unexpected timeout: %v", err)
	}
}
