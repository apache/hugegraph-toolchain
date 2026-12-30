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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type processPlan struct {
	Command          []string
	Environment      []string `json:"environment,omitempty"` // Private captured tools only.
	Cwd              string
	TimeoutMs        int64
	TerminateGraceMs int64
	MaxLogBytes      int64
	LoaderReceipt    *loaderReceiptIntent
}
type processError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type processResult struct {
	Dispatched  bool          `json:"dispatched"`
	ExitCode    *int          `json:"exitCode"`
	Signal      *string       `json:"signal"`
	Error       *processError `json:"error"`
	StdoutBytes int64         `json:"stdoutBytes"`
	StderrBytes int64         `json:"stderrBytes"`
	Captured    []byte        `json:"captured,omitempty"`
	Diagnostic  []byte        `json:"diagnostic,omitempty"` // Bounded stderr for an explicitly captured command.
	// Only returned to the Loader controller when it requested a v1 receipt.
	loaderLogs []namedProtocolArtifact
}

func syncJSON(path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return syncBytes(path, append(body, '\n'))
}

// Own the pipe ends explicitly: Wait must observe the group leader's exit even
// if descendants still have its stdout open.
type logPipe struct {
	name                 string
	reader, writer, file *os.File
	sink                 io.Writer
}

type commandCapture struct {
	stdout bytes.Buffer
	stderr *bytes.Buffer
}

func openLog(dir, prefix, name string, capture *commandCapture) (*logPipe, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p := &logPipe{name: name, reader: r, writer: w}
	if capture != nil {
		p.sink = io.Discard
		if name == "stdout" {
			p.sink = &capture.stdout
		} else if capture.stderr != nil {
			p.sink = capture.stderr
		}
		return p, nil
	}
	p.file, err = os.OpenFile(filepath.Join(dir, prefix+name+".log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		p.close()
		return nil, err
	}
	p.sink = p.file
	return p, nil
}
func (p *logPipe) close() {
	p.reader.Close()
	p.writer.Close()
	if p.file != nil {
		p.file.Close()
	}
}

type logOutcome struct {
	name       string
	bytes      int64
	failure    *processError
	incomplete bool
	artifact   namedProtocolArtifact
}

// Loader defines one budget across both streams and discards an overflowing
// chunk. Other component protocols retain a separate prefix of each stream.
type sharedLogBudget struct {
	mu        sync.Mutex
	remaining int64
}

func (b *sharedLogBudget) admit(n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > b.remaining {
		return false
	}
	b.remaining -= n
	return true
}
func (p *logPipe) collect(limit int64, shared *sharedLogBudget, recordDigest bool, faults chan<- *processError, finished chan<- logOutcome) {
	out := logOutcome{name: p.name}
	var digest hash.Hash
	var written int64
	if recordDigest {
		digest = sha256.New()
	}
	fail := func(code, msg string) {
		if out.failure == nil || (code == "EVIDENCE_WRITE_FAILED" && out.failure.Code != code) {
			out.failure = &processError{code, msg}
			faults <- out.failure
		}
	}
	buf := make([]byte, 32768)
	for {
		n, err := p.reader.Read(buf)
		remaining := max(int64(0), limit-out.bytes)
		out.bytes += int64(n)
		size := min(remaining, int64(n))
		overflow := out.bytes > limit
		if shared != nil && !shared.admit(int64(n)) {
			size, overflow = 0, true
		}
		if size > 0 && out.failure == nil {
			n, err := p.sink.Write(buf[:size])
			if digest != nil {
				digest.Write(buf[:n])
				written += int64(n)
			}
			if err != nil {
				fail("EVIDENCE_WRITE_FAILED", err.Error())
			}
		}
		if overflow && out.failure == nil {
			fail("TASK_LOG_LIMIT", fmt.Sprintf("%s exceeded %d bytes", p.name, limit))
		}
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, os.ErrClosed) {
				out.incomplete = true
			} else if !errors.Is(err, io.EOF) {
				fail("EVIDENCE_WRITE_FAILED", err.Error())
			}
			break
		}
	}
	if p.file != nil {
		if err := p.file.Sync(); err != nil {
			fail("EVIDENCE_WRITE_FAILED", err.Error())
		}
	}
	if digest != nil {
		out.artifact = loaderLogArtifact(p.name, hex.EncodeToString(digest.Sum(nil)), written)
	}
	finished <- out
}

