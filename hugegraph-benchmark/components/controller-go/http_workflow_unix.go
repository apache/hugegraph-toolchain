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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// The frozen task owns exactly one output directory. All child launches use the
// same validated snapshot. Late cancellation may still leave a measured row.
type httpWorkflow struct {
	measurementExecution
	profile      measurementProfile
	config       httpConfig
	registration json.RawMessage
	seal         httpSealRequest
	afterRun     error
	session      *workflowProcess
}

func runHTTPWorkflow(dist, plan, layout, node string) error {
	if !filepath.IsAbs(plan) || (layout != "initialize" && layout != "in-place" && layout != "planned-output") {
		return errors.New("Invalid HTTP workflow layout")
	}
	work, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	w := httpWorkflow{}
	if node != "" {
		if !filepath.IsAbs(node) || layout == "initialize" {
			return errors.New("Invalid HTTP engine")
		}
		w.Node, w.Component = node, filepath.Join(filepath.Dir(dist), "components", "http")
		defer func() {
			if w.session != nil {
				w.session.close()
			}
		}()
	}
	if err := w.bind(work, plan); err != nil {
		return err
	}
	if layout == "initialize" {
		w.Directory = plan
		step := measurementStep{Phase: "preflight", Remaining: w.profile.MaxTraceBytes}
		var r measurementReceipt
		if err := w.probe(work, step, &r); err != nil {
			return err
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"event": "http-service-probe", "phase": step.Phase, "passed": r.Passed}); err != nil {
			return err
		}
		if !r.Passed {
			return errors.New("HTTP service probe failed; inspect partial probe evidence")
		}
		return nil
	}
	if err := w.prepare(work, plan, layout); err != nil {
		return err
	}
	p := w.profile
	schedule := measurementSchedule{len(p.Cases), len(p.Loads), p.Repeats, p.ServiceChecks, p.MaxTraceBytes}
	problem := schedule.run(func(step measurementStep, receipt *measurementReceipt) error {
		if step.Action == "completed" {
			return w.complete(step)
		}
		if work.Err() != nil {
			return errors.New("HTTP workflow cancelled")
		}
		if step.Action == "probe" {
			return w.probe(work, step, receipt)
		}
		return w.measure(work, step, receipt)
	})
	if w.session != nil {
		if err := w.session.close(); err != nil && problem == nil {
			problem = err
		}
	}
	if work.Err() != nil && (problem == nil || errors.Is(problem, context.Canceled)) {
		problem = errors.New("HTTP workflow cancelled")
	}
	if problem != nil {
		if !w.seal.InPlace {
			return problem
		}
		w.seal.Reason, _ = jsJSON(limitedMessage("Error: "+problem.Error(), 1000))
	}
	// During the task's termination grace period, keep verifying what was
	// actually recorded. An interrupted seal must never publish completion.
	cleanup := context.WithoutCancel(work)
	if err := w.seal.finish(cleanup, w.Directory, func() error {
		return writeMeasurementReport(cleanup, dist, w.Directory)
	}); err != nil {
		return err
	}
	return problem
}

func (w *httpWorkflow) bind(ctx context.Context, plan string) error {
	raw, err := configFile(filepath.Join(plan, "profile.json"), 8<<20)
	if err != nil {
		return err
	}
	// The plan is indented on disk. The request budget applies to the
	// compact profile embedded in each request, just as it did at freeze time.
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return err
	}
	raw = compact.Bytes()
	var profile map[string]any
	if json.Unmarshal(raw, &w.profile) != nil || (w.Node == "" && !w.profile.goRunner()) || (w.Node != "" && w.profile.SchemaVersion != 1) || !w.profile.nativeDispatch() ||
		json.Unmarshal(raw, &w.config) != nil || json.Unmarshal(raw, &profile) != nil || len(w.profile.Cases) == 0 || len(w.profile.Loads) == 0 || w.profile.Repeats < 1 {
		return errors.New("Invalid registered HTTP workflow profile")
	}
	w.Profile = raw
	if !w.profile.goRunner() {
		return nil
	}
	if err = w.config.validateGoBudget(raw); err != nil {
		return err
	}
	w.registration, err = configFile(filepath.Join(plan, "executor.json"), 8<<20)
	if err != nil {
		return err
	}
	var reg map[string]any
	if err = json.Unmarshal(w.registration, &reg); err != nil {
		return err
	}
	if err = requireBundle(verifyExecutorRegistration(reg, profile)); err != nil {
		return err
	}
	var executor struct{ Binary json.RawMessage }
	if err = json.Unmarshal(w.config.Executor, &executor); err != nil {
		return err
	}
	return verifyThroughputExecutor(ctx, executor.Binary)
}

