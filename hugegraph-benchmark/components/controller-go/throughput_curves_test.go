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
	"strings"
	"testing"
)

func TestConcurrencyCurveFormatting(t *testing.T) {
	for value, want := range map[float64]string{0: "0.0", 0.25: "0.3", 1.25: "1.3", 2.55: "2.5", 1e21: "1e+21"} {
		if got := svgTenths(value); got != want {
			t.Errorf("axis mark %v = %s, want %s", value, got, want)
		}
	}
	// Equal-concurrency repeats preserve arrival order; only exploration
	// points are connected. Issues stay attached to their originating point.
	c := curveCase{"<&", []curvePoint{
		{"", "confirmation", 2, 3, 1.25, []string{"late&slow"}},
		{"", "exploration", 2, 0, 1.25, nil},
		{"", "confirmation", 2, 1, 0, nil},
		{"", "exploration", 1, 0, 1e-7, nil},
	}}
	result := concurrencySVG("图查询 SF1", "quick", c)
	for _, s := range []string{"图查询 SF1 quick / &lt;&amp;</title>", `fill="#d64b54"`, "late&amp;slow", "goodput=1e-7"} {
		if !strings.Contains(result, s) {
			t.Errorf("missing %q", s)
		}
	}
	if strings.Count(result, "<polyline") != 1 || strings.Count(result, "<circle") != 4 ||
		strings.Index(result, "repeat=3") >= strings.Index(result, "repeat=1") {
		t.Fatal("curve lost point order or stage")
	}
}
