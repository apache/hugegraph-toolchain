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
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// The foreground owns this worker's control pipe. On foreground loss, the
// worker stops admission and can still join the current child and save a report.
func throughputLiveCommand(dist string) int {
	defer workloadSignals()()
	connected, closeInput, read := workflowFrames(json.NewDecoder(os.Stdin))
	defer closeInput()
	work, stop := signal.NotifyContext(connected, os.Interrupt, syscall.SIGTERM)
	defer stop()
	out := json.NewEncoder(os.Stdout)
	out.SetEscapeHTML(false)
	if out.Encode(map[string]bool{"ready": true}) != nil {
		return 1
	}
	var request struct {
		File    string
		Options map[string]any
	}
	if err := read(&request); err != nil {
		return 1
	}
	root, _ := request.Options["root"].(string)
	track, _ := request.Options["track"].(string)
	if track == "" {
		track = "http"
	}
	w := throughputWorkload{File: request.File, Root: root, Track: track, Options: request.Options}
	data, err := w.runLive(work, dist)
	if err != nil {
		return writeWorkflowFailure(out, commandFault(err))
	}
	if out.Encode(map[string]any{"$result": data}) != nil {
		return 1
	}
	return 0
}

func (w throughputWorkload) runLive(work context.Context, dist string) (json.RawMessage, error) {
	work, abort := context.WithCancel(work)
	defer abort()
	var opened *workflowProcess
	defer func() {
		if opened != nil {
			opened.close()
		}
	}()
	peer := &throughputFacts{childReleased: true}
	w.inspectExecutor = func(spec json.RawMessage) error { return verifyThroughputExecutor(work, spec) }
	// Steps are serialized by runBound. Only an actual domain fact opens the
	// pipe. Remember a failed handshake as well as a successful one.
	peer.send = func(step any) error {
		begin := time.Now()
		proc, node, err := w.openFacts(work, dist)
		if err != nil {
			peer.send = func(any) error { return err }
			return err
		}
		opened, peer.node, peer.send = proc, node, proc.out.Encode
		peer.startup = time.Since(begin)
		go func() {
			select {
			case <-proc.done:
				abort()
			case <-work.Done():
			}
		}()
		return proc.out.Encode(step)
	}
	peer.read = func(v any) error { return readWorkflowFrame(opened.in, v) }
	return w.runBound(work, dist, peer, time.Now())
}

func (w throughputWorkload) openFacts(work context.Context, dist string) (*workflowProcess, string, error) {
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	proc, err := startWorkflowProcess(work, node, filepath.Join(dist, "http-throughput.js"), "--throughput-facts")
	if err != nil {
		return nil, "", err
	}
	readyToUse := false
	defer func() {
		if !readyToUse {
			proc.close()
		}
	}()
	var ready struct{ Ready bool }
	if err := readWorkflowFrame(proc.in, &ready); err != nil {
		return nil, "", err
	}
	if !ready.Ready {
		return nil, "", errors.New("Missing throughput facts handshake")
	}
	if err := proc.out.Encode(map[string]any{"file": w.File, "options": w.Options}); err != nil {
		return nil, "", err
	}
	var runtime struct{ Node, Version string }
	if err := readWorkflowFrame(proc.in, &runtime); err != nil {
		return nil, "", err
	}
	if !filepath.IsAbs(runtime.Node) || runtime.Version == "" {
		return nil, "", errors.New("Missing runtime identity")
	}
	// This private process freezes all child task commands with the exact
	// runtime of its source adapter, including direct native CLI invocations.
	if err := os.Setenv("HGBENCH_NODE", runtime.Node); err != nil {
		return nil, "", err
	}
	if err := os.Setenv("HGBENCH_LAUNCHER_NODE_VERSION", runtime.Version); err != nil {
		return nil, "", err
	}
	readyToUse = true
	return proc, runtime.Node, nil
}
