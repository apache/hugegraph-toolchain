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
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
)

type resourceReplay struct {
	spec, summary, missing, observed, previous, first evidenceObject
	summaryWire                                       viewObject
	specWire                                          json.RawMessage
	onInterval                                        func(evidenceObject, evidenceObject)
	expected                                          map[string]evidenceObject
	identities                                        []evidenceObject
	summarySHA, specSHA, origin, coverage             string
	start, finish, deadline, interval, end            *big.Int
	count                                             int
	maxCapture, maxLateness, lastSlot                 int64
	clock                                             json.RawMessage
}

func (s *resourceReplay) init(boot, component string, expected evidenceObject) error {
	spec, summary := s.spec, s.summary
	if !evidenceFields(summary, evidenceObject{"schemaVersion": 1.0, "kind": "http-resource-summary", "status": "completed", "reason": "controlled-stop", "sealed": true, "identityContinuous": true, "sampleFileComplete": true, "rejectedObservationPreserved": false, "specSha256": s.specSHA}) {
		return evIssue("RESOURCE_TERMINAL")
	}
	if evAt(summary, "host.bootId") != boot || !evStrings(asObject(summary["host"]), "pidNamespace") || (summary["sourceOrigin"] != "fixture" && summary["sourceOrigin"] != "linux-procfs") {
		return evIssue("RESOURCE_HOST_IDENTITY")
	}
	s.origin = asText(summary["sourceOrigin"])
	if component != "" && summary["componentSha256"] != component {
		return evIssue("RESOURCE_COMPONENT_IDENTITY")
	}
	if !evidenceFields(spec, expected) {
		return evIssue("RESOURCE_SPEC_DIFFER")
	}
	t, err := resourceTimes(summary["startedMonotonicNs"], summary["finishedMonotonicNs"])
	if err != nil {
		return err
	}
	s.start, s.finish = t[0], t[1]
	s.deadline = new(big.Int).Add(s.start, big.NewInt(int64(evidenceNumber(spec, "durationMs"))*1000000))
	s.interval = big.NewInt(int64(evidenceNumber(spec, "intervalMs")) * 1000000)
	s.lastSlot = -1
	if s.start.Cmp(s.finish) > 0 || summary["overheadCalibrated"] != false || summary["performanceAccepted"] != false {
		return evIssue("RESOURCE_TIME_RANGE")
	}
	ids, roles := asList(summary["identities"]), asList(spec["roles"])
	if len(ids) != len(roles) {
		return evIssue("RESOURCE_IDENTITIES")
	}
	for i, item := range ids {
		id := maps.Clone(asObject(item))
		role := asText(id["role"])
		if role != evText(roles[i], "role") {
			return evIssue("RESOURCE_ROLE_ORDER")
		}
		delete(id, "role")
		if err := checkResourceIdentity(id, asObject(roles[i]), boot, s.expected[role]); err != nil {
			return err
		}
		s.identities = append(s.identities, id)
	}
	s.missing, s.observed = evidenceObject{}, evidenceObject{}
	return nil
}

func (s *resourceReplay) missingSample(prefix string, obj evidenceObject) error {
	for k, reason := range asObject(obj["unavailable"]) {
		if asText(reason) == "" {
			return evIssue("RESOURCE_MISSING_REASONS")
		}
		key := prefix + "." + k
		last := asObject(s.missing[key])
		if last == nil {
			last = evidenceObject{"samples": 0.0}
			s.missing[key] = last
		}
		last["samples"], last["lastReason"] = evidenceNumber(last, "samples")+1, reason
	}
	return nil
}

func checkCollectorTotals(before, current evidenceObject, code string) error {
	for _, key := range []string{"processCpuNs", "peakRssBytes"} {
		n, err := resourceUint(evAt(current, "collector."+key))
		if err != nil {
			return err
		}
		if before != nil {
			old, err := resourceUint(evAt(before, "collector."+key))
			if err != nil {
				return err
			}
			if n.Cmp(old) < 0 {
				return evIssue(code)
			}
		}
	}
	return nil
}