// Darwin can report EPERM for a group containing only exiting/zombie
// processes. Check membership on that error; keep EPERM if inspection fails
// or any live member still needs termination.
func groupFinished(pgid int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	table, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "pgid=,stat=").Output()
	if err != nil || len(table) == 0 {
		return false
	}
	return noLiveGroupMembers(string(table), pgid)
}
func noLiveGroupMembers(table string, pgid int) bool {
	target := strconv.Itoa(pgid)
	for _, line := range strings.Split(strings.TrimSpace(table), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return false
		}
		if fields[0] == target && !strings.HasPrefix(fields[1], "Z") {
			return false
		}
	}
	return true
}

func runComponent(dir, prefix string, plan processPlan, control *bufio.Scanner, signals <-chan os.Signal, loader bool, capture *commandCapture) processResult {
	var result processResult
	recordLogs := loader && plan.LoaderReceipt != nil
	if recordLogs {
		// Both files exist and are empty on a spawn failure.
		empty := sha256.Sum256(nil)
		sum := hex.EncodeToString(empty[:])
		result.loaderLogs = []namedProtocolArtifact{loaderLogArtifact("stdout", sum, 0), loaderLogArtifact("stderr", sum, 0)}
	}
	stdout, err := openLog(dir, prefix, "stdout", capture)
	if err != nil {
		result.Error = &processError{"EVIDENCE_WRITE_FAILED", err.Error()}
		return result
	}
	defer stdout.close()
	stderr, err := openLog(dir, prefix, "stderr", capture)
	if err != nil {
		result.Error = &processError{"EVIDENCE_WRITE_FAILED", err.Error()}
		return result
	}
	defer stderr.close()
	cmd := exec.Command(plan.Command[0], plan.Command[1:]...)
	cmd.Dir = plan.Cwd
	if capture != nil && plan.Environment != nil {
		cmd.Env = plan.Environment
	}
	if prefix == "" && !loader && capture == nil {
		cmd.Env = append(os.Environ(), "HGBENCH_TASK_DIR="+dir)
	}
	cmd.Stdout, cmd.Stderr = stdout.writer, stderr.writer
	detached := loader || capture != nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: !detached, Setsid: detached}
	if err := cmd.Start(); err != nil {
		message := err.Error()
		if capture != nil {
			fault := artifactIO("spawn", plan.Command[0], err)
			if fault.Code != "UNKNOWN" {
				message = "spawn " + plan.Command[0] + " " + fault.Code
			}
		}
		result.Error = &processError{"COMPONENT_START_FAILED", message}
		return result
	}
	result.Dispatched = true
	stdout.writer.Close()
	stderr.writer.Close()
	group := -cmd.Process.Pid
	kill := func(sig syscall.Signal) {
		if err := syscall.Kill(group, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			if runtime.GOOS == "darwin" && errors.Is(err, syscall.EPERM) && groupFinished(-group) {
				return
			}
			result.Error = &processError{"TASK_TERMINATION_FAILED", err.Error()}
		}
	}
	// Each stream can report a limit and a later sync failure.
	faults := make(chan *processError, 4)
	finished := make(chan logOutcome, 2)
	var shared *sharedLogBudget
	if loader {
		shared = &sharedLogBudget{remaining: plan.MaxLogBytes}
	}
	go stdout.collect(plan.MaxLogBytes, shared, recordLogs, faults, finished)
	go stderr.collect(plan.MaxLogBytes, shared, recordLogs, faults, finished)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	mail := make(chan *processError, 1)
	go func() {
		if control.Scan() && control.Text() == "cancel" {
			mail <- &processError{"CANCELLED", "Cancellation requested"}
		} else {
			mail <- &processError{"WORKER_DISCONNECTED", "Worker IPC closed; stopping owned component group"}
		}
	}()
	timeout := time.NewTimer(time.Duration(plan.TimeoutMs) * time.Millisecond)
	defer timeout.Stop()
	var escalation <-chan time.Time
	stop := func(f *processError) {
		if result.Error == nil {
			result.Error = f
			kill(syscall.SIGTERM)
			escalation = time.After(time.Duration(plan.TerminateGraceMs) * time.Millisecond)
		} else if f.Code == "EVIDENCE_WRITE_FAILED" {
			result.Error = f
		}
	}
	var waitErr error
