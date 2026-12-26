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
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
)

// The reader, not the caller, supplies both the host observations and the
// bound marker files. A verdict serialized by a previous process is not input.
type clockHostGate struct {
	stage      string
	value      evidenceObject
	nonce      string
	start, end uint64
}

func readClockHostGates(ctx context.Context, dist, directory, markers string) ([]clockHostGate, error) {
	component := filepath.Join(filepath.Dir(dist), "components", "http")
	observer, err := clockBytes(ctx, filepath.Join(component, "go-process-observer.py"), 65536)
	if err != nil {
		return nil, err
	}
	source, err := clockBytes(ctx, filepath.Join(component, "go-clock-probe.py"), 65536)
	if err != nil {
		return nil, err
	}
	var observations []clockHostGate
	for _, stage := range []string{"ready", "finished"} {
		raw, err := clockJSONBytes(ctx, dist, filepath.Join(directory, stage+"-host.json"), 262144)
		if err != nil {
			return nil, err
		}
		var o evidenceObject
		if json.Unmarshal(raw, &o) != nil || o["sourceSha256"] != evidenceSHA(observer) || o["clockSnapshotSourceSha256"] != evidenceSHA(source) {
			return nil, clockFault("host observation source differs")
		}
		marker, err := clockBytes(ctx, filepath.Join(markers, stage+".json"), 65536)
		if err != nil {
			return nil, err
		}
		release, err := clockBytes(ctx, filepath.Join(markers, stage+"-release.json"), 4096)
		if err != nil {
			return nil, err
		}
		if string(marker) != o["markerRaw"] || string(release) != o["releaseRaw"] {
			return nil, clockFault("actual marker/release differs from independent observation")
		}
		observations = append(observations, clockHostGate{stage: stage, value: o})
	}
	return observations, nil
}

func (o *clockHostGate) verify(run, spec, proof evidenceObject) error {
	v := o.value
	if !evidenceFields(v, evidenceObject{"schemaVersion": 1.0, "kind": "http-go-live-process-observation", "error": nil, "performanceAccepted": false}) {
		return clockFault("live process observation failed")
	}
	if v["clockSnapshotSourceSha256"] != proof["hostSnapshotSourceSha256"] {
		return clockFault("host snapshot implementation differs from clock proof")
	}
	markerRaw, ackRaw := []byte(asText(v["markerRaw"])), []byte(asText(v["releaseRaw"]))
	var marker, ack evidenceObject
	if json.Unmarshal(markerRaw, &marker) != nil || !evidenceFields(marker, evidenceObject{"schemaVersion": 1.0, "kind": "http-go-live-process-marker", "stage": o.stage, "id": run["id"], "performanceAccepted": false}) || !matchesString(processNonce, marker["nonce"]) {
		return clockFault("live marker identity differs")
	}
	o.nonce = asText(marker["nonce"])
	if issue := validateObservedGoBinary(evidenceChild(marker, "binary"), spec); issue != "" {
		return errors.New("Error: HTTP_GO: " + issue)
	}
	clock := evidenceChild(marker, "clock")
	if !reflect.DeepEqual(marker["clock"], run["phaseClock"]) {
		return clockFault("live marker clock differs from raw run")
	}
	if json.Unmarshal(ackRaw, &ack) != nil || !evidenceFields(ack, evidenceObject{"schemaVersion": 1.0, "kind": "http-go-live-process-release", "stage": o.stage, "id": run["id"], "nonce": o.nonce, "markerSha256": evidenceSHA(markerRaw)}) {
		return clockFault("live release differs from observed marker")
	}
	process, before := evidenceChild(clock, "process"), evidenceChild(v, "processBefore")
	if err := verifyHostPID(before, process, clock["pid"]); err != nil {
		return err
	}
	if !reflect.DeepEqual(v["processBefore"], v["processAfter"]) {
		return clockFault("live process changed during host observation")
	}
	if before["executableSha256"] != spec["sha256"] {
		return clockFault("measurement executable differs")
	}
	container := evidenceChild(v, "container")
	if !matchesString(digestPattern, v["containerId"]) || container["id"] != v["containerId"] || container["running"] != true || container["image"] != proof["imageId"] || !withinInt(container["rootHostPid"], 1, maxJSSafeInteger) {
		return clockFault("measurement container differs")
	}
	host := evidenceChild(v, "host")
	if host["executableSha256"] != proof["hostPythonExecutableSha256"] || host["bootId"] != proof["hostBootId"] || host["timeNamespace"] != proof["timeNamespace"] ||
		process["bootId"] != proof["hostBootId"] || process["timeNamespace"] != proof["timeNamespace"] {
		return clockFault("measurement host clock domain differs")
	}
	if err := equalTimeOffsets(host["timeOffsets"]); err != nil {
		return err
	}
	var err error
	o.start, err = clockNs(v["hostBeforeNs"])
	if err != nil {
		return err
	}
	o.end, err = clockNs(v["hostAfterNs"])
	if err != nil {
		return err
	}
	if o.start > o.end || o.end-o.start > 10000000000 {
		return clockFault("live observation duration differs")
	}
	return nil
}

