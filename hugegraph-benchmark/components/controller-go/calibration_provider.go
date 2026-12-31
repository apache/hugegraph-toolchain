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
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
)

type calibrationProviderRequest struct {
	Node, Components, Directory, Track string

	GraphInput      json.RawMessage
	TraversalSource string
	BundleSHA256    string
	native          bool
}

const providerOutputLimit = 4096

// Each writer has one producer (os/exec). The ready channel contains only the
// first line. Continue draining output after readiness to enforce the same cap.
type providerOutput struct {
	first  chan string
	prefix string
	units  int
	sent   bool
	cancel context.CancelFunc
}

func (w *providerOutput) Write(data []byte) (int, error) {
	if w.units > providerOutputLimit {
		return len(data), nil
	}
	chunk := string(data)
	w.units += len(utf16.Encode([]rune(chunk)))
	if !w.sent {
		before, _, newline := strings.Cut(chunk, "\n")
		if w.units <= providerOutputLimit {
			w.prefix += before
			if newline {
				w.first <- w.prefix
				w.sent = true
			}
		}
	}
	if w.units > providerOutputLimit {
		w.cancel()
	}
	return len(data), nil
}

type providerDiagnostics struct{ tail []uint16 }

func (d *providerDiagnostics) Write(data []byte) (int, error) {
	d.tail = append(d.tail, utf16.Encode([]rune(string(data)))...)
	if extra := len(d.tail) - providerOutputLimit; extra > 0 {
		d.tail = d.tail[extra:]
	}
	return len(data), nil
}

func (s calibrationProviderRequest) prepare(ctx context.Context) error {
	if !filepath.IsAbs(s.Node) || !filepath.IsAbs(s.Directory) || !filepath.IsAbs(s.Components) {
		return errors.New("Invalid calibration provider launch")
	}
	switch s.Track {
	case "http":
		return nil
	case "graph":
		if !json.Valid(s.GraphInput) {
			return errors.New("Missing graph calibration cases")
		}
		return publishWorkflowBytes(ctx, filepath.Join(s.Directory, "provider-input.json"), s.GraphInput)
	default:
		return errors.New("Unknown calibration provider track")
	}
}

// The provider is a separate process with its own CPU and dispatch-loop
// measurements. Keep stdin open while it flushes the final evidence on TERM.
func superviseCalibrationProvider(input io.Reader, output io.Writer) error {
	defer workloadSignals()()
	in, out := json.NewDecoder(input), json.NewEncoder(output)
	var s calibrationProviderRequest
	if err := in.Decode(&s); err != nil {
		return err
	}
	if err := s.prepare(context.Background()); err != nil {
		var file *os.PathError
		if errors.As(err, &file) {
			return out.Encode(map[string]any{"action": "file-error", "fault": artifactIO(file.Op, file.Path, file.Err)})
		}
		return err
	}
	// Ask for the remaining budget after publishing graph input, just before
	// launch. Cancellation during preparation therefore cannot start a server.
	if err := out.Encode(map[string]string{"action": "provider-launch"}); err != nil {
		return err
	}
	var limits providerLimits
	if err := in.Decode(&limits); err != nil {
		return err
	}
	owner, disconnect := whileConnected(in)
	defer disconnect()
	lifetime, end := signal.NotifyContext(owner, os.Interrupt, syscall.SIGTERM)
	defer end()
	provider, line, err := s.launch(lifetime, limits)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return err
		}
		return out.Encode(map[string]string{"action": "provider-error", "message": err.Error()})
	}
	if err = out.Encode(map[string]string{"action": "provider-ready", "line": line}); err != nil {
		provider.close()
		return err
	}
	<-lifetime.Done()
	provider.close()
	return out.Encode(map[string]string{"action": "done"})
}

type providerLimits struct{ WallMs, StartupMs int }
type runningCalibrationProvider struct {
	stop  context.CancelFunc
	done  chan struct{}
	stdin io.WriteCloser
}

func (p *runningCalibrationProvider) close() {
	p.stop()
	<-p.done
	_ = p.stdin.Close()
}

