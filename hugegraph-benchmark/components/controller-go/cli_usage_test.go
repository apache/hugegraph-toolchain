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

import "testing"

func TestCLIIntegerSyntax(t *testing.T) {
	const safe = 1<<53 - 1
	for raw, want := range map[string]int64{"": 0, "-0": 0, "+1.0": 1, "1e3": 1000, "\ufeff0x10\u2029": 16, "0b11": 3, "0o17": 15, "01": 1, "9007199254740991": safe} {
		got, ok := cliInteger(raw, false, 0, safe)
		if !ok || got != want {
			t.Errorf("Number(%q): %d, %t", raw, got, ok)
		}
	}
	for _, raw := range []string{"1_0", "0x+1", "-0x1", "1.1", "-1", "NaN", "Infinity", "1e500", "9007199254740992", "\u00851"} {
		if _, ok := cliInteger(raw, false, 0, safe); ok {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"1e1", "01", "+1", " 1", "0x1", "0", "1.0"} {
		if _, ok := cliInteger(raw, true, 0, 20); ok {
			t.Errorf("accepted non-canonical calibration value %q", raw)
		}
	}
	if got, ok := cliInteger("20", true, 1, 20); !ok || got != 20 {
		t.Fatal(got, ok)
	}
}

func TestCLIJSONLineSeparators(t *testing.T) {
	const value = "a\u2028b\\u2028c\u2029d\\u2029"
	const encoded = "\"a\u2028b\\\\u2028c\u2029d\\\\u2029\""
	for pretty, want := range map[bool]string{false: "[" + encoded + "]\n", true: "[\n  " + encoded + "\n]\n"} {
		line, err := jsJSONLine([]string{value}, pretty)
		if err != nil || string(line) != want {
			t.Fatalf("pretty=%t: got %q, want %q, err=%v", pretty, line, want, err)
		}
	}
}
