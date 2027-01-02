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
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type experimentWorker struct {
	dir, id string
	state   map[string]any
}

func (w *experimentWorker) persist() error {
	w.state["updatedAt"] = nowISO()
	return syncJSON(filepath.Join(w.dir, "state.json"), w.state)
}
func (w *experimentWorker) cancelled() error {
	_, err := os.Stat(filepath.Join(w.dir, "cancel"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		return &processError{"CANCELLED", "Cancellation requested"}
	}
	return err
}
func (w *experimentWorker) active(ctx context.Context) error {
	if ctx.Err() != nil {
		return &processError{"CANCELLED", "Cancellation requested"}
	}
	return w.cancelled()
}
func (w *experimentWorker) event(kind string, data any) error {
	f, err := os.OpenFile(filepath.Join(w.dir, "events.ndjson"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(map[string]any{"schemaVersion": 1, "experimentId": w.id, "at": nowISO(), "type": kind, "data": data})
	closed := f.Close()
	if err != nil {
		return err
	}
	return closed
}
func (w *experimentWorker) phase(name string) error {
	w.state["phase"] = name
	if err := w.persist(); err != nil {
		return err
	}
	return w.event("phase", map[string]string{"phase": name})
}
func writeExperimentJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := jsJSON(value)
	if err != nil {
		return err
	}
	var formatted bytes.Buffer
	if err = json.Indent(&formatted, raw, "", "  "); err != nil {
		return err
	}
	formatted.WriteByte('\n')
	return syncBytes(path, formatted.Bytes())
}
func (w *experimentWorker) invoke(ctx context.Context, c fixtureComponent, args []string, prefix string, timeout int) error {
	if err := w.active(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(prefix), 0700); err != nil {
		return err
	}
	plan := processPlan{Command: append(slices.Clone(c.Command), args...), Cwd: filepath.Dir(c.Path), TimeoutMs: int64(timeout), TerminateGraceMs: 250, MaxLogBytes: 1 << 20}
	raw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	result, err := watch(w, ctx, func(ctx context.Context) (processResult, error) {
		return guardedComponent(ctx, "__fixture-guard", prefix, raw)
	})
	if err != nil {
		return err
	}
	return fixtureProcessError(result.Error, timeout)
}

func fixtureProcessError(f *processError, timeout int) error {
	if f != nil {
		switch f.Code {
		case "TASK_TIMEOUT":
			return &processError{"COMPONENT_TIMEOUT", fmt.Sprintf("Component exceeded %dms", timeout)}
		case "TASK_LOG_LIMIT":
			stream, _, _ := strings.Cut(f.Message, " ")
			return &processError{"COMPONENT_OUTPUT_LIMIT", "Component " + stream + " exceeded 1 MiB"}
		}
		return f
	}
	return nil
}
func (w *experimentWorker) capability(ctx context.Context, c fixtureComponent, timeout int) (json.RawMessage, error) {
	prefix := filepath.Join(w.dir, "capabilities", c.Manifest.Kind)
	if err := w.invoke(ctx, c, []string{"--describe"}, prefix, min(timeout, 5000)); err != nil {
		return nil, err
	}
	raw, err := boundedFile(prefix+".stdout.log", 1<<20)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return nil, &processError{"INVALID_CAPABILITIES", "Invalid component capability JSON"}
	}
	_, ok := objectFields(data, []string{"protocolVersion", "id", "version", "kind", "scopes", "configurationSchema"}, nil)
	scopes, valid := data["scopes"].([]any)
	if !ok || !valid || len(scopes) == 0 || data["protocolVersion"] != float64(1) || data["kind"] != c.Manifest.Kind || data["id"] != c.Manifest.ID || data["version"] != c.Manifest.Version {
		return nil, &processError{"INVALID_CAPABILITIES", "Error: Manifest/capability identity mismatch"}
	}
	for _, scope := range scopes {
		if scope != "controller-fixture" {
			return nil, &processError{"INVALID_CAPABILITIES", "Invalid component capability scope"}
		}
	}
	return raw, nil
}

// Only the fixture record needs the Node version selected by an npm entry.
func fixtureNodeVersion(ctx context.Context) string {
	if v := os.Getenv("HGBENCH_LAUNCHER_NODE_VERSION"); v != "" {
		return v
	}
	node := os.Getenv("HGBENCH_NPM_NODE")
	if node == "" {
		return ""
	}
	probe, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	raw, _, err := adapterOutput(probe, node, []string{"-p", "process.version"}, 256, os.Kill)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func fixtureRuntime(ctx context.Context, version string) map[string]any {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	out := map[string]any{"toolVersion": version, "go": runtime.Version(), "platform": runtime.GOOS, "arch": arch, "logicalCpus": runtime.NumCPU(), "scope": "controller-fixture", "isolation": "local-shared-development-host", "startedAt": nowISO()}
	if node := fixtureNodeVersion(ctx); node != "" {
		out["node"] = node
	}
	if runtime.GOOS == "darwin" {
		for key, name := range map[string]string{"cpu": "machdep.cpu.brand_string", "totalMemoryBytes": "hw.memsize", "release": "kern.osrelease", "logicalCpus": "hw.logicalcpu"} {
			raw, err := exec.Command("/usr/sbin/sysctl", "-n", name).Output()
			if err != nil {
				continue
			}
			text := strings.TrimSpace(string(raw))
			if key == "cpu" || key == "release" {
				out[key] = text
			} else if n, err := strconv.ParseUint(text, 10, 64); err == nil {
				out[key] = n
			}
		}
	} else if runtime.GOOS == "linux" {
		if raw, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
			out["release"] = strings.TrimSpace(string(raw))
		}
		if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			count := 0
			for _, line := range strings.Split(string(raw), "\n") {
				key, v, found := strings.Cut(line, ":")
				if !found {
					continue
				}
				switch strings.TrimSpace(key) {
				case "processor":
					count++
				case "model name", "Processor":
					if _, ok := out["cpu"]; !ok {
						out["cpu"] = strings.TrimSpace(v)
					}
				}
			}
			if count > 0 {
				out["logicalCpus"] = count
			}
		}
		if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				f := strings.Fields(line)
				if len(f) == 3 && f[0] == "MemTotal:" && f[2] == "kB" {
					if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
						out["totalMemoryBytes"] = n * 1024
					}
					break
				}
			}
		}
	}
	return out
}
func (w *experimentWorker) verify(ctx context.Context, plan experimentPlan) error {
	if err := w.active(ctx); err != nil {
		return err
	}
	_, err := watch(w, ctx, func(context.Context) (bool, error) {
		if f := plan.verifyFiles(); f.Error != nil {
			return false, f.Error
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	return w.active(ctx)
}

func (w *experimentWorker) execute(ctx context.Context, dist string) error {
	w.state["state"], w.state["workerPid"] = "running", os.Getpid()
	if err := w.phase("preflight"); err != nil {
		return err
	}
	if err := w.active(ctx); err != nil {
		return err
	}
	var identity []controllerFile
	if err := readBoundedJSON(filepath.Join(w.dir, "controller.json"), 8<<20, &identity); err != nil {
		return err
	}
	for _, f := range identity {
		sum, _, err := fileDigest(f.Path)
		if err != nil {
			return err
		}
		if sum != f.SHA256 {
			return &processError{"CONTROLLER_CHANGED", "Controller changed after submission"}
		}
	}
	var c struct{ Version string }
	if err := readBoundedJSON(filepath.Join(dist, "command-catalog.json"), 16<<20, &c); err != nil {
		return err
	}
	path := filepath.Join(w.dir, "plan.json")
	raw, err := publicJSONFile(path, 8<<20)
	if err != nil {
		var issue *configProblem
		if errors.As(err, &issue) {
			return &processError{issue.Code, issue.Message}
		}
		return err
	}
	plan, ok, issue := checkedExperimentPlan(raw, c.Version, dist)
	if issue.Error != nil {
		return issue.Error
	}
	if !ok || plan.Digest != w.state["planDigest"] {
		return &processError{"PLAN_DIGEST_MISMATCH", "Frozen plan was modified"}
	}
	if err := w.verify(ctx, plan); err != nil {
		return err
	}
	var doc frozenExperiment
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if err := writeExperimentJSON(filepath.Join(w.dir, "runtime.json"), fixtureRuntime(ctx, c.Version)); err != nil {
		return err
	}
	caps := make([]json.RawMessage, 0, 2)
	for _, component := range []fixtureComponent{doc.Executor, doc.Analyzer} {
		cap, err := w.capability(ctx, component, doc.Plan.Timeout)
		if err != nil {
			return err
		}
		caps = append(caps, cap)
	}
	if err := writeExperimentJSON(filepath.Join(w.dir, "capabilities.json"), caps); err != nil {
		return err
	}
	return w.measure(ctx, doc, plan)
}

func (w *experimentWorker) seal() error {
	type entry struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
	}
	files := []entry{}
	err := filepath.WalkDir(w.dir, func(path string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == w.dir {
			return nil
		}
		if strings.HasPrefix(de.Name(), ".") || slices.Contains([]string{"evidence.json", "state.json", "worker.json", "controller.log", "cancel"}, de.Name()) {
			if de.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !de.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(w.dir, path)
		if err != nil {
			return err
		}
		sum, n, err := fileDigest(path)
		if err != nil {
			return err
		}
		files = append(files, entry{rel, sum, n})
		return nil
	})
	if err != nil {
		return err
	}
	slices.SortFunc(files, func(a, b entry) int { return strings.Compare(a.Path, b.Path) })
	return writeExperimentJSON(filepath.Join(w.dir, "evidence.json"), map[string]any{"schemaVersion": 1, "experimentId": w.id, "files": files})
}

func (w *experimentWorker) finish(runErr error) error {
	outcome := "completed"
	if runErr != nil {
		f := &processError{"INTERNAL_ERROR", runErr.Error()}
		var typed *processError
		if errors.As(runErr, &typed) {
			f = typed
		}
		outcome = "failed"
		if f.Code == "CANCELLED" {
			outcome = "cancelled"
		}
		w.state["error"] = f
		if err := w.event("error", f); err != nil {
			return err
		}
	}
	if err := w.phase("seal"); err != nil {
		return err
	}
	receipt := map[string]any{"state": outcome, "completedRuns": w.state["completedRuns"], "totalRuns": w.state["totalRuns"], "finishedAt": nowISO()}
	for _, key := range []string{"verdict", "error"} {
		if v, ok := w.state[key]; ok {
			receipt[key] = v
		}
	}
	if err := writeExperimentJSON(filepath.Join(w.dir, "outcome.json"), receipt); err != nil {
		return err
	}
	if err := w.event("finished", map[string]string{"state": outcome}); err != nil {
		return err
	}
	if err := w.seal(); err != nil {
		outcome = "failed"
		w.state["error"] = &processError{"SEAL_FAILED", err.Error()}
	}
	w.state["state"], w.state["phase"] = outcome, "finished"
	return w.persist()
}

func workExperiment(root, id, dist string) error {
	if !experimentID.MatchString(id) {
		return fmt.Errorf("invalid experiment ID")
	}
	w := experimentWorker{dir: filepath.Join(root, "experiments", id), id: id}
	if err := os.Mkdir(filepath.Join(w.dir, ".worker-lock"), 0700); errors.Is(err, os.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := readBoundedJSON(filepath.Join(w.dir, "state.json"), 8<<20, &w.state); err != nil {
		return err
	}
	if w.state["state"] != "queued" || w.state["experimentId"] != id {
		return fmt.Errorf("unexpected initial experiment state")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return w.finish(w.execute(ctx, dist))
}
