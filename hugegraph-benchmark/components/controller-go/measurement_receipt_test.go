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
	"os"
	"path/filepath"
	"testing"
)

func TestWorkloadReceiptsPreservePhaseAndLateErrorAdmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.json")
	for _, tc := range []struct {
		name, body string
		measured   bool
		probe      string
	}{
		{"complete", `{"traceBytes":0,"phases":[{"name":"measurement","scheduled":1,"sent":1,"completed":1,"counts":{"ok":1}}]}`, true, "passed"},
		{"wrong-answer", `{"traceBytes":7,"phases":[{"name":"preflight","scheduled":1,"sent":1,"completed":1,"failed":1,"counts":{}}]}`, false, "failed"},
		{"cancelled", `{"traceBytes":7,"phases":[{"name":"measurement","cancelled":true,"counts":{}}]}`, false, "failed"},
		{"warmup-cancelled", `{"traceBytes":7,"phases":[{"name":"warmup","cancelled":true},{"name":"measurement"}]}`, false, "adapter"},
		{"runner-failure", `{"traceBytes":7,"kind":"http-go-run-failure","phases":[{"name":"measurement","counts":{}}]}`, false, "adapter"},
		{"wrong-types", `{"traceBytes":7,"phases":[{"name":"measurement","scheduled":"1","sent":1,"completed":1,"counts":{"ok":1}}]}`, true, "failed"},
		{"malformed", "{", false, "adapter"},
		{"absent-phases", `{"traceBytes":7}`, false, "adapter"},
		{"unsafe-size", `{"traceBytes":9007199254740992,"phases":[{"name":"measurement","counts":{}}]}`, false, "adapter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			if (measuredReceipt(path) != nil) != tc.measured {
				t.Fatal("incorrect measurement admission")
			}
			got := "adapter"
			if r := readProbeReceipt(path); r.Bytes != nil {
				got = "failed"
				if r.Passed {
					got = "passed"
				}
			}
			if got != tc.probe {
				t.Fatalf("probe %s, expected %s", got, tc.probe)
			}
		})
	}
}