running:
	for {
		select {
		case waitErr = <-exited:
			break running
		case f := <-mail:
			stop(f)
		case f := <-faults:
			stop(f)
		case sig := <-signals:
			stop(&processError{"CANCELLED", "Guardian received " + sig.String()})
		case <-timeout.C:
			stop(&processError{"TASK_TIMEOUT", fmt.Sprintf("Component exceeded %d ms", plan.TimeoutMs)})
		case <-escalation:
			kill(syscall.SIGKILL)
		}
	}
	kill(syscall.SIGKILL)
	// A descendant that started a separate session can retain either writer.
	// Drain buffered output, but never wait indefinitely for an unrelated group.
	deadline := time.Now().Add(time.Second)
	for _, pipe := range []*logPipe{stdout, stderr} {
		if err := pipe.reader.SetReadDeadline(deadline); err != nil {
			pipe.reader.Close()
		}
	}
	incomplete := false
	for i := 0; i < 2; i++ {
		log := <-finished
		incomplete = incomplete || log.incomplete
		if log.name == "stdout" {
			result.StdoutBytes = log.bytes
			if recordLogs {
				result.loaderLogs[0] = log.artifact
			}
		} else {
			result.StderrBytes = log.bytes
			if recordLogs {
				result.loaderLogs[1] = log.artifact
			}
		}
		if log.failure != nil && (result.Error == nil || log.failure.Code == "EVIDENCE_WRITE_FAILED") {
			result.Error = log.failure
		}
	}
	if code := cmd.ProcessState.ExitCode(); code >= 0 {
		result.ExitCode = &code
	} else if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok {
		name := signalName(ws.Signal())
		result.Signal = &name
	}
	if waitErr != nil && result.Error == nil {
		code, sig := "null", "no signal"
		if result.ExitCode != nil {
			code = fmt.Sprint(*result.ExitCode)
		}
		if result.Signal != nil {
			sig = *result.Signal
		}
		result.Error = &processError{"COMPONENT_FAILED", fmt.Sprintf("Component exited %s (%s)", code, sig)}
	}
	// Missing EOF disqualifies a successful run, but must not change a
	// timeout or cancellation into a different Loader receipt.
	if incomplete && result.Error == nil {
		code := "EVIDENCE_WRITE_FAILED"
		if recordLogs {
			// Both captured prefixes were synced. A failed receipt can record
			// them, but incomplete output must never acknowledge a Loader write.
			code = "LOG_STREAM_INCOMPLETE"
		}
		result.Error = &processError{code, "Component log stream remained open after exit"}
	}
	return result
}

func measurementSignal(state *os.ProcessState) string {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return signalName(status.Signal())
	}
	return "null"
}