func (w *httpWorkflow) prepare(ctx context.Context, plan, layout string) error {
	w.Directory = plan
	w.seal = httpSealRequest{
		Go: w.profile.goRunner(), InPlace: layout == "in-place", ServiceChecks: w.profile.ServiceChecks,
		PlannedRuns: len(w.profile.Cases) * len(w.profile.Loads) * w.profile.Repeats,
		Runs:        []string{}, Files: []string{"profile.json", "target-evidence.json"},
	}
	if w.seal.Go {
		w.seal.Files = append(w.seal.Files, "executor.json")
	}
	if !w.seal.InPlace {
		w.Directory = filepath.Join(plan, "output")
		if err := os.Mkdir(w.Directory, 0700); err != nil {
			return err
		}
	} else {
		started, _ := jsJSON(map[string]string{"startedAt": nowISO()})
		if _, err := publishHTTPReceipt(ctx, filepath.Join(plan, "execution-started.json"), started); err != nil {
			return err
		}
	}
	if w.config.Benchmark != nil {
		suite, err := materializeHTTPSuite(filepath.Join(plan, "benchmark"))
		if err != nil {
			return err
		}
		if err = w.config.verifySuite(suite); err != nil {
			return err
		}
		if !w.seal.InPlace {
			if err = os.Mkdir(filepath.Join(w.Directory, "benchmark"), 0700); err != nil {
				return err
			}
		}
		for _, name := range suite.Files {
			w.seal.Files = append(w.seal.Files, "benchmark/"+name)
		}
	}
	if !w.seal.InPlace {
		for _, name := range w.seal.Files {
			if err := copySuiteFile(ctx, filepath.Join(plan, name), filepath.Join(w.Directory, name)); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{"requests", "runs", "traces", "target"} {
		if err := os.Mkdir(filepath.Join(w.Directory, name), 0700); err != nil {
			return err
		}
	}
	var target struct{ Files []httpAttachment }
	if err := readBoundedJSON(filepath.Join(plan, "target-evidence.json"), 8<<20, &target); err != nil {
		return err
	}
	for index, f := range target.Files {
		name := fmt.Sprintf("target/%d.json", index)
		dest := filepath.Join(w.Directory, name)
		if err := copySuiteFile(ctx, f.Path, dest); err != nil {
			return err
		}
		sha, n, err := fileDigestContext(ctx, dest)
		if err != nil {
			return err
		}
		if sha != f.SHA || n != f.Bytes {
			return errors.New("Target evidence changed during copy")
		}
		w.seal.Files = append(w.seal.Files, name)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	sha, _, err := fileDigestContext(ctx, executable)
	if err != nil {
		return err
	}
	var implementation json.RawMessage
	if w.seal.Go {
		implementation, err = w.goImplementation(sha, layout)
	} else {
		implementation, err = w.nodeImplementation(ctx, sha, layout)
	}
	if err != nil {
		return err
	}
	w.seal.Files = append(w.seal.Files, "implementation.json")
	_, err = publishHTTPReceipt(ctx, filepath.Join(w.Directory, "implementation.json"), implementation)
	return err
}

func (w *httpWorkflow) goImplementation(sha, layout string) (json.RawMessage, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	release, models, total := driverHardware()
	var model string
	if len(models) > 0 {
		model = models[0]
	}
	return jsJSON(map[string]any{
		"schemaVersion": 2, "engine": "go-http-v1", "executor": w.registration,
		"controller": map[string]string{"runtime": runtime.Version(), "sha256": sha},
		"hostname":   host, "platform": runtime.GOOS, "arch": runtime.GOARCH, "cpus": runtime.NumCPU(),
		"release": strings.TrimSpace(release), "cpuModel": model, "hostMemoryBytes": total,
		"files":             []map[string]string{{"file": "hgbench", "sha256": sha}},
		"timing":            "Go time.Time monotonic elapsed with raw Linux CLOCK_MONOTONIC brackets; host association requires new independent verification",
		"resourceIsolation": "External task/container/cgroup controls must be recorded separately",
		"workflow":          map[string]string{"layout": layout, "probes": "registered Go runner per case", "analysis": "in-process", "goIdentity": "once-per-workflow plus native pre-request identity in every Go process"},
	})
}

// The legacy engine observes both service probes in a single Node process.
// Its time domain and measurement code stay distinct from the Go scheduler.
func (w *httpWorkflow) nodeImplementation(ctx context.Context, sha, layout string) (json.RawMessage, error) {
	files := []map[string]string{{"file": "hgbench", "sha256": sha}}
	for _, name := range nodeMeasurementPrograms {
		sum, _, err := fileDigestContext(ctx, filepath.Join(w.Component, name))
		if err != nil {
			return nil, err
		}
		files = append(files, map[string]string{"file": name, "sha256": sum})
	}
	nodeSHA, _, err := fileDigestContext(ctx, w.Node)
	if err != nil {
		return nil, err
	}
	w.session, err = startWorkflowProcess(ctx, w.Node, filepath.Join(w.Component, "node-probe-host.mjs"), w.Directory)
	if err != nil {
		return nil, err
	}
	var facts struct {
		Node, Hostname, Platform, Release, Arch, CPUModel string
		CPUs, HostMemoryBytes                             int64
	}
	if err := readWorkflowFrame(w.session.in, &facts); err != nil {
		return nil, err
	}
	if facts.Node == "" || facts.Arch == "" || facts.Platform == "" {
		return nil, errors.New("Invalid Node measurement facts")
	}
	return jsJSON(map[string]any{
		"schemaVersion": 1, "node": facts.Node, "nodeExecutableSha256": nodeSHA,
		"controller": map[string]string{"runtime": runtime.Version(), "sha256": sha},
		"hostname":   facts.Hostname, "platform": facts.Platform, "release": facts.Release, "arch": facts.Arch,
		"cpus": facts.CPUs, "cpuModel": facts.CPUModel, "hostMemoryBytes": facts.HostMemoryBytes, "files": files,
		"timing":            "Node performance.now per phase; raw hrtime brackets preserve actual boundaries including drain; host association requires separate verification",
		"resourceIsolation": "External task/container/cgroup controls must be recorded separately",
		"workflow":          map[string]any{"layout": layout, "probes": "shared Node runner process", "analysis": "in-process", "goIdentity": nil},
	})
}

func (w *httpWorkflow) nodeProbe(ctx context.Context, dir string, c measurementStep, r *measurementReceipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := probeRequest(w.Profile, w.profile.Cases[c.Case], c.ID, c.Phase, c.Remaining, 0)
	if err != nil {
		return err
	}
	reply, err := w.session.ask(raw)
	if err != nil {
		return err
	}
	var ack struct{ ID, Phase string }
	if json.Unmarshal(reply, &ack) != nil || ack.ID != c.ID || ack.Phase != c.Phase {
		return errors.New("Invalid Node probe acknowledgement")
	}
	*r = readProbeReceipt(filepath.Join(dir, c.ID+".json"))
	return ctx.Err()
}

func (w *httpWorkflow) probe(ctx context.Context, step measurementStep, receipt *measurementReceipt) error {
	report := newProbeReport(w.profile, step.Phase)
	err := w.probeCases(ctx, w.profile, step, &report, func(dir string, c measurementStep, r *measurementReceipt) error {
		if !w.profile.goRunner() {
			return w.nodeProbe(ctx, dir, c, r)
		}
		if err := w.runGoProbeCase(ctx, w.profile, dir, c, r, nil, nil); err != nil {
			return err
		}
		if w.profile.Executor.HostIdentityGate {
			return w.verifyGates(dir, c.ID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	*receipt = measurementReceipt{&report.Bytes, report.Passed}
	w.seal.Files = append(w.seal.Files, step.Phase+"/result.json")
	for _, file := range report.Files {
		w.seal.Files = append(w.seal.Files, step.Phase+"/"+file.Path)
	}
	return nil
}

func (w *httpWorkflow) verifyGates(dir, id string) error {
	var run, executor map[string]any
	if err := readBoundedJSON(filepath.Join(dir, id+".json"), 8<<20, &run); err != nil {
		return err
	}
	if err := json.Unmarshal(w.config.Executor, &executor); err != nil {
		return err
	}
	message, err := checkIdentityGates(id+".json", run, executor, func(path string, limit int64) (json.RawMessage, map[string]any, error) {
		raw, err := configFile(filepath.Join(dir, path), limit)
		if err != nil {
			return nil, nil, err
		}
		var data map[string]any
		err = json.Unmarshal(raw, &data)
		return raw, data, err
	})
	if err != nil {
		return err
	}
	if message != "" {
		return errors.New("HTTP_GO: " + message)
	}
	return nil
}

func (w *httpWorkflow) caseID(index int) string {
	var item struct{ ID string }
	_ = json.Unmarshal(w.profile.Cases[index], &item)
	return item.ID
}

func (w *httpWorkflow) measure(ctx context.Context, step measurementStep, r *measurementReceipt) error {
	name := "runs/" + step.ID + ".json"
	w.seal.Files = append(w.seal.Files, "requests/"+step.ID+".json", "traces/"+step.ID+".ndjson", name)
	w.seal.Unfinished, _ = jsJSON(map[string]any{
		"id": step.ID, "caseId": w.caseID(step.Case), "loadId": w.config.Loads[step.Load].ID,
		"repeat": step.Repeat, "result": name,
	})
	if err := w.publish(ctx, w.profile, step); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	child := w.runChild(ctx, w.profile, step.ID, nil)
	var result struct {
		Kind, Error string
		Phases      []struct {
			Name      string
			Cancelled bool
		}
		TraceBytes *int64
	}
	if err := readBoundedJSON(filepath.Join(w.Directory, name), 8<<20, &result); err != nil {
		if child != nil {
			return errors.New(child.Message)
		}
		return err
	}
	if result.Kind == "http-go-run-failure" {
		return fmt.Errorf("Go run %s failed: %s", step.ID, limitedMessage(result.Error, 700))
	}
	if w.profile.Executor.HostIdentityGate {
		if err := w.verifyGates(filepath.Join(w.Directory, "runs"), step.ID); err != nil {
			return err
		}
		for _, gate := range []string{"ready.json", "ready-release.json", "finished.json", "finished-release.json"} {
			w.seal.Files = append(w.seal.Files, name+".identity/"+gate)
		}
	}
	measured := false
	for _, phase := range result.Phases {
		if phase.Name == "measurement" {
			measured = true
		}
		if phase.Cancelled {
			w.afterRun = errors.New("HTTP run was cancelled")
		}
	}
	if child != nil {
		w.afterRun = errors.New(child.Message)
	}
	if !measured {
		if w.afterRun != nil {
			return w.afterRun
		}
		return errors.New("Measurement was not started")
	}
	r.Bytes = result.TraceBytes
	return nil
}

func (w *httpWorkflow) complete(step measurementStep) error {
	w.seal.Runs = append(w.seal.Runs, step.ID)
	w.seal.Unfinished = nil
	if err := json.NewEncoder(os.Stdout).Encode(map[string]any{
		"event": "http-run-completed", "id": step.ID, "case": w.caseID(step.Case),
		"load": w.config.Loads[step.Load].ID, "repeat": step.Repeat,
	}); err != nil {
		return err
	}
	return w.afterRun
}

func writeMeasurementReport(ctx context.Context, dist, output string) error {
	stage, err := readNativeRawStage(ctx, output, nil)
	if err != nil {
		return fmt.Errorf("analyze workflow evidence: %w", err)
	}
	build, err := identifyBuild(filepath.Dir(dist))
	if err != nil {
		return err
	}
	reporter, err := jsJSON(build)
	if err != nil {
		return err
	}
	baseline := "run"
	input := viewInput{ID: baseline, Group: baseline}
	if err = json.Unmarshal(stage.Analysis, &input.Analysis); err != nil {
		return err
	}
	title := reportInputString(input.Analysis["name"])
	label := reportInputString(input.Analysis.child("target")["label"])
	if label == "" {
		label = title
	}
	input.Label = &label
	request := offlineReportRequest{Single: true, Inputs: []viewInput{input}, Directory: filepath.Join(output, "analysis"), Options: viewOptions{Baseline: &baseline, Title: &title}}
	_, err = publishOfflineAnalysis(ctx, request, stage.Analysis, reporter, nil, ctx.Err)
	return err
}
