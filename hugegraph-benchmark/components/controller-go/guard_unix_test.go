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
	"bufio"
	"io"
	"testing"
	"time"
)

func TestOnlyTerminalGroupMembers(t *testing.T) {
	for _, tc := range []struct {
		table string
		done  bool
	}{
		{"42 Z+\n18 S", true}, {"18 S", true}, {"42 Z\n42 S+", false}, {"42 R", false}, {"unexpected", false},
	} {
		if got := noLiveGroupMembers(tc.table, 42); got != tc.done {
			t.Errorf("table %q: done=%v", tc.table, got)
		}
	}
}

func TestGuardBoundsInheritedPipeDrain(t *testing.T) {
	// A separate session holds both log descriptors open after the leader exits.
	// The helper exits on a closed pipe, with its own deadline even on failure.
	script := `import os, time
r, w = os.pipe()
if os.fork():
    os.close(w)
    os.read(r, 1)
    os._exit(0)
os.setsid()
os.write(w, b"1")
end = time.monotonic() + 4
while time.monotonic() < end:
    try:
        os.write(1, b"x")
    except BrokenPipeError:
        break
    time.sleep(.05)
`
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	dir := t.TempDir()
	plan := processPlan{Command: []string{"python3", "-c", script}, Cwd: dir, TimeoutMs: 5000, TerminateGraceMs: 100, MaxLogBytes: 4096}
	start := time.Now()
	result := runComponent(dir, "", plan, bufio.NewScanner(reader), nil, false, nil)
	if result.Error == nil || result.Error.Code != "EVIDENCE_WRITE_FAILED" || time.Since(start) > 3*time.Second {
		t.Fatalf("unbounded or successful pipe drain after %s: %+v", time.Since(start), result)
	}
}
