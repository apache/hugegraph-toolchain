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
	"context"
	"maps"
	"path/filepath"
	"strings"
)

type engineeringPlan struct {
	gateChecks
	root   evidenceRoot
	locked map[string]evidenceObject
}

func (p *engineeringPlan) snapshot(name string) evidenceObject {
	entry := p.locked[name]
	p.need(evInt(entry["bytes"], 0) && evNumber(entry, "bytes") <= 16<<20 && evSHA(entry["sha256"]), "CONDITION_MEMBER")
	value, raw := p.document(p.root, name)
	digest := evidenceSHA(raw)
	p.need(float64(len(raw)) == entry["bytes"] && digest == entry["sha256"], "CONDITION_CHANGED")
	return evidenceObject{"value": value, "sha256": digest}
}

// Observer costs are conditional on a pair of settings variants. The pair
// never collapses to a single implicit JVM state in the calibration index.
func (p *engineeringPlan) variants(sequence evidenceObject) []evidenceObject {
	variants := []evidenceObject{}
	for _, mode := range []string{"off", "on"} {
		name := "settings-jvm-" + mode + ".json"
		v := p.snapshot(name)
		v["id"], v["path"] = "jvm-"+mode, name
		variants = append(variants, v)
	}
	off, on := asObject(variants[0]["value"]), asObject(variants[1]["value"])
	common := maps.Clone(on)
	delete(common, "jvmObservation")
	p.need(off["kind"] == "hugegraph-http-environment-settings" && !evHas(off, "jvmObservation") && asObject(on["jvmObservation"]) != nil && evSame(common, off), "OBSERVER_SETTINGS_VARIANTS")
	for _, group := range observerGroups {
		if p.err == nil && !evSame(evAt(sequence, "blockOrders."+group), pairedOrders(observerPairs, observerID+":"+group+":order-v1")) {
			p.err = evIssue("OBSERVER_BALANCED_ORDER")
		}
	}
	arms := asList(sequence["physicalArms"])
	p.need(len(arms) == 16 && matchesString(gateToken, sequence["attemptToken"]), "OBSERVER_ARM_SETTINGS_IDENTITY")
	for i, row := range observerSchedule() {
		arm := gateItem(arms, i)
		p.need(evidenceFields(arm, evDecode(row)) && arm["runId"] == "hoc3-"+asText(sequence["attemptToken"])+"-"+strings.ToLower(asText(arm["cellId"])), "OBSERVER_ARM_SETTINGS_IDENTITY")
	}
	return variants
}

func engineeringConditions(ctx context.Context, input, id string, refs evidenceObject) (evidenceObject, error) {
	raw, err := calibrationRead(ctx, input, 1<<20)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(resolveStudyFile(filepath.Dir(input), evText(evDecode(raw), "planDirectory")))
	if err != nil {
		return nil, err
	}
	p := &engineeringPlan{gateChecks: gateChecks{prefix: "ENGINEERING"}, root: evidenceRoot{ctx, dir}, locked: map[string]evidenceObject{}}
	lock, body := p.document(p.root, "plan.lock.json")
	files := asList(lock["files"])
	p.need(evidenceSHA(body) == refs["planLockSha256"] && files != nil, "CONDITIONS_LOCK")
	for _, entry := range files {
		p.locked[evText(entry, "path")] = asObject(entry)
	}
	p.need(len(files) == len(p.locked), "CONDITIONS_LOCK")
	sequence := asObject(p.snapshot("sequence.json")["value"])
	result := evidenceObject{"settings": nil, "runtime": nil}
	var variants []evidenceObject
	if id == "observerCost" {
		variants = p.variants(sequence)
		result["settingsVariants"] = variants
	}
	profiles, observations := []evidenceObject{}, []evidenceObject{}
	for _, row := range asList(sequence["physicalArms"]) {
		if p.err != nil {
			return nil, p.err
		}
		arm := asObject(row)
		folder := "arms/" + asText(arm["cellId"])
		if id == "knownRegression" {
			folder = "arms/" + asText(arm["blockId"]) + "-" + asText(arm["arm"])
		}
		profile := p.snapshot(folder + "/profile.json")
		profile["id"] = arm["runId"]
		profiles = append(profiles, profile)
		o := evidenceObject{"id": arm["runId"], "driverCpus": 1, "collector": id == "driverHeadroom", "jvmObservation": id == "driverHeadroom"}
		if id == "driverHeadroom" {
			o["driverCpus"] = arm["driverCpus"]
		}
		if id == "observerCost" {
			variant := variants[0]
			if arm["jvmObservation"] == true {
				variant = variants[1]
			}
			actual := p.snapshot(folder + "/settings.json")
			p.same(actual["value"], variant["value"], "OBSERVER_ARM_SETTINGS_VARIANT")
			for _, key := range strings.Fields("collector jvmObservation group blockId arm cellId") {
				o[key] = arm[key]
			}
			o["settingsVariantId"], o["settingsSha256"], o["armSettingsSha256"] = variant["id"], variant["sha256"], actual["sha256"]
		}
		observations = append(observations, o)
	}
	result["build"] = p.snapshot("build.json")
	if id != "observerCost" {
		result["settings"] = p.snapshot("settings.json")
	}
	result["environment"] = p.snapshot("environment.json")
	if p.locked["runtime-selection.json"] != nil {
		result["runtime"] = p.snapshot("runtime-selection.json")
	}
	result["sourceSelection"] = p.snapshot("source-selection.lock.json")
	result["profiles"], result["observationArms"] = profiles, observations
	p.need(evidenceSHA(p.bytes(p.root, "plan.lock.json")) == evidenceSHA(body), "CONDITIONS_LOCK_CHANGED")
	if p.err != nil {
		return nil, p.err
	}
	wire, err := jsJSON(result)
	return evDecode(wire), err
}
