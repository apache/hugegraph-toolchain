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

import "strings"

// A native dispatch is pinned to the producer's platform and source tree.
// Rebuilding the report on another machine must not substitute the reader's
// executable for the one mounted in the original driver.
func measurementController(impl evidenceObject, goRunner bool, source map[string]presetFile) error {
	controller := asObject(impl["controller"])
	sha := asText(controller["sha256"])
	platform, arch := asText(impl["platform"]), asText(impl["arch"])
	if goRunner {
		if arch != "amd64" && arch != "arm64" {
			return evIssue("HTTP_CONTROLLER_IDENTITY")
		}
		if arch == "amd64" {
			arch = "x64"
		}
	}
	name := "dist/native/" + platform + "-" + arch + "/hgbench"
	file := source[name]
	if !nativeStudyBinary.MatchString(name) || !evSHA(sha) || file.SHA256 != sha || file.Bytes <= 0 || file.Bytes > 32<<20 || !strings.HasPrefix(asText(controller["runtime"]), "go1.") {
		return evIssue("HTTP_CONTROLLER_IDENTITY")
	}
	if !evidenceFields(asObject(impl["workflow"]), evidenceObject{"analysis": "in-process", "layout": "planned-output"}) {
		return evIssue("HTTP_CONTROLLER_WORKFLOW")
	}
	if goRunner {
		if impl["schemaVersion"] != 2. || impl["engine"] != "go-http-v1" || evHas(impl, "nodeExecutableSha256") || evHas(impl, "node") || evAt(impl, "workflow.probes") != "registered Go runner per case" {
			return evIssue("HTTP_CONTROLLER_WORKFLOW")
		}
	} else if impl["schemaVersion"] != 1. || evAt(impl, "workflow.probes") != "shared Node runner process" {
		return evIssue("HTTP_CONTROLLER_WORKFLOW")
	}
	if evAt(evFind(impl["files"], "file", "hgbench"), "sha256") != sha {
		return evIssue("HTTP_IMPLEMENTATION_DIFFER")
	}
	return nil
}
