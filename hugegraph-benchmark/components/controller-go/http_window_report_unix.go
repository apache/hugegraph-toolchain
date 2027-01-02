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
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"text/template"
	"time"
)

//go:embed phase_windows.html.tmpl
var phaseWindowPage string
var phaseWindowTemplate = template.Must(template.New("phase").Parse(phaseWindowPage))

const completionLimits = `{"jsonBytes":8388608,"inputBytes":536870912,"traceBytes":268435456,"records":500000,"windows":20000,"reportBytes":33554432,"milliseconds":300000}`

func completionInput(ctx context.Context, root string) (string, error) {
	raw, err := studyRead(ctx, filepath.Join(root, "raw.lock.json"), 8<<20)
	if err != nil {
		return "", err
	}
	var lock struct {
		Files []presetFile
		Runs  []string
	}
	if json.Unmarshal(raw, &lock) != nil || lock.Files == nil || len(lock.Files) > 20000 || lock.Runs == nil || len(lock.Runs) > 5120 {
		return "", errors.New("HTTP_COMPLETION_WINDOWS: manifest inventory budget exceeded")
	}
	size, traces := len(raw), 0
	for _, f := range lock.Files {
		if f.Bytes < 0 {
			return "", errors.New("HTTP_COMPLETION_WINDOWS: invalid member size")
		}
		if f.Bytes > 512<<20-size {
			return "", errors.New("HTTP_COMPLETION_WINDOWS: input byte budget exceeded")
		}
		size += f.Bytes
		if strings.HasSuffix(f.Path, ".ndjson") {
			traces += f.Bytes
		}
	}
	if traces > 256<<20 {
		return "", errors.New("HTTP_COMPLETION_WINDOWS: input byte budget exceeded")
	}
	return evidenceSHA(raw), nil
}

func (w *archiveWindows) summary(ctx context.Context, stage rawStageResult) (json.RawMessage, error) {
	var a viewObject
	if err := json.Unmarshal(stage.Analysis, &a); err != nil {
		return nil, err
	}
	var checks []json.RawMessage
	if err := json.Unmarshal(a["serviceChecks"], &checks); err != nil {
		return nil, err
	}
	d := newGraphState()
	d.set("schemaVersion", 1)
	switch w.mode {
	case "phase-windows":
		d.set("kind", "http-phase-window-diagnostics")
		a.copyTo(d, "rawManifestSha256 name")
		d.set("policy", w.policy)
		d.set("budgets", json.RawMessage(`{"maximumWindowsIncludingDrain":16384,"maximumCombinedReportBytes":67108864}`))
		d.set("verification", orderedObjectJSON(evidenceObject{"evidenceIntegrity": "passed-by-http-analyzer", "sampleAccounting": "passed-by-http-analyzer-and-window-conservation", "timeline": "passed-by-http-analyzer", "serviceChecks": len(checks)}, "evidenceIntegrity sampleAccounting timeline serviceChecks"))
		d.set("runs", w.runs)
		d.set("performanceAccepted", false)
		d.set("warmupStable", nil)
		d.set("qualification", "not-assessed")
		d.set("definitions", json.RawMessage(phaseDefinitions))
		d.set("limits", json.RawMessage(phaseLimits))
	case "completion-windows":
		d.set("kind", "http-completion-window-diagnostics")
		d.set("algorithm", "measurement-completion-cohorts-v1")
		a.copyTo(d, "rawManifestSha256")
		d.set("policy", completionPolicy(w.policy))
		d.set("limits", json.RawMessage(completionLimits))
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		digest, size, err := fileDigestContext(ctx, exe)
		if err != nil {
			return nil, err
		}
		d.set("implementation", evidenceObject{"go": runtime.Version(), "sources": []presetFile{{"hgbench", int(size), digest}}})
		d.set("verification", orderedObjectJSON(evidenceObject{
			"evidenceIntegrity": "passed-by-http-analyzer", "sampleAccounting": "passed-and-completion-windows-conserved",
			"correctness": a.child("gates")["correctness"], "originalVerdict": a["verdict"], "originalGates": a["gates"],
		}, "evidenceIntegrity sampleAccounting correctness originalVerdict originalGates"))
		d.set("runs", w.runs)
		d.set("warmupStable", nil)
		d.set("engineeringAccepted", false)
		d.set("performanceAccepted", false)
		d.set("definitions", json.RawMessage(completionDefinitions))
		d.set("limitations", json.RawMessage(completionLimitations))
	case "driver-cost":
		d.set("kind", "http-driver-self-cost")
		a.copyTo(d, "rawManifestSha256 name")
		d.set("verification", "full-http-analyzer plus consumed run/trace hash, bytes and count recheck")
		d.set("quality", orderedObjectJSON(evidenceObject{"verdict": a["verdict"], "gates": a["gates"]}, "verdict gates"))
		d.set("verifiedServiceChecksExcludedFromCosts", len(checks))
		d.set("runs", w.runs)
		d.set("performanceAccepted", false)
		d.set("overheadAccepted", false)
		d.set("budgets", json.RawMessage(`{"inputRunJsonBytes":8388608,"inputTraceBytes":268435456,"outputJsonBytes":16777216}`))
		d.set("limits", json.RawMessage(costLimits))
	}
	return d.wire(), nil
}

