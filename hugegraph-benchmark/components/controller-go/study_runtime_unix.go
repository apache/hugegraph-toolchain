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
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

type studyRuntime struct {
	source, node map[string]presetFile
	runtime      evidenceObject
}

func (dir evidenceRoot) controllerRuntime(sources evidenceRoot, ex evidenceObject, content string) (*studyRuntime, error) {
	lock, raw, err := dir.document("runtime.lock.json", 8<<20)
	if err != nil {
		return nil, err
	}
	if evidenceSHA(raw) != ex["runtimeDigest"] || !withinInt(lock["schemaVersion"], 1, 2) || !evidenceFields(lock, evidenceObject{"kind": "http-comparison-runtime-lock", "planDigest": ex["planDigest"]}) || evAt(lock, "runtime.path") != "runtime.json" {
		return nil, evIssue("CONTROLLER_RUNTIME_LOCK")
	}
	rt, raw, err := dir.document("runtime.json", 16<<20)
	if err != nil {
		return nil, err
	}
	if !evFileMatches(lock["runtime"], raw) || !evidenceFields(rt, evidenceObject{"schemaVersion": lock["schemaVersion"], "kind": "http-comparison-runtime-plan", "planDigest": ex["planDigest"], "planContentDigest": content}) ||
		rt["schemaVersion"] == 2.0 && evAt(rt, "settings.schemaVersion") != 2.0 || !evSHA(rt["componentSha256"]) {
		return nil, evIssue("CONTROLLER_RUNTIME_IDENTITY")
	}
	result := &studyRuntime{runtime: rt}
	ids := asObject(rt["identities"])
	result.source, err = buildInventory(ids["source"])
	if err != nil {
		return nil, err
	}
	result.node, err = buildInventory(ids["node"])
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"hostPython", "dockerExecutable"} {
		entry := asObject(ids[key])
		if !strings.HasPrefix(asText(entry["path"]), "/") || !evInt(entry["bytes"], 1) || !evSHA(entry["sha256"]) {
			return nil, evIssue("CONTROLLER_EXECUTABLE_IDENTITY")
		}
	}
	source, err := sources.bytes("comparison-workflow.py", 8<<20)
	if err != nil {
		return nil, err
	}
	// The previous controller launched the same v1 evidence protocol via
	// the Node shim. Its exact content remains a supported offline source.
	const previousOwner = "f5ae935c2634dc5c7951eeb46c76c9336a17a2796279fd6c010f1fb9139ce768"
	if rt["componentSha256"] != result.source["components/http/comparison-workflow.py"].SHA256 ||
		(rt["componentSha256"] != evidenceSHA(source) && rt["componentSha256"] != previousOwner) {
		return nil, evIssue("CONTROLLER_COMPONENT_IDENTITY")
	}
	return result, nil
}

type studyRaw struct {
	stage  rawStageResult
	raw    viewObject
	report evidenceObject
	runs   []any
	lock   string
}

func targetlessProfile(p evidenceObject) evidenceObject {
	out := maps.Clone(p)
	if out != nil {
		t := maps.Clone(asObject(out["target"]))
		if t != nil {
			t["evidenceFiles"] = []any{}
			out["target"] = t
		}
	}
	return out
}
func (rt *studyRuntime) registeredBinary(dir evidenceRoot, profile evidenceObject) error {
	binary := asObject(evAt(profile, "executor.binary"))
	if !reflect.DeepEqual(evAt(rt.runtime, "settings.executor.binary"), binary) {
		return evIssue("HTTP_GO_EXECUTOR_DIFFER")
	}
	id := asObject(evAt(rt.runtime, "identities.goBinary"))
	if evAt(profile, "executor.hostIdentityGate") != true || !evidenceFields(id, evidenceObject{"path": binary["path"], "sha256": binary["sha256"]}) || !withinInt(id["bytes"], 1, 32<<20) {
		return evIssue("HTTP_GO_BINARY_IDENTITY")
	}
	const prefix = "components/http-go/"
	var files []presetFile
	for name, f := range rt.source {
		if strings.HasPrefix(name, prefix) && (strings.HasSuffix(name, ".go") || name == prefix+"go.mod") {
			f.Path = name[len(prefix):]
			files = append(files, f)
		}
	}
	slices.SortFunc(files, func(a, b presetFile) int { return strings.Compare(a.Path, b.Path) })
	if len(files) == 0 || evHash(files) != binary["sourceSha256"] {
		return evIssue("HTTP_GO_SOURCE_IDENTITY")
	}
	reg, err := dir.object("executor.json")
	if err != nil {
		return err
	}
	if !evSame(reg["sourceFiles"], files) {
		return evIssue("HTTP_GO_SOURCE_REGISTRATION")
	}
	if reg["toolchainLockSha256"] != rt.source["release/http-go-toolchain.json"].SHA256 {
		return evIssue("HTTP_GO_TOOLCHAIN_LOCK")
	}
	return nil
}

