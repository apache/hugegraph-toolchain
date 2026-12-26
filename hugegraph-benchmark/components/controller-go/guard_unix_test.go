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

import "testing"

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