func (s *resourceReplay) sample(row evidenceObject) error {
	if !evidenceFields(row, evidenceObject{"schemaVersion": 1.0, "kind": "http-resource-sample", "index": float64(s.count)}) || float64(s.count) >= evidenceNumber(s.spec, "maxSamples") {
		return evIssue("RESOURCE_SAMPLE_SEQUENCE")
	}
	ns, err := resourceTimes(row["scheduledMonotonicNs"], row["startedMonotonicNs"], row["finishedMonotonicNs"])
	if err != nil {
		return err
	}
	due, start, end := ns[0], ns[1], ns[2]
	delta := new(big.Int).Sub(due, s.start)
	slot, rem := new(big.Int).QuoRem(delta, s.interval, new(big.Int))
	if delta.Sign() < 0 || rem.Sign() != 0 {
		return evIssue("RESOURCE_SCHEDULE")
	}
	if !slot.IsInt64() || slot.Int64() <= s.lastSlot || s.count == 0 && slot.Sign() != 0 || due.Cmp(start) > 0 || start.Cmp(end) > 0 || end.Cmp(s.deadline) >= 0 || end.Cmp(s.finish) > 0 || s.end != nil && s.end.Cmp(start) > 0 {
		return evIssue("RESOURCE_SAMPLE_TIMELINE")
	}
	s.lastSlot, s.end = slot.Int64(), end
	capture, late := new(big.Int).Sub(end, start), new(big.Int).Sub(start, due)
	if row["captureDurationNs"] != capture.String() {
		return evIssue("RESOURCE_CAPTURE_ACCOUNTING")
	}
	if row["latenessNs"] != late.String() {
		return evIssue("RESOURCE_LATENESS_ACCOUNTING")
	}
	s.maxCapture = max(s.maxCapture, capture.Int64())
	s.maxLateness = max(s.maxLateness, late.Int64())
	host := asObject(row["host"])
	if err := resourceHost(host, asText(s.spec["filesystemPath"])); err != nil {
		return err
	}
	var cpu any
	if s.previous != nil {
		if evAt(host, "filesystem.device") != evAt(s.previous, "host.filesystem.device") {
			return evIssue("RESOURCE_FILESYSTEM_CHANGED")
		}
		cpu, err = deltaCounters(asObject(evAt(s.previous, "host.cpuTicks")), asObject(host["cpuTicks"]))
		if err != nil {
			return err
		}
	}
	if !evHas(row, "hostCpuDeltaTicks") || !reflect.DeepEqual(row["hostCpuDeltaTicks"], cpu) {
		return evIssue("RESOURCE_HOST_DELTA")
	}
	if err = s.missingSample("host", host); err != nil {
		return err
	}
	samples, roles := asList(row["roles"]), asList(s.spec["roles"])
	if len(samples) != len(roles) {
		return evIssue("RESOURCE_SAMPLE_ROLES")
	}
	prior := start
	for i, v := range samples {
		r := asObject(v)
		key := asText(r["role"])
		if key != evText(roles[i], "role") {
			return evIssue("RESOURCE_ROLE_ORDER")
		}
		if !reflect.DeepEqual(r["identity"], s.identities[i]) {
			return evIssue("RESOURCE_IDENTITY_CHANGED")
		}
		t, err := resourceTimes(r["startedMonotonicNs"], r["finishedMonotonicNs"])
		if err != nil {
			return err
		}
		if t[0].Cmp(prior) < 0 || t[0].Cmp(t[1]) > 0 || t[1].Cmp(end) > 0 {
			return evIssue("RESOURCE_ROLE_WINDOW")
		}
		prior = t[1]
		if err = resourceValues(r, asObject(s.expected[key]["limits"])); err != nil {
			return err
		}
		var interval any
		if s.previous != nil {
			interval, err = resourceInterval(asObject(asList(s.previous["roles"])[i]), r)
			if err != nil {
				return err
			}
		}
		if !evHas(r, "interval") || !sameResourceNumber(interval, r["interval"]) {
			return evIssue("RESOURCE_INTERVAL_REBUILD")
		}
		if err = accumulateResources(s.observed, r); err != nil {
			return err
		}
		if err = s.missingSample(key, r); err != nil {
			return err
		}
	}
	if err = checkCollectorTotals(s.previous, row, "RESOURCE_COLLECTOR_COUNTER_RESET"); err != nil {
		return err
	}
	if s.count == 0 {
		s.first = row
	}
	s.previous = row
	s.count++
	return nil
}

