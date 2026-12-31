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
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNodeClockIntegerDiagnostics(t *testing.T) {
	for _, v := range []any{nil, 123.0, "-1", "01"} {
		_, err := nodeClockInteger(v, "runtime.files.component.inode", "fs.fstat")
		var code directClockFault
		if !errors.As(err, &code) || code != "DIRECT_CLOCK_INTEGER_PRECISION" || !strings.Contains(err.Error(), "field=runtime.files.component.inode type=") || !strings.HasSuffix(err.Error(), "source=fs.fstat") {
			t.Fatal(err)
		}
	}
	const value = "18446744073709551615"
	if n, err := nodeClockInteger(value, "runtime.files.component.inode", "fs.fstat"); err != nil || n.String() != value {
		t.Fatal(n, err)
	}
}

func TestPartialLinuxIdentity(t *testing.T) {
	proc := map[string]any{"bootId": "11111111-1111-1111-1111-111111111111", "startTicks": "10", "pidNamespace": "pid:[1]", "mntNamespace": "mnt:[2]", "cgroupNamespace": "cgroup:[3]"}
	if problem := linuxClockProblem(proc, false); problem != "" {
		t.Fatal(problem)
	}
	if problem := linuxClockProblem(proc, true); problem != "invalid timeNamespace (/proc/self/ns/time)" {
		t.Fatal(problem)
	}
	for _, bad := range []any{nil, "", "pid:[4]", 2.0} {
		proc["timeNamespace"] = bad
		if problem := linuxClockProblem(proc, false); problem == "" {
			t.Fatalf("accepted %v", bad)
		}
	}
	proc["timeNamespace"] = "time:[4]"
	if problem := linuxClockProblem(proc, true); problem != "" {
		t.Fatal(problem)
	}
	delete(proc, "pidNamespace")
	if problem := linuxClockProblem(proc, false); problem != "invalid pidNamespace (/proc/self/ns/pid)" {
		t.Fatal(problem)
	}
	h := (throughputObservation{Correct: 20, Issues: []string{"measurement:go-time-namespace-unavailable"}}).health()
	if !h.Eligible || len(h.Unknown) != 1 || h.Qualification != "observation-only" {
		t.Fatal(h)
	}
}

func TestGoMonotonicEvidenceIntersectsAllBrackets(t *testing.T) {
	c := goClockBracket{linux: true}
	point := func(ms float64, before, after string) map[string]any {
		return map[string]any{"sinceOriginMs": ms, "beforeNs": before, "afterNs": after}
	}
	for _, p := range []map[string]any{point(0, "9999999999990000000", "9999999999990000010"), point(1, "9999999999991000000", "9999999999991000005")} {
		if issue := c.observe(p); issue != "" {
			t.Fatal(issue)
		}
	}
	if issue := c.observe(point(2, "9999999999994000000", "9999999999994000010")); issue != "Go elapsed and raw Linux monotonic brackets disagree" {
		t.Fatal(issue)
	}
	for _, n := range []string{"-1", "01", "1.5", "10000000000000000000"} {
		c := goClockBracket{linux: true}
		if issue := c.observe(point(0, n, n)); issue != "invalid monotonic nanoseconds" {
			t.Fatal(n, issue)
		}
	}
	other := goClockBracket{}
	if issue := other.observe(map[string]any{"sinceOriginMs": 0.0, "error": "unsupported", "beforeNs": nil}); issue != "non-Linux clock unavailable evidence differs" {
		t.Fatal(issue)
	}
}

func TestGoResourceEvidenceReconcilesRawCounters(t *testing.T) {
	policy := map[string]any{"cpuQuotaCores": 2.0, "gomaxprocs": 2.0, "maxRssBytes": 1048576.0}
	var phase map[string]any
	err := json.Unmarshal([]byte(`{"name":"measurement","elapsedMs":2,"eventLoopUtilization":null,"eventLoopDelayMs":null,"late":0,"averageCpuCores":0.5,"maxRssKiB":1024,
    "resources":{"contract":"go-process-cgroup-v1","nodeEluApplicable":false,"gomaxprocs":2,"declaredQuotaCores":2,"declaredMaxRssBytes":1048576,
    "start":{"heapAllocBytes":1,"heapSysBytes":2,"numGc":3,"gcPauseNs":4,"goroutines":5,"cpuUsec":100,"maxRssKiB":1020,"quotaCores":2,"cgroupPath":"/fixture","cgroup":{"throttled_usec":2}},
    "end":{"heapAllocBytes":0,"heapSysBytes":2,"numGc":4,"gcPauseNs":6,"goroutines":2,"cpuUsec":1100,"maxRssKiB":1024,"quotaCores":2,"cgroupPath":"/fixture","cgroup":{"throttled_usec":5}},
    "numGc":1,"gcPauseNs":2,"cpuFractionOfDeclaredQuota":0.25,"throttledUsec":3}}`), &phase)
	if err != nil {
		t.Fatal(err)
	}
	if issue := verifyGoResources(phase, policy); issue != "" {
		t.Fatal(issue)
	}
	if got := goPhaseIssues(phase, policy); !reflect.DeepEqual(got, []string{"measurement:driver-pressure-observed"}) {
		t.Fatal(got)
	}
	r := evidenceChild(phase, "resources")
	a := evidenceChild(r, "start")
	for _, tc := range []struct {
		obj  map[string]any
		k    string
		v    any
		want string
	}{
		{phase, "eventLoopUtilization", 0.0, "resource engine/declared limits differ"},
		{a, "goroutines", 0.0, "invalid Go runtime resource snapshot"}, {a, "cgroup", []any{}, "invalid process/cgroup counters"},
		{r, "gcPauseNs", 1.0, "GC accounting differs"}, {phase, "averageCpuCores", 0.6, "CPU accounting differs"},
		{r, "throttledUsec", 0.0, "throttling accounting differs"}, {phase, "maxRssKiB", nil, "RSS accounting differs"},
	} {
		old := tc.obj[tc.k]
		tc.obj[tc.k] = tc.v
		if got := verifyGoResources(phase, policy); got != tc.want {
			t.Errorf("%s: %s", tc.k, got)
		}
		tc.obj[tc.k] = old
	}
	a["cpuUsec"] = -1.0
	if got := verifyGoResources(phase, policy); got != "unavailable CPU invented" {
		t.Fatal(got)
	}
	phase["averageCpuCores"] = nil
	r["cpuFractionOfDeclaredQuota"] = nil
	if got := verifyGoResources(phase, policy); got != "" {
		t.Fatal(got)
	}
}
