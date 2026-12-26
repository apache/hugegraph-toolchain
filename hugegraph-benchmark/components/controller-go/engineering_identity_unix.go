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
	"maps"
	"regexp"
	"slices"
	"strings"
)

var engineeringMeasurement = []string{"components/http/runner.mjs", "components/http/workflow.mjs", "components/http/trace-writer.mjs", "components/http/common.mjs", "components/http/suite-evidence.mjs", "components/http/hugegraph-environment.py", "components/http/hugegraph-service.py", "components/http/hugegraph-mode-probe.py"}
var engineeringArm = regexp.MustCompile(`^hoc3-[a-f0-9]{16}-[jc]-p0[1-4]-[ab]$`)

func engSelect(v any, keys string) evidenceObject {
	source := asObject(v)
	if source == nil {
		return nil
	}
	dest := evidenceObject{}
	for _, k := range strings.Fields(keys) {
		if evHas(source, k) {
			dest[k] = source[k]
		}
	}
	return dest
}
func engFiles(v any, measurement bool) []any {
	source := asList(evAt(v, "files"))
	if len(source) == 0 || measurement && evFind(source, "path", engineeringMeasurement[0]) == nil {
		return nil
	}
	result := []any{}
	for _, f := range source {
		result = append(result, engSelect(f, "path bytes sha256"))
	}
	slices.SortFunc(result, func(a, b any) int { return compareProtocolNames(evText(a, "path"), evText(b, "path")) })
	return result
}
func engRuntime(v any) evidenceObject {
	if evAt(v, "kind") != "http-comparison-runtime" {
		return nil
	}
	return evidenceObject{"driver": engSelect(evAt(v, "driver"), "image python memoryBytes pids tmpfsBytes"), "collector": evAt(v, "collector"), "nodeHome": evAt(v, "nodeHome")}
}
func engSettings(v any) evidenceObject {
	if evAt(v, "kind") != "hugegraph-http-environment-settings" {
		return nil
	}
	out := engSelect(v, "image javaHome")
	out["budget"] = engSelect(evAt(v, "budget"), "cpus memoryBytes pids tmpfsBytes")
	for _, key := range []string{"jvm", "server", "jvmObservation"} {
		out[key] = evAt(v, key)
	}
	return out
}
func engHost(v any) evidenceObject {
	if evAt(v, "kind") != "http-comparison-host-environment" {
		return nil
	}
	return engSelect(v, "kernel cpu memoryBytes docker node")
}

func engDeclared(formal evidenceObject) evidenceObject {
	runtime, settings := asObject(formal["runtime"]), asObject(formal["settings"])
	cpus := evNumber(runtime, "driver.cpus")
	collector, jvm := runtime["collector"], settings["jvmObservation"]
	if runtime["kind"] != "http-comparison-runtime" || settings["kind"] != "hugegraph-http-environment-settings" || !(cpus > 0) || !evHas(runtime, "collector") || collector != nil && asObject(collector) == nil || jvm != nil && asObject(jvm) == nil {
		return nil
	}
	return evidenceObject{"driverCpus": cpus, "collector": collector != nil, "jvmObservation": jvm != nil}
}
func engActual(conditions evidenceObject) []any {
	arms, profiles := asList(conditions["observationArms"]), asList(conditions["profiles"])
	if len(arms) == 0 || len(arms) != len(profiles) {
		return nil
	}
	ids := map[string]bool{}
	for _, v := range profiles {
		ids[evText(v, "id")] = true
	}
	tuples := []any{}
	seen := map[string]bool{}
	for _, arm := range arms {
		id := evText(arm, "id")
		_, c := evAt(arm, "collector").(bool)
		_, j := evAt(arm, "jvmObservation").(bool)
		if id == "" || !ids[id] || !(evNumber(arm, "driverCpus") > 0) || !c || !j {
			return nil
		}
		delete(ids, id)
		tuple := engSelect(arm, "driverCpus collector jvmObservation")
		key := evString(tuple)
		if !seen[key] {
			tuples = append(tuples, tuple)
			seen[key] = true
		}
	}
	return tuples
}

type engineeringVariants struct{ settings, runtime, tuples []any }

func engVariants(conditions evidenceObject, observer bool) engineeringVariants {
	tuples := engActual(conditions)
	runtime := engRuntime(evAt(conditions, "runtime.value"))
	if !observer {
		return engineeringVariants{[]any{engSettings(evAt(conditions, "settings.value"))}, []any{runtime}, tuples}
	}
	unknown := engineeringVariants{settings: []any{nil}, runtime: []any{nil}}
	variants, arms := asList(conditions["settingsVariants"]), asList(conditions["observationArms"])
	if !evHas(conditions, "settings") || conditions["settings"] != nil || len(variants) != 2 || len(arms) != 16 || len(tuples) == 0 {
		return unknown
	}
	pair := engineeringVariants{tuples: tuples}
	for i, v := range variants {
		id := []string{"jvm-off", "jvm-on"}[i]
		settings := engSettings(evAt(v, "value"))
		if evAt(v, "id") != id || evAt(v, "path") != "settings-"+id+".json" || !evSHA(evAt(v, "sha256")) || settings == nil {
			return unknown
		}
		pair.settings = append(pair.settings, settings)
	}
	off, on := asObject(evAt(variants[0], "value")), asObject(evAt(variants[1], "value"))
	common := maps.Clone(on)
	delete(common, "jvmObservation")
	if evHas(off, "jvmObservation") || asObject(on["jvmObservation"]) == nil || !evSame(off, common) {
		return unknown
	}
	cells := map[string]bool{}
	token := ""
	for _, v := range arms {
		a := asObject(v)
		group, block, arm := asText(a["group"]), asText(a["blockId"]), asText(a["arm"])
		name, id := asText(a["cellId"]), asText(a["id"])
		if !slices.Contains(observerGroups, group) || !slices.Contains(observerPairs, block) || (arm != "A" && arm != "B") ||
			name != group+"-"+block+"-"+arm || cells[name] || a["jvmObservation"] != (group == "C" || arm == "B") || a["collector"] != (group == "J" || arm == "B") ||
			!engineeringArm.MatchString(id) || !strings.HasSuffix(id, "-"+strings.ToLower(name)) || !evSHA(a["armSettingsSha256"]) {
			return unknown
		}
		cells[name] = true
		if token != "" && token != id[5:21] {
			return unknown
		}
		token = id[5:21]
		variant := variants[0]
		if a["jvmObservation"] == true {
			variant = variants[1]
		}
		if a["settingsVariantId"] != evAt(variant, "id") || a["settingsSha256"] != evAt(variant, "sha256") {
			return unknown
		}
		if asObject(runtime["collector"]) != nil {
			actual := maps.Clone(runtime)
			if a["collector"] != true {
				actual["collector"] = nil
			}
			pair.runtime = append(pair.runtime, actual)
		}
	}
	if len(pair.runtime) == 0 {
		pair.runtime = unknown.runtime
	}
	return pair
}
