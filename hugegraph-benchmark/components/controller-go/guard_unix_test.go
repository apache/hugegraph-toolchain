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
    time.sleep(float(os.environ["LEADER_DELAY"]))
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
	for _, tc := range []struct {
		delay   string
		timeout int64
		want    string
	}{
		{"0", 5000, "EVIDENCE_WRITE_FAILED"},
		{"5", 800, "TASK_TIMEOUT"},
		{"5", 5000, "CANCELLED"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Setenv("LEADER_DELAY", tc.delay)
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			if tc.want == "CANCELLED" {
				timer := time.AfterFunc(800*time.Millisecond, func() { _, _ = io.WriteString(writer, "cancel\n") })
				defer timer.Stop()
			}
			dir := t.TempDir()
			plan := processPlan{Command: []string{"python3", "-c", script}, Cwd: dir, TimeoutMs: tc.timeout, TerminateGraceMs: 100, MaxLogBytes: 4096}
			start := time.Now()
			result := runComponent(dir, "", plan, bufio.NewScanner(reader), nil, true, nil)
			if result.Error == nil || result.Error.Code != tc.want || result.StdoutBytes == 0 || time.Since(start) > 3500*time.Millisecond {
				t.Fatalf("after %s: got %+v (error %v), want %s", time.Since(start), result, result.Error, tc.want)
			}
		})
	}
}
