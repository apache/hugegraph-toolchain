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
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPartialThroughputPublication(t *testing.T) {
	raw := json.RawMessage(`{"status":"partial","preset":"quick","failure":{"message":"cost $$ and $& <missing>"},"incomplete":["stage"],"targetInitialization":{"requests":1},"initialization":{"status":"completed","evidenceVerified":true,"caseId":"first","responseMs":0},"targetDiagnostics":{"rows":[{"stage":"confirmation","reason":"no clock","gc":{"loggedPauses":0}}],"logs":[]},"charts":[{"SVG":"invented-chart"}]}`)
	log := []byte{0xef, 0xbb, 0xbf, 'a', 13, 10}
	opts := throughputPageOptions{Title: "HTTP", IncludeInitialization: true, RequestTimeoutMs: json.RawMessage("10000"), Attachments: []throughputAttachment{{"jvm/server.log", log}}}
	p, fault, err := preparePublication(nil, raw, nil, &opts)
	if fault != nil || err != nil {
		t.Fatalf("prepare: %v %v", fault, err)
	}
	dir := filepath.Join(t.TempDir(), "report")
	receipt, fault, err := p.publish(context.Background(), dir)
	if fault != nil || err != nil {
		t.Fatalf("publish: %v %v", fault, err)
	}
	data, err := os.ReadFile(receipt.Report)
	if err != nil {
		t.Fatal(err)
	}
	html := string(data)
	for _, s := range []string{"cost $$ and $&amp; &lt;missing&gt;", "No target measurement completed.", "Planned 1 sequential requests", "<td>first</td><td>—</td><td>0</td>", "<td>no clock</td><td>0</td><td>unknown</td>"} {
		if !strings.Contains(html, s) {
			t.Errorf("missing %q", s)
		}
	}
	if strings.Contains(html, "invented-chart") {
		t.Error("rendered chart supplied by state")
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.csv")); !os.IsNotExist(err) {
		t.Fatalf("unexpected partial CSV: %v", err)
	}
	copy, err := os.ReadFile(filepath.Join(dir, "target-diagnostics", "jvm", "server.log"))
	if err != nil || !bytes.Equal(copy, log) {
		t.Fatalf("archive differs: %v", err)
	}
	duplicate, _, err := p.publish(context.Background(), dir)
	if !os.IsExist(err) {
		t.Fatalf("reused output: %v %v", duplicate, err)
	}
	_, _, err = p.publish(context.Background(), filepath.Join(dir, "missing", "report"))
	if !os.IsNotExist(err) {
		t.Fatalf("created missing parent: %v", err)
	}
	opts.Attachments = nil
	opts.IncludeInitialization = false
	intro, _, err := throughputExtras(opts, raw)
	if err != nil || strings.Contains(intro, "no clock") || strings.Contains(intro, "Planned 1 sequential requests") {
		t.Fatalf("unexpected unverified sections: %v", err)
	}
}

func TestRetestDiagnosticsDisplay(t *testing.T) {
	raw := json.RawMessage(`{"cases":[{"caseId":"point","rows":[{"concurrency":4,"stage":"confirmation","repeat":0,"correctCompletedInWindowPerSecond":123,"correctResponseMs":{"p99":15.5}}],
 "calibrationCoverage":[{"pointHealth":{"retestStatus":"conditional","measurementThrottledUsec":177,"blockers":["measurement:driver-pressure-observed"]}}]}]}`)
	page, files, err := throughputExtras(throughputPageOptions{}, raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"有条件参考", "123.00", "15.5", "— / 177", "measurement:driver-pressure-observed"} {
		if !strings.Contains(page, v) {
			t.Errorf("missing %s", v)
		}
	}
	if len(files) != 1 || !strings.Contains(files[0][1], "#ba6800") {
		t.Fatal("missing conditional SVG point")
	}
}