func (rt *studyRuntime) httpRaw(dir evidenceRoot, profile evidenceObject, targets []any, s sharedStudy) (*studyRaw, error) {
	stage, err := readNativeRawStage(dir.ctx, dir.root, nil)
	if err != nil {
		return nil, err
	}
	report := evDecode(stage.Analysis)
	actual := asObject(report["profile"])
	if !reflect.DeepEqual(targetlessProfile(actual), targetlessProfile(profile)) {
		return nil, evIssue("HTTP_PROFILE_DIFFER")
	}
	if actual["repeats"] != 1.0 || actual["serviceChecks"] != true {
		return nil, evIssue("HTTP_REQUIRED_CHECKS")
	}
	target, err := dir.object("target-evidence.json")
	if err != nil {
		return nil, err
	}
	targetFiles := asList(target["files"])
	if len(targetFiles) != len(targets) {
		return nil, evIssue("HTTP_TARGET_IDENTITY")
	}
	for i, f := range targets {
		t := asObject(f)
		if !evidenceFields(asObject(targetFiles[i]), evidenceObject{"bytes": t["bytes"], "sha256": t["sha256"]}) {
			return nil, evIssue("HTTP_TARGET_IDENTITY")
		}
	}
	impl, err := dir.object("implementation.json")
	if err != nil {
		return nil, err
	}
	goRunner := profile["schemaVersion"] == 2.0
	if goRunner != (rt.runtime["schemaVersion"] == 2.0) {
		return nil, evIssue("HTTP_RUNTIME_ENGINE_DIFFER")
	}
	if goRunner {
		if err = rt.registeredBinary(dir, profile); err != nil {
			return nil, err
		}
	}
	native := evHas(impl, "controller")
	if !goRunner || !native {
		if !reflect.DeepEqual(impl["node"], evAt(s.environment, "node.version")) || impl["nodeExecutableSha256"] != rt.node["bin/node"].SHA256 {
			return nil, evIssue("HTTP_NODE_IDENTITY")
		}
	}
	names := []string{"workflow.mjs", "runner.mjs", "trace-writer.mjs", "direct-phase-clock.mjs", "runner-sanity.mjs", "phase-clock-reference.py", "clock-correlation.mjs", "analyzer.mjs", "report-view.mjs", "build-info.mjs", "common.mjs", "suite-evidence.mjs", "probe.mjs"}
	extra := 0
	if native {
		if err = measurementController(impl, goRunner, rt.source); err != nil {
			return nil, err
		}
		extra = 1
		names = nil
		if !goRunner {
			names = nodeMeasurementPrograms
		}
	} else if goRunner {
		names = append(names, "go-engine.mjs")
	}
	if len(asList(impl["files"])) != len(names)+extra {
		return nil, evIssue("HTTP_IMPLEMENTATION_INVENTORY")
	}
	for _, name := range names {
		file := evFind(impl["files"], "file", name)
		if file == nil {
			return nil, evIssue("HTTP_IMPLEMENTATION_INVENTORY")
		}
		raw, err := s.sources.bytes(name, 8<<20)
		if err != nil {
			return nil, err
		}
		if file["sha256"] != evidenceSHA(raw) || file["sha256"] != rt.source["components/http/"+name].SHA256 {
			return nil, evIssue("HTTP_IMPLEMENTATION_DIFFER")
		}
	}
	return &studyRaw{stage, evView(stage.Analysis), report, asList(report["runs"]), asText(report["rawManifestSha256"])}, nil
}

