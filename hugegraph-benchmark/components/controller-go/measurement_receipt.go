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

import "encoding/json"

// Use the same size limit as the original workload reader. Malformed or
// exceptional receipts keep the original diagnostics in the adapter.
func workloadResult(path string) ([]any, *int64) {
	raw, err := configFile(path, 8<<20)
	if err != nil {
		return nil, nil
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil || result["kind"] == "http-go-run-failure" ||
		!withinInt(result["traceBytes"], 0, maxJSSafeInteger) {
		return nil, nil
	}
	phases, ok := result["phases"].([]any)
	if !ok {
		return nil, nil
	}
	n := int64(result["traceBytes"].(float64))
	return phases, &n
}

func readProbeReceipt(path string) measurementReceipt {
	phases, size := workloadResult(path)
	if len(phases) == 0 {
		return measurementReceipt{}
	}
	phase, _ := phases[0].(map[string]any)
	counts := evidenceChild(phase, "counts")
	if phase == nil || counts == nil {
		return measurementReceipt{}
	}
	passed := phase["scheduled"] == 1.0 && phase["sent"] == 1.0 && phase["completed"] == 1.0 &&
		counts["ok"] == 1.0 && !jsTruthy(phase["failed"]) && !jsTruthy(phase["cancelled"])
	return measurementReceipt{Bytes: size, Passed: passed}
}

// A clean exit with a measured phase can advance immediately. A failure or
// cancelled run must go through the late-error path before dispatch continues.
func measuredReceipt(path string) *int64 {
	phases, size := workloadResult(path)
	measured := false
	for _, entry := range phases {
		phase, ok := entry.(map[string]any)
		if !ok || jsTruthy(phase["cancelled"]) {
			return nil
		}
		measured = measured || phase["name"] == "measurement"
	}
	if !measured {
		return nil
	}
	return size
}
