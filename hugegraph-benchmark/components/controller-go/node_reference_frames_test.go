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
	"strings"
	"testing"
)

func TestReferenceFrameJSON(t *testing.T) {
	for _, test := range []struct {
		raw  string
		code directClockFault
	}{
		{"\uFEFF" + `{"n":[{"x":1},{"x":2}]}`, ""},
		{`{"key":{"k":1,"\u006b":2}}`, "SR_DUPLICATE_JSON_KEY"},
		{strings.Repeat("[", 31) + "{}" + strings.Repeat("]", 31), ""},
		{strings.Repeat("[", 32) + "{}" + strings.Repeat("]", 32), "SR_JSON_DEPTH"},
		{`{"v":1e999}`, "SR_NONFINITE_JSON"},
		{`{"v":1} {"v":2}`, "SR_INVALID_JSON"},
	} {
		_, err := parseSanityFrame(test.raw)
		if test.code == "" && err != nil || test.code != "" && !errors.Is(err, test.code) {
			t.Errorf("%s: got %v, want %q", test.raw, err, test.code)
		}
	}
}
