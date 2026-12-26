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
	"strings"
	"testing"
)

func TestStudyControllerBindsProducerNotReader(t *testing.T) {
	sha := strings.Repeat("a", 64)
	path := "dist/native/linux-x64/hgbench"
	archive := map[string]presetFile{path: {path, 100, sha}}
	raw := evRecord("schemaVersion engine platform arch workflow controller files", 2, "go-http-v1", "linux", "amd64",
		evRecord("analysis layout probes", "in-process", "planned-output", "registered Go runner per case"),
		evRecord("runtime sha256", "go1.25.1", sha), []evidenceObject{{"file": "hgbench", "sha256": sha}})
	if err := measurementController(evDecode(raw), true, archive); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(evidenceObject){
		"platform":     func(v evidenceObject) { v["platform"] = "darwin" },
		"other engine": func(v evidenceObject) { v["nodeExecutableSha256"] = sha },
		"binary":       func(v evidenceObject) { asObject(v["controller"])["sha256"] = strings.Repeat("b", 64) },
		"layout":       func(v evidenceObject) { asObject(v["workflow"])["layout"] = "in-place" },
		"missing file": func(v evidenceObject) { v["files"] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			v := evDecode(raw)
			change(v)
			if measurementController(v, true, archive) == nil {
				t.Fatal("accepted substituted implementation")
			}
		})
	}
}