func (rt *studyRuntime) associations(dist string, controller, raw evidenceRoot, ex, profile evidenceObject, runs []any, seen map[string]bool) ([]json.RawMessage, error) {
	input := evidenceObject{"directory": filepath.Join(controller.root, "go-clock-proof")}
	if err := clockEvidenceFiles(controller.ctx, dist, input); err != nil {
		return nil, err
	}
	proof, err := verifyHostProof(input, asObject(evAt(profile, "executor.binary")))
	if err != nil {
		return nil, err
	}
	if !evidenceFields(proof, evidenceObject{"hostBootId": ex["hostBootId"], "hostPythonExecutableSha256": evAt(rt.runtime, "identities.hostPython.sha256"), "imageId": evAt(rt.runtime, "settings.driver.image")}) {
		return nil, evIssue("HTTP_GO_CLOCK_RUNTIME")
	}
	for _, role := range []string{"goClockProof", "goControlFiles"} {
		files := asList(evAt(rt.runtime, "identities."+role))
		if files == nil {
			return nil, evIssue("HTTP_GO_CONTROL_SOURCE")
		}
		root := controller
		if role == "goClockProof" {
			root = controller.child("go-clock-proof")
		}
		for _, item := range files {
			name := evText(item, "path")
			data, err := root.bytes(name, 8<<20)
			if err != nil {
				return nil, err
			}
			sha := evText(item, "sha256")
			if role == "goClockProof" {
				if sha != evidenceSHA(data) {
					return nil, evIssue("HTTP_GO_CLOCK_SNAPSHOT")
				}
			} else if sha != evidenceSHA(data) || rt.source["components/http/"+name].SHA256 != sha {
				return nil, evIssue("HTTP_GO_CONTROL_SOURCE")
			}
		}
	}
	var locations []string
	for _, r := range runs {
		locations = append(locations, "runs/"+evText(r, "id")+".json")
	}
	for _, phase := range []string{"preflight", "postcheck"} {
		for i := range asList(profile["cases"]) {
			id := strconv.Itoa(i + 1)
			locations = append(locations, phase+"/p"+strings.Repeat("0", max(0, 4-len(id)))+id+".json")
		}
	}
	links := make([]json.RawMessage, 0, len(locations))
	for _, path := range locations {
		run, err := raw.object(path)
		if err != nil {
			return nil, err
		}
		link, err := associateMeasurement(raw.ctx, dist, filepath.Join(controller.root, "go-process-observations", path+".identity"), filepath.Join(raw.root, path+".identity"), run, profile, proof)
		if err != nil {
			return nil, err
		}
		row := evDecode(link)
		key := evString(row["hostPid"]) + ":" + evString(row["startTicks"])
		if seen[key] {
			return nil, evIssue("HTTP_GO_LOGICAL_PROCESS_REPLAY")
		}
		seen[key] = true
		fields, err := readGraphState(link)
		if err != nil {
			return nil, err
		}
		rec := newGraphState()
		rec.set("relative", path)
		rec.assign(fields)
		links = append(links, rec.wire())
	}
	summary, err := controller.object("go-process-summary.json")
	if err != nil {
		return nil, err
	}
	if !evidenceFields(summary, evidenceObject{"schemaVersion": 1.0, "kind": "http-go-comparison-observer-summary", "processCount": float64(len(links)), "gateCount": float64(len(links) * 2)}) {
		return nil, evIssue("HTTP_GO_OBSERVER_INVENTORY")
	}
	return links, nil
}