func signalName(sig syscall.Signal) string {
	names := map[syscall.Signal]string{syscall.SIGTERM: "SIGTERM", syscall.SIGKILL: "SIGKILL", syscall.SIGINT: "SIGINT", syscall.SIGQUIT: "SIGQUIT", syscall.SIGSEGV: "SIGSEGV", syscall.SIGABRT: "SIGABRT", syscall.SIGPIPE: "SIGPIPE", syscall.SIGHUP: "SIGHUP", syscall.SIGALRM: "SIGALRM", syscall.SIGUSR1: "SIGUSR1", syscall.SIGUSR2: "SIGUSR2", syscall.SIGBUS: "SIGBUS", syscall.SIGILL: "SIGILL", syscall.SIGFPE: "SIGFPE", syscall.SIGTRAP: "SIGTRAP", syscall.SIGXCPU: "SIGXCPU", syscall.SIGXFSZ: "SIGXFSZ"}
	if s, ok := names[sig]; ok {
		return s
	}
	return fmt.Sprintf("SIG%d", sig)
}

func guard(path, mode string) error {
	loader := mode == "__loader-guard"
	dir, prefix := path, ""
	if mode == "__fixture-guard" {
		dir, prefix = filepath.Dir(path), filepath.Base(path)+"."
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	in := bufio.NewScanner(os.Stdin)
	inputLimit := 8 << 20
	if loader {
		inputLimit = 33 << 20
	} // Existing Loader jobs admit up to 32 MiB on disk.
	in.Buffer(make([]byte, 4096), inputLimit)
	if !in.Scan() {
		return fmt.Errorf("missing component plan")
	}
	var plan processPlan
	if err := json.Unmarshal(in.Bytes(), &plan); err != nil {
		return err
	}
	minTime, maxTime, minLog := int64(100), int64(7*24*60*60*1000), int64(1024)
	if loader {
		minTime, maxTime, minLog = 1, 86400000, 1
	}
	if len(plan.Command) == 0 || plan.TimeoutMs < minTime || plan.TimeoutMs > maxTime || plan.TerminateGraceMs < 100 || plan.TerminateGraceMs > 30000 || plan.MaxLogBytes < minLog || plan.MaxLogBytes > 64<<20 {
		return fmt.Errorf("invalid component process limits")
	}
	if plan.LoaderReceipt != nil && (!loader || !plan.LoaderReceipt.valid()) {
		return errors.New("invalid Loader receipt identity")
	}
	var capture *commandCapture
	if mode == "__capability-probe" || mode == "__capture-component" {
		if plan.MaxLogBytes > 1<<20 {
			return errors.New("Invalid capture limit")
		}
		capture = new(commandCapture)
		if mode == "__capture-component" {
			capture.stderr = new(bytes.Buffer)
		}
	}
	result := runComponent(dir, prefix, plan, in, signals, loader, capture)
	if capture != nil && result.Error == nil {
		result.Captured = capture.stdout.Bytes()
	}
	if mode == "__capture-component" && result.Error != nil {
		result.Diagnostic = capture.stderr.Bytes()
	}
	if loader {
		// A zero exit from Loader still requires reconciliation against storage.
		reason := "RECONCILIATION_REQUIRED"
		if result.Error != nil {
			switch result.Error.Code {
			case "COMPONENT_START_FAILED":
				reason = "SPAWN_FAILED"
			case "COMPONENT_FAILED":
				reason = "LOADER_PROCESS_FAILED"
			case "TASK_TIMEOUT":
				reason = "PROCESS_TIMEOUT"
			case "TASK_LOG_LIMIT":
				reason = "LOG_BUDGET_EXCEEDED"
			case "CANCELLED", "LOG_STREAM_INCOMPLETE":
				reason = result.Error.Code
			default:
				return result.Error // Keep the existing intent and available logs.
			}
		}
		reply := map[string]any{"reason": reason, "processExitCode": result.ExitCode, "executed": result.Dispatched}
		if plan.LoaderReceipt != nil {
			receipt, err := plan.LoaderReceipt.receipt(reason, result.Dispatched, result.loaderLogs)
			if err != nil {
				reply["receiptIssue"] = err.Error()
			} else {
				reply["receipt"] = receipt
			}
		}
		return json.NewEncoder(os.Stdout).Encode(reply)
	}
	if mode == "__guard" {
		if err := syncJSON(filepath.Join(dir, "process-result.json"), &result); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