func (w *archiveWindows) publish(ctx context.Context, out string, summary json.RawMessage) error {
	data, err := prettyHTTPDocument(summary)
	if err != nil {
		return err
	}
	var page bytes.Buffer
	switch w.mode {
	case "driver-cost":
		if len(data) > 16<<20 {
			return errors.New("HTTP_DRIVER_SELF_COST: output JSON budget exceeded")
		}
		return publishWorkflowBytes(ctx, out, data)
	case "phase-windows":
		escaped := strings.NewReplacer("<", `\u003c`, "\u2028", `\u2028`, "\u2029", `\u2029`).Replace(string(summary))
		if err = phaseWindowTemplate.Execute(&page, escaped); err != nil {
			return err
		}
		if len(data)+page.Len() > 64<<20 {
			return errors.New("HTTP_PHASE_WINDOWS: combined report budget exceeded")
		}
	default:
		if len(data) > 32<<20 {
			return errors.New("HTTP_COMPLETION_WINDOWS: report byte budget exceeded")
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Mkdir(out, 0700); err != nil {
		return err
	}
	if err = publishWorkflowBytes(ctx, filepath.Join(out, "report.json"), data); err != nil {
		return err
	}
	if w.mode == "phase-windows" {
		return publishWorkflowBytes(ctx, filepath.Join(out, "report.html"), page.Bytes())
	}
	lock := orderedObjectJSON(evidenceObject{"schemaVersion": 1, "kind": "http-completion-window-output-lock", "files": []presetFile{lockedFile("report.json", data)}}, "schemaVersion kind files")
	_, err = publishHTTPReceipt(ctx, filepath.Join(out, "evidence.lock.json"), lock)
	return err
}

func (w *archiveWindows) analyze(ctx context.Context, raw string) (json.RawMessage, error) {
	var original string
	var err error
	if w.mode == "completion-windows" {
		original, err = completionInput(ctx, raw)
		if err != nil {
			return nil, err
		}
	}
	stage, err := readNativeRawStage(ctx, raw, w)
	if err != nil {
		return nil, err
	}
	if original != "" {
		var result struct{ RawManifestSHA256 string }
		if json.Unmarshal(stage.Analysis, &result) != nil || result.RawManifestSHA256 != original {
			return nil, errors.New("HTTP_COMPLETION_WINDOWS: raw manifest changed during verification")
		}
	}
	return w.summary(ctx, stage)
}

func (r httpComponentRequest) nativeWindows(parent context.Context, dist string) (json.RawMessage, bool, error) {
	d := r.Diagnostic
	spec := httpDiagnostics[d.Route]
	if !spec.bare {
		return nil, false, nil
	}
	ctx, cancel := context.WithTimeout(parent, 300*time.Second)
	defer cancel()
	failure := func(e error) (json.RawMessage, bool, error) {
		msg := "Error: " + e.Error()
		var path *os.PathError
		if errors.As(e, &path) {
			msg = loaderFileDiagnostic(artifactIO(path.Op, path.Path, path.Err))
		}
		wire := orderedObjectJSON(evidenceObject{"kind": "http-component-error", "message": msg}, "kind message")
		_, err := calibrationExecutionReply(nil, wire, 6)
		return nil, true, err
	}
	input, err := configAbs(d.Input)
	if err != nil {
		return failure(err)
	}
	root, err := filepath.EvalSymlinks(input)
	if err != nil {
		return failure(err)
	}
	w := archiveWindows{mode: spec.schema, runs: []json.RawMessage{}}
	number := func(i int) int { v, _ := strconv.Atoi(r.Args[i]); return v }
	switch w.mode {
	case "phase-windows":
		w.policy = arrivalPolicy{number(6), number(8), number(10)}
	case "completion-windows":
		w.policy = arrivalPolicy{number(3), number(5), max(1000, number(5))}
		parentDir, err := filepath.EvalSymlinks(filepath.Dir(d.Out))
		if err != nil {
			return failure(err)
		}
		out := filepath.Join(parentDir, filepath.Base(d.Out))
		if out == root || strings.HasPrefix(out, root+string(os.PathSeparator)) {
			return failure(errors.New("HTTP_COMPLETION_WINDOWS: output must be outside raw evidence"))
		}
	}
	summary, err := w.analyze(ctx, root)
	if errors.Is(err, errProtocolCompatibility) {
		return nil, false, nil
	}
	if err != nil {
		return failure(err)
	}
	if err = w.publish(ctx, d.Out, summary); err != nil {
		return failure(err)
	}
	var doc viewObject
	if err = json.Unmarshal(summary, &doc); err != nil {
		return failure(err)
	}
	result := newGraphState()
	doc.copyTo(result, "kind rawManifestSha256")
	result.set("runs", len(w.runs))
	doc.copyTo(result, "warmupStable engineeringAccepted performanceAccepted overheadAccepted")
	receipt, err := d.receipt(dist, result.wire())
	return receipt, true, err
}

// Published v1 report text is included in the byte-level compatibility checks.
const phaseDefinitions = `{"clock":"Per-phase performance.now relative milliseconds only; each phase has its own zero","ownership":"Exactly one arrival cohort: sentMs for sent requests, observedMs for unsent requests; scheduledMs is not used for assignment","boundaries":"Nominal arrival windows are [startMs,endMs). Arrival >= durationMs belongs to drain. Completion crosses a boundary only when strictly greater than endMs","drain":"Arrival counts partition all records. completionOverlay counts existing cohort members finishing after durationMs; never add it to arrival counts","errors":"Sent requests whose outcome is not ok. dropped and notSent are equal in the current raw protocol and overlap. late overlaps other counts","metrics":"Nearest rank; correctResponseMs and allCompleteResponseMs end at complete body, failedDurationMs includes terminal failures. validationMs is separate driver work. Each metric uses its own sample count","samples":"p50/p95 require minimumRequestsPerWindow; p99 additionally requires minimumP99Requests (>=1000). observedNearestRank preserves raw order statistics even when status is unknown; descriptive never proves stability"}`
const phaseLimits = `["Fixed windows are descriptive diagnostics; no automatic warmup, steady-state, repeatability or driver-headroom acceptance","Arrival cohorts include later completions; they are not completion-rate windows","Whole-phase driver counters cannot be attributed to individual windows","No cross-process clock, JVM, collector, resource or server-side attribution","Preflight/postcheck are verified by the analyzer and excluded from workload windows","Evidence must remain immutable while analyzed; raw members consumed here are checked again against the original lock"]`
const costLimits = `["Recorded performance.now wall durations, not CPU time or isolated resource cost","Decode duration is a subset of validation; never add decode to validation","Null decode on complete responses is not recorded, not an invented zero; incomplete and unsent records remain separate","Run evidenceWriteMs includes recorded JSON serialization and synchronous trace write calls; excludes final fsync, file open/close, other evidence writes, page-cache and background writeback costs","No per-phase trace cost allocation or disabled-validator/trace throughput/resource causal claim","Response bodies are absent from raw evidence; no validation/decode replay is possible","Shared analyzer quality issues remain; these descriptive costs establish no calibration acceptance","Keep input immutable during analysis; service preflight/postcheck costs are outside this workload-only report"]`
const completionDefinitions = `{"windows":"[start,end); the last measurement window includes end==duration for every event; drain contains strictly later events","scheduledArrivals":"planned scheduledMs; observedArrivals use sentMs or unsent observedMs; no implied real server queue","conservation":"observedArrivals=sent+notSent; backlogEnd=backlogStart+sent-finished; sent terminal failures count as finished","latency":"Completion cohort of measurement requests by endMs. Correct latency excludes failures; failedDurationMs retains terminal failure durations","backlog":"Recorded admitted requests without terminal outcome at each boundary; no resource or cross-process attribution","samples":"Per-window counts; P50/P95 need explicit minimumLatencyObservations; P99 needs max(1000,minimum), never pooled across windows"}`
const completionLimitations = `["Descriptive windows do not establish steady state, warmup stability, target saturation, driver headroom or engineering acceptance","Task/HTTP terminal completion includes errors/timeouts; completeResponses is separately counted","Warmup and service probes remain fully verified by analyzer but are excluded from measurement windows","Original quality issues remain; malformed raw or failed/missing service probes reject the report","Immutable evidence required; API time budget is cooperative, standalone CLI additionally has a 300-second watchdog"]`