// Reconstruct the collector's counters and coverage in one pass. Only the first
// and previous samples are retained even for the maximum-length series.
func (s *resourceReplay) stream(dir evidenceRoot, entry evidenceObject) error {
	size := int64(evidenceNumber(entry, "bytes"))
	f, err := openEvidenceInput(filepath.Join(dir.root, "samples.ndjson"))
	if err != nil {
		return err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() != size {
		return evIssue("RESOURCE_SAMPLE_FILE")
	}
	digest := sha256.New()
	input := io.LimitedReader{R: cancellableFileReader{dir.ctx, f}, N: size + 1}
	scan := bufio.NewScanner(io.TeeReader(&input, digest))
	scan.Buffer(make([]byte, 64<<10), int(size)+1)
	for scan.Scan() {
		if err = dir.ctx.Err(); err != nil {
			return err
		}
		var row evidenceObject
		if len(scan.Bytes()) == 0 || json.Unmarshal(scan.Bytes(), &row) != nil {
			return evIssue("RESOURCE_SAMPLE_FILE")
		}
		previous := s.previous
		if err = s.sample(row); err != nil {
			return err
		}
		if previous != nil && s.onInterval != nil {
			s.onInterval(previous, row)
		}
	}
	if err = scan.Err(); err != nil {
		return err
	}
	after, err := f.Stat()
	if err != nil || !sameAckFile(before, after) || input.N != 1 || hex.EncodeToString(digest.Sum(nil)) != entry["sha256"] {
		return evIssue("RESOURCE_MANIFEST_DIGEST")
	}
	summary := s.summary
	if s.count == 0 || summary["samples"] != float64(s.count) || summary["sampleBytes"] != float64(size) {
		return evIssue("RESOURCE_SAMPLE_ACCOUNTING")
	}
	if !evidenceFields(summary, evidenceObject{"firstSampleStartedMonotonicNs": s.first["startedMonotonicNs"], "lastSampleFinishedMonotonicNs": s.previous["finishedMonotonicNs"]}) {
		return evIssue("RESOURCE_SUMMARY_WINDOW")
	}
	if summary["maximumCaptureNs"] != evString(s.maxCapture) {
		return evIssue("RESOURCE_MAX_CAPTURE")
	}
	if summary["maximumLatenessNs"] != evString(s.maxLateness) {
		return evIssue("RESOURCE_MAX_LATENESS")
	}
	maxSlot := new(big.Int).Sub(s.finish, s.start)
	maxSlot.Quo(maxSlot, s.interval)
	skipped := evidenceNumber(summary, "skippedSlots")
	if !withinInt(summary["skippedSlots"], 0, 864000) || skipped < float64(s.lastSlot)-float64(s.count)+1 || big.NewInt(int64(skipped)+int64(s.count)-1).Cmp(maxSlot) > 0 {
		return evIssue("RESOURCE_SKIPPED_SLOTS")
	}
	if !reflect.DeepEqual(s.missing, summary["missingMetrics"]) {
		return evIssue("RESOURCE_MISSING_SUMMARY")
	}
	if !sameResourceNumber(s.observed, summary["observedResources"]) {
		return evIssue("RESOURCE_SUMMARY_REBUILD")
	}
	s.coverage = "observed-metrics-present"
	if len(s.missing) != 0 {
		s.coverage = "partial"
	}
	if summary["coverage"] != s.coverage {
		return evIssue("RESOURCE_COVERAGE")
	}
	if _, err = resourceUint(summary["collectorCpuNs"]); err != nil {
		return err
	}
	return checkCollectorTotals(s.previous, summary, "RESOURCE_COLLECTOR_TERMINAL")
}

func (s *resourceReplay) controlledStop(controller evidenceRoot, receipt evidenceObject, boot string) (evidenceObject, error) {
	stop, raw, err := controller.document("collector-stop.json", 4096)
	if err != nil {
		return nil, err
	}
	if !evOnly(stop, "schemaVersion kind token specSha256 hostBootId workflowFinishedMonotonicNs stopRequestedMonotonicNs") {
		return nil, evIssue("RESOURCE_STOP_FIELDS")
	}
	if !evidenceFields(stop, evidenceObject{"schemaVersion": 1.0, "kind": "http-resource-stop", "token": evAt(s.spec, "controlledStop.token"), "specSha256": s.specSHA, "hostBootId": boot}) {
		return nil, evIssue("RESOURCE_STOP_BINDING")
	}
	if !evSame(s.summary["controlledStop"], evidenceObject{"request": stop, "sha256": evidenceSHA(raw), "bytes": len(raw), "coveringSampleIndex": s.count - 1}) {
		return nil, evIssue("RESOURCE_STOP_SUMMARY")
	}
	t, err := resourceTimes(stop["workflowFinishedMonotonicNs"], stop["stopRequestedMonotonicNs"], s.previous["startedMonotonicNs"], s.first["finishedMonotonicNs"], receipt["workflowStartedMonotonicNs"], receipt["workflowFinishedMonotonicNs"])
	if err != nil {
		return nil, err
	}
	if s.start.Cmp(t[0]) > 0 || t[0].Cmp(t[1]) > 0 || t[1].Cmp(t[2]) > 0 || s.end.Cmp(s.finish) > 0 {
		return nil, evIssue("RESOURCE_STOP_COVERAGE")
	}
	if t[4].Cmp(t[5]) > 0 || t[3].Cmp(t[4]) > 0 || t[0].Cmp(t[5]) != 0 || t[2].Cmp(t[5]) < 0 {
		return nil, evIssue("RESOURCE_WORKFLOW_COVERAGE")
	}
	return stop, nil
}

func resourceDocuments(dir evidenceRoot) (*resourceReplay, evidenceObject, error) {
	info, err := os.Lstat(dir.root)
	if err != nil || !info.IsDir() {
		return nil, nil, evIssue("RESOURCE_DIRECTORY")
	}
	entries, err := os.ReadDir(dir.root)
	if err != nil {
		return nil, nil, err
	}
	if len(entries) != 4 {
		return nil, nil, evIssue("RESOURCE_INVENTORY")
	}
	for i, name := range []string{"manifest.json", "samples.ndjson", "spec.json", "summary.json"} {
		if entries[i].Name() != name {
			return nil, nil, evIssue("RESOURCE_INVENTORY")
		}
	}
	manifest, m, err := dir.document("manifest.json", 8<<20)
	if err != nil {
		return nil, nil, err
	}
	spec, p, err := dir.document("spec.json", 8<<20)
	if err != nil {
		return nil, nil, err
	}
	summary, b, err := dir.document("summary.json", 8<<20)
	if err != nil {
		return nil, nil, err
	}
	if err = resourceSpec(spec); err != nil {
		return nil, nil, err
	}
	files := asList(manifest["files"])
	if !evidenceFields(manifest, evidenceObject{"schemaVersion": 1.0, "kind": "http-resource-evidence", "sealed": true, "collectionStatus": "completed"}) || len(files) != 3 {
		return nil, nil, evIssue("RESOURCE_MANIFEST")
	}
	for name, content := range map[string][]byte{"spec.json": p, "summary.json": b} {
		f := evFind(files, "path", name)
		if f == nil {
			return nil, nil, evIssue("RESOURCE_MANIFEST")
		}
		if !evFileMatches(f, content) {
			return nil, nil, evIssue("RESOURCE_MANIFEST_DIGEST")
		}
	}
	samples := evFind(files, "path", "samples.ndjson")
	if samples == nil {
		return nil, nil, evIssue("RESOURCE_MANIFEST")
	}
	if !withinInt(samples["bytes"], 1, evidenceNumber(spec, "maxOutputBytes")-float64(len(m)+len(p)+len(b))) || !evSHA(samples["sha256"]) {
		return nil, nil, evIssue("RESOURCE_OUTPUT_BUDGET")
	}
	if !reflect.DeepEqual(summary["sampleFile"], samples) {
		return nil, nil, evIssue("RESOURCE_SUMMARY_SAMPLE_FILE")
	}
	return &resourceReplay{spec: spec, specWire: p, summary: summary, summaryWire: evView(b), specSHA: evidenceSHA(p), summarySHA: evidenceSHA(b)}, samples, nil
}

func (base evidenceRoot) resources(driver *studyDriver, rt *studyRuntime, shared sharedStudy, arm, receipt, ex evidenceObject, env *environmentStudy) (*resourceReplay, error) {
	component := rt.source["components/http/resource-collector.py"].SHA256
	raw, err := shared.sources.bytes("resource-collector.py", 8<<20)
	if err != nil {
		return nil, err
	}
	if component != evidenceSHA(raw) {
		return nil, evIssue("COLLECTOR_IMPLEMENTATION_DIFFER")
	}
	controller, dir := base.child("controller"), base.child("collector")
	roles, err := controller.object("collector-roles.json")
	if err != nil {
		return nil, err
	}
	if !evidenceFields(roles, evidenceObject{"runId": arm["runId"], "targetJavaHostPid": driver.roles["target"]["hostPid"], "driverInitHostPid": driver.roles["driver"]["hostPid"]}) {
		return nil, evIssue("COLLECTOR_ROLE_BINDING")
	}
	expected := maps.Clone(asObject(evAt(rt.runtime, "settings.collector")))
	if expected == nil {
		return nil, evIssue("RESOURCE_SPEC_DIFFER")
	}
	expected["filesystemPath"] = driver.root
	expected["roles"] = []any{evidenceObject{"role": "target", "hostPid": roles["targetJavaHostPid"]}, evidenceObject{"role": "driver", "hostPid": roles["driverInitHostPid"]}}
	s, entry, err := resourceDocuments(dir)
	if err != nil {
		return nil, err
	}
	s.expected = driver.roles
	boot := asText(ex["hostBootId"])
	if err = s.init(boot, component, expected); err != nil {
		return nil, err
	}
	if err = s.stream(dir, entry); err != nil {
		return nil, err
	}
	marker, err := s.controlledStop(controller, receipt, boot)
	if err != nil {
		return nil, err
	}
	s.clock, err = collectorClock(s.summary, s.summaryWire, boot, component, evText(rt.runtime, "identities.hostPython.sha256"))
	if err != nil {
		return nil, err
	}
	if s.origin != "linux-procfs" {
		return nil, evIssue("COLLECTOR_FIXTURE_IS_NOT_RUNTIME_EVIDENCE")
	}
	if !reflect.DeepEqual(s.spec, roles["spec"]) {
		return nil, evIssue("COLLECTOR_ROLE_SPEC_DIFFER")
	}
	window, err := controller.object("collector-window.json")
	if err != nil {
		return nil, err
	}
	if !evidenceFields(window, evidenceObject{"runId": arm["runId"], "workflowStartedMonotonicNs": receipt["workflowStartedMonotonicNs"], "workflowFinishedMonotonicNs": receipt["workflowFinishedMonotonicNs"], "summarySha256": s.summarySHA, "firstSampleStartedMonotonicNs": s.first["startedMonotonicNs"], "lastSampleFinishedMonotonicNs": s.previous["finishedMonotonicNs"], "measurementPhaseAbsoluteAnchors": false}) {
		return nil, evIssue("COLLECTOR_WINDOW_RECEIPT")
	}
	if !reflect.DeepEqual(marker, window["stopMarker"]) {
		return nil, evIssue("COLLECTOR_STOP_MARKER")
	}
	if s.finish.Cmp(env.post.window.start) > 0 {
		return nil, evIssue("COLLECTOR_WINDOW_OR_RESOURCE_FAILURE")
	}
	for _, r := range s.observed {
		for _, k := range []string{"oomKillsWithinObservedIntervals", "pidFailuresWithinObservedIntervals"} {
			v := asObject(r)[k]
			if v != nil && v != "0" {
				return nil, evIssue("COLLECTOR_WINDOW_OR_RESOURCE_FAILURE")
			}
		}
	}
	return s, nil
}

func (s *resourceReplay) writeTo(row *graphState) {
	observed := newGraphState()
	for _, role := range asList(s.spec["roles"]) {
		name := evText(role, "role")
		observed.set(name, orderedObjectJSON(asObject(s.observed[name]), resourceSummaryNames))
	}
	missing := newGraphState()
	for _, name := range slices.Sorted(maps.Keys(s.missing)) {
		missing.set(name, orderedObjectJSON(asObject(s.missing[name]), "samples lastReason"))
	}
	row.set("driverVerified", true)
	row.set("resourcesVerified", true)
	row.set("resourceCoverage", s.coverage)
	row.set("resourceSamples", s.count)
	row.set("resourceObserved", observed.wire())
	row.set("resourceSourceOrigin", s.origin)
	row.set("resourceMissingMetrics", missing.wire())
	row.set("collectorClock", s.clock)
}

func (s *resourceReplay) verifiedSummary(issues []string) json.RawMessage {
	fields := newGraphState()
	s.writeTo(fields)
	return evRecord("status sourceOrigin spec identities sampleCount firstStartedMonotonicNs finishedMonotonicNs firstFinishedMonotonicNs lastFinishedMonotonicNs observedResources missingMetrics summarySha256 coverage qualityIssues clockIdentity terminalIdentityScope skippedSlotsScope performanceAccepted",
		"verified", s.origin, s.specWire, s.summaryWire["identities"], s.count, s.first["startedMonotonicNs"], s.summary["finishedMonotonicNs"], s.first["finishedMonotonicNs"], s.previous["finishedMonotonicNs"], fields.get("resourceObserved"), fields.get("resourceMissingMetrics"), s.summarySHA, s.coverage, issues, s.clock, "All archived sample identities agree; terminal /proc continuity is producer-attested", "Observed schedule gaps exact; final post-write skipped slots bounded by terminal time", false)
}
