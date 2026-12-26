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
	"fmt"
	"io"
	"reflect"
	"testing"
)

func TestMeasurementScheduleOrdersProbesAndCarriesActualRemainingBytes(t *testing.T) {
	s := measurementSchedule{Cases: 2, Loads: 2, Repeats: 2, ServiceChecks: true, MaxTraceBytes: 11}
	var visits []string
	err := s.run(func(step measurementStep, r *measurementReceipt) error {
		switch step.Action {
		case "probe":
			visits = append(visits, fmt.Sprintf("%s:%d", step.Phase, step.Remaining))
		case "measure":
			visits = append(visits, fmt.Sprintf("%s:%d/%d/%d:%d", step.ID, step.Repeat, step.Case, step.Load, step.Remaining))
		case "completed":
			visits = append(visits, step.ID)
			return nil
		}
		var bytes int64 = 1
		r.Bytes = &bytes
		r.Passed = true
		return nil
	})
	want := []string{"preflight:11", "r0001:0/0/0:10", "r0001", "r0002:0/0/1:9", "r0002", "r0003:0/1/0:8", "r0003", "r0004:0/1/1:7", "r0004", "r0005:1/0/0:6", "r0005", "r0006:1/0/1:5", "r0006", "r0007:1/1/0:4", "r0007", "r0008:1/1/1:3", "r0008", "postcheck:2"}
	if err != nil || !reflect.DeepEqual(visits, want) {
		t.Fatalf("actions %v, error %v", visits, err)
	}
}

func TestMeasurementStopsBeforeAcknowledgingOrDispatchingMore(t *testing.T) {
	s := measurementSchedule{Cases: 1, Loads: 1, Repeats: 2, ServiceChecks: true, MaxTraceBytes: 10}
	for _, tc := range []struct {
		name, stop, want string
		bytes            int64
		pass             bool
		visits           []string
	}{
		{"probe rejection", "preflight", "HTTP service probe failed; inspect partial probe evidence", 1, false, []string{"preflight"}},
		{"probe over budget", "preflight", "Probe exhausted workflow trace budget", 11, true, []string{"preflight"}},
		{"no room to start", "preflight", "Workflow trace budget exhausted", 10, true, []string{"preflight"}},
		{"run over budget", "measure", "Workflow trace budget exceeded", 11, true, []string{"preflight", "measure"}},
		{"source exit", "measure", "EOF", 0, true, []string{"preflight", "measure"}},
		{"late runner error", "completed", "runner failed", 1, true, []string{"preflight", "measure", "completed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			err := s.run(func(step measurementStep, r *measurementReceipt) error {
				a := step.Action
				if a == "probe" {
					a = step.Phase
				}
				got = append(got, a)
				n := int64(1)
				r.Bytes = &n
				r.Passed = true
				if a == tc.stop {
					n = tc.bytes
					r.Passed = tc.pass
					if tc.name == "source exit" {
						return io.EOF
					}
					if tc.name == "late runner error" {
						return errors.New("runner failed")
					}
				}
				return nil
			})
			if err == nil || err.Error() != tc.want || !reflect.DeepEqual(tc.visits, got) {
				t.Fatalf("actions %v, error %v", got, err)
			}
		})
	}
}