func clockVerification(ctx context.Context, dist string, input evidenceObject) (json.RawMessage, error) {
	a := evidenceChild(input, "association")
	if a == nil {
		proof, err := verifyHostProof(input, nil)
		if err != nil {
			return nil, err
		}
		proof["binary"] = orderedObjectJSON(evidenceChild(proof, "binary"), "sha256 sourceSha256 goVersion goos goarch")
		return orderedObjectJSON(proof, "schemaVersion kind contract binary imageId hostBootId timeNamespace originIntervalNs maxRoundTripNs maxBoundaryWidthNs scope measurementProcessAssociationAccepted performanceAccepted hostSnapshotSourceSha256 hostPythonExecutableSha256 rawLockSha256 proofDigest"), nil
	}
	var run, request evidenceObject
	runRaw, _ := input["runBytes"].([]byte)
	requestRaw, _ := input["requestBytes"].([]byte)
	if json.Unmarshal(runRaw, &run) != nil || json.Unmarshal(requestRaw, &request) != nil || request["schemaVersion"] != 2.0 || !nonemptyString(request["id"]) || request["id"] != run["id"] {
		return nil, clockFault("measurement request differs")
	}
	profile := evidenceChild(request, "profile")
	spec := evidenceChild(evidenceChild(profile, "executor"), "binary")
	files := evidenceObject{"directory": a["clockProof"]}
	if err := clockEvidenceFiles(ctx, dist, files); err != nil {
		return nil, err
	}
	proof, err := verifyHostProof(files, spec)
	if err != nil {
		return nil, err
	}
	return associateMeasurement(ctx, dist, asText(input["directory"]), asText(a["markerDirectory"]), run, profile, proof)
}

// A comparison verifies its common host proof once, then verifies each pair
// of independent held-process observations against that immutable proof.
func associateMeasurement(ctx context.Context, dist, directory, markers string, run, profile, proof evidenceObject) (json.RawMessage, error) {
	spec := asObject(evAt(profile, "executor.binary"))
	obs, err := readClockHostGates(ctx, dist, directory, markers)
	if err != nil {
		return nil, err
	}
	if issue, _ := verifyGoRun(run, profile); issue != "" {
		return nil, errors.New("Error: HTTP_GO: " + issue)
	}
	if !reflect.DeepEqual(proof["binary"], clockSpec(spec)) {
		return nil, clockFault("measurement executor differs from clock proof")
	}
	phases := asList(run["phases"])
	if len(phases) == 0 {
		return nil, clockFault("measurement raw missing")
	}
	if run["processIdentityAfter"] == nil || !reflect.DeepEqual(run["processIdentityAfter"], evidenceChild(run, "phaseClock")["process"]) {
		return nil, clockFault("measurement end process identity missing/different")
	}
	for i := range obs {
		if err = obs[i].verify(run, spec, proof); err != nil {
			return nil, err
		}
	}
	before, after := obs[0], obs[1]
	process := evidenceChild(before.value, "processBefore")
	if !reflect.DeepEqual(process, after.value["processBefore"]) {
		return nil, clockFault("measurement process replaced between gates")
	}
	if before.value["containerId"] != after.value["containerId"] {
		return nil, clockFault("measurement container replaced")
	}
	if before.nonce == after.nonce {
		return nil, clockFault("live stage nonce replayed")
	}
	first := evidenceChild(asObject(phases[0]), "clock")
	last := evidenceChild(asObject(phases[len(phases)-1]), "clock")
	lo, err := clockNs(evidenceChild(first, "start")["beforeNs"])
	if err != nil {
		return nil, err
	}
	hi, err := clockNs(evidenceChild(last, "end")["afterNs"])
	if err != nil {
		return nil, err
	}
	if before.end > lo || hi > after.start {
		return nil, clockFault("measurement phases not enclosed by independent live observations")
	}
	return orderedObjectJSON(evidenceObject{
		"schemaVersion": 1, "kind": "http-go-measurement-host-association", "contract": hostClockContract, "status": "passed",
		"runId": run["id"], "hostPid": process["hostPid"], "startTicks": process["startTicks"], "hostBootId": proof["hostBootId"],
		"timeNamespace": proof["timeNamespace"], "clockProofDigest": proof["proofDigest"],
		"measurementProcessAssociationAccepted": true, "collectorAssociationAccepted": false, "jvmAssociationAccepted": false, "performanceAccepted": false,
	}, "schemaVersion kind contract status runId hostPid startTicks hostBootId timeNamespace clockProofDigest measurementProcessAssociationAccepted collectorAssociationAccepted jvmAssociationAccepted performanceAccepted"), nil
}
