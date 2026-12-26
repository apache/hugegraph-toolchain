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
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestThroughputAdmissionBoundary(t *testing.T) {
	now := time.Now()
	p := throughputProgress{workDeadline: now.Add(time.Second)}
	if err := p.checkWindow("prepare-stage", false, now); err != nil {
		t.Fatalf("exactly one second remaining: %v", err)
	}
	for _, c := range []struct {
		cancelled bool
		code      string
	}{{false, "THROUGHPUT_DEADLINE"}, {true, "THROUGHPUT_CANCELLED"}} {
		var issue *configProblem
		if err := p.checkWindow("prepare-stage", c.cancelled, now.Add(time.Nanosecond)); !errors.As(err, &issue) || issue.Code != c.code {
			t.Fatalf("cancelled=%t: %v", c.cancelled, err)
		}
	}
	p.directory = filepath.Join(t.TempDir(), "absent")
	var fault *os.PathError
	if err := p.checkDisk("low disk"); !errors.As(err, &fault) || fault.Op != "statfs" || fault.Path != p.directory || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing attempt path: %v", err)
	}
}

func TestThroughputBudgetHandoffs(t *testing.T) {
	now := time.Now()
	p := throughputProgress{workDeadline: now.Add(25 * time.Second), cleanupReserve: 5 * time.Second}
	for _, c := range []struct {
		purpose          string
		after            time.Duration
		timeout, startup int64
	}{
		{"child", time.Second, 24000, 0},
		{"child", 25 * time.Second, 1000, 0},
		{"init-submit", 24 * time.Second, 1000, 0},
		{"provider", 0, 25000, 10000},
		{"provider", -30 * 24 * time.Hour, 86400000, 10000},
		{"provider", 26 * time.Second, 1000, 1},
		{"reader", 25*time.Second - time.Millisecond, 1, 0},
		{"report", 28 * time.Second, 2000, 0},
	} {
		reply, err := p.timeBudget(c.purpose, false, now.Add(c.after))
		if err != nil || reply.Limits.TimeoutMs != c.timeout || reply.Limits.StartupMs != c.startup {
			t.Fatalf("%s after %v: %+v, %v", c.purpose, c.after, reply.Limits, err)
		}
		if (c.purpose == "child" || c.purpose == "init-submit") && reply.Limits.DeadlineMs != p.workDeadline.UnixMilli() {
			t.Fatalf("deadline moved during %s: %+v", c.purpose, reply.Limits)
		}
	}
	for _, c := range []struct {
		purpose, code string
		after         time.Duration
		cancelled     bool
	}{
		{"init-submit", "THROUGHPUT_CANCELLED", 25 * time.Second, false},
		{"provider", "THROUGHPUT_CANCELLED", 0, true},
		{"reader", "THROUGHPUT_DEADLINE", 25*time.Second - time.Microsecond, false},
		{"report", "THROUGHPUT_DEADLINE", 30 * time.Second, false},
	} {
		var issue *configProblem
		if _, err := p.timeBudget(c.purpose, c.cancelled, now.Add(c.after)); !errors.As(err, &issue) || issue.Code != c.code {
			t.Fatalf("%s after %v: %v", c.purpose, c.after, err)
		}
	}
	p.finalized = true
	if _, err := p.timeBudget("child", false, now); err == nil {
		t.Fatal("received a child budget after finalization")
	}
	if _, err := p.timeBudget("report", true, now); err != nil {
		t.Fatalf("failed to budget a partial report after cancellation: %v", err)
	}
}