func (s calibrationProviderRequest) launch(lifetime context.Context, limits providerLimits) (*runningCalibrationProvider, string, error) {
	if limits.StartupMs < 1 || limits.StartupMs > 10000 || limits.WallMs < 1000 || limits.WallMs > 86400000 {
		return nil, "", errors.New("Invalid calibration provider budget")
	}
	ctx, stop := context.WithCancel(lifetime)
	script := "light-provider.mjs"
	if s.Track == "graph" {
		script = "graph-provider.mjs"
	}
	args := []string{filepath.Join(s.Components, script), filepath.Join(s.Directory, "calibration-provider"), strconv.Itoa(limits.WallMs)}
	if s.Track == "graph" {
		args = append(args, filepath.Join(s.Directory, "provider-input.json"))
	}
	if s.native {
		args = []string{"__calibration-serve", s.Track, filepath.Join(s.Directory, "calibration-provider"), strconv.Itoa(limits.WallMs)}
	}
	if s.TraversalSource != "" {
		if s.Track != "http" || !validHTTPSource(s.TraversalSource) {
			stop()
			return nil, "", errors.New("Invalid HTTP calibration source")
		}
	}
	if s.Track == "http" && s.BundleSHA256 != "" {
		args = append(args, s.TraversalSource, s.BundleSHA256)
	} else if s.TraversalSource != "" {
		args = append(args, s.TraversalSource)
	}
	cmd := exec.CommandContext(ctx, s.Node, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		stop()
		return nil, "", err
	}
	ready := make(chan string, 1)
	stderr := new(providerDiagnostics)
	cmd.Stdout = &providerOutput{first: ready, cancel: stop}
	cmd.Stderr = stderr
	// Forward the interrupt once. A second TERM can kill a Node provider
	// while its one-shot signal handler is flushing the final summary.
	isolateProvider(cmd)
	stopChildGracefully(cmd)
	if err = cmd.Start(); err != nil {
		stop()
		_ = stdin.Close()
		if lifetime.Err() != nil {
			return nil, "", io.EOF
		}
		return nil, "", errors.New("spawn " + s.Node + " " + filesystemCode(err))
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	provider := &runningCalibrationProvider{stop, done, stdin}
	timer := time.NewTimer(time.Duration(limits.StartupMs) * time.Millisecond)
	defer timer.Stop()
	var line string
	select {
	case line = <-ready:
	case <-done:
		// The provider can print its readiness immediately before exiting.
		select {
		case line = <-ready:
		default:
			provider.close()
			return nil, "", errors.New("Calibration provider exited: " + string(utf16.Decode(stderr.tail)))
		}
	case <-lifetime.Done():
		provider.close()
		return nil, "", io.EOF
	case <-timer.C:
		provider.close()
		return nil, "", errors.New("Calibration provider startup deadline")
	}
	return provider, line, nil
}

func (p *throughputProgress) stopProvider() {
	if p.provider != nil {
		p.provider.close()
		p.provider = nil
	}
}

// The same process that owns the measurement tasks owns the fixed-response
// server. Its final samples must be flushed before publishing a calibration.
func (p *throughputProgress) startProvider(work context.Context, base json.RawMessage, event progressEvent) (progressReply, error) {
	if p.providerAttempted || p.finalized {
		return progressReply{}, errors.New("Calibration provider already started")
	}
	if err := p.checkWindow("provider-start", event.Cancelled || work.Err() != nil, time.Now()); err != nil {
		return progressReply{}, err
	}
	p.providerAttempted = true
	s := calibrationProviderRequest{Node: event.Node, Components: filepath.Join(filepath.Dir(p.dist), "components", "http"), Directory: p.directory}
	var input measurementProfile
	if err := json.Unmarshal(base, &input); err != nil {
		return progressReply{}, err
	}
	if input.goRunner() {
		executable, err := os.Executable()
		if err != nil {
			return progressReply{}, err
		}
		s.native, s.Node = true, executable
	}
	if err := json.Unmarshal(p.doc.get("track"), &s.Track); err != nil {
		return progressReply{}, err
	}
	if s.Track == "http" {
		var suite struct{ TraversalSource, BundleSHA256 string }
		if raw := p.doc.get("suite"); raw != nil {
			if err := json.Unmarshal(raw, &suite); err != nil {
				return progressReply{}, err
			}
			s.TraversalSource = suite.TraversalSource
			s.BundleSHA256 = suite.BundleSHA256
		}
	}
	if s.Track == "graph" {
		var profile struct{ Cases []json.RawMessage }
		if err := json.Unmarshal(base, &profile); err != nil {
			return progressReply{}, err
		}
		byID := map[string]json.RawMessage{}
		for _, raw := range profile.Cases {
			var c struct{ ID string }
			if err := json.Unmarshal(raw, &c); err != nil {
				return progressReply{}, err
			}
			byID[c.ID] = raw
		}
		ids := event.RepresentativeIDs
		if p.calibration != nil {
			ids = make([]string, 0, len(p.calibration.Representatives))
			for _, r := range p.calibration.Representatives {
				ids = append(ids, r.CaseID)
			}
		}
		selected := make([]json.RawMessage, 0, len(ids))
		for _, id := range ids {
			c, ok := byID[id]
			if !ok {
				return progressReply{}, errors.New("Missing graph calibration case: " + id)
			}
			selected = append(selected, c)
		}
		var err error
		s.GraphInput, err = jsJSON(map[string]any{"cases": selected})
		if err != nil {
			return progressReply{}, err
		}
	}
	if err := s.prepare(work); err != nil {
		if work.Err() != nil {
			return progressReply{}, invalidConfig("THROUGHPUT_CANCELLED", "Stopped before provider startup")
		}
		return progressReply{}, err
	}
	budget, err := p.timeBudget("provider", work.Err() != nil, time.Now())
	if err != nil {
		return progressReply{}, err
	}
	provider, line, err := s.launch(work, providerLimits{WallMs: int(budget.Limits.TimeoutMs), StartupMs: int(budget.Limits.StartupMs)})
	if err != nil {
		if work.Err() != nil {
			return progressReply{}, invalidConfig("THROUGHPUT_CANCELLED", "Stopped before provider startup")
		}
		return progressReply{ProviderFailure: err.Error()}, nil
	}
	p.provider = provider
	return progressReply{ProviderLine: line}, nil
}
