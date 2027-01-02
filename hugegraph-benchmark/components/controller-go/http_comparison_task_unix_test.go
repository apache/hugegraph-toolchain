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
	"encoding/json"
	"testing"
)

func TestComparisonBudgetBinding(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		timeout         int
	}{
		{"total", `{"stopMs":1,"a":12,"budgetMode":"total","sealAndAnalyzeMs":3,"maxTotalMilliseconds":1000}`, `{"maxTotalMilliseconds":1000,"budgetMode":"total","stopMs":1,"sealAndAnalyzeMs":3,"a":12}`, 1000},
		{"legacy", `{"maxTotalMilliseconds":1000,"stopMs":1,"sealAndAnalyzeMs":3}`, `{"maxTotalMilliseconds":1000,"stopMs":1,"sealAndAnalyzeMs":3}`, 11004},
		{"extensions", `{"x":1,"9":3,"stopMs":4,"__proto__":{},"maxTotalMilliseconds":2000,"stopMs":1,"sealAndAnalyzeMs":3,"y":{"z":5}}`, `{"9":3,"maxTotalMilliseconds":2000,"stopMs":1,"sealAndAnalyzeMs":3,"x":1,"y":{"z":5}}`, 12004},
		{"bad mode", `{"maxTotalMilliseconds":1000,"stopMs":1,"sealAndAnalyzeMs":3,"budgetMode":null}`, "", 0},
		{"wrong type", `{"maxTotalMilliseconds":"1000","stopMs":1,"sealAndAnalyzeMs":3}`, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canonical, ms, ok := comparisonBudgets(json.RawMessage(tc.raw))
			if ok != (tc.want != "") || string(canonical) != tc.want || ms != tc.timeout {
				t.Fatalf("got %s, %d, %t", canonical, ms, ok)
			}
		})
	}
}
