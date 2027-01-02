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
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// A provider runs in its own process. Network goroutines hand one response
// at a time to a single dispatch loop. Measure both that loop's busy fraction
// and the whole process CPU so parallel HTTP overhead remains visible.
type providerExchange struct {
	response http.ResponseWriter
	request  *http.Request
	done     chan struct{}
}

type providerLoop struct {
	track    string
	routes   map[string]fixedRoute
	requests int
	errors   map[string]int
	busy     time.Duration
	last     time.Time
	cpu      time.Duration
	samples  int
}

func (p *providerLoop) lookup(req *http.Request) (fixedRoute, bool) {
	path := req.URL.RequestURI()
	var raw []byte
	if req.Method == http.MethodPost {
		if req.ContentLength > 4<<20 {
			return fixedRoute{}, false
		}
		var err error
		raw, err = io.ReadAll(io.LimitReader(req.Body, (4<<20)+1))
		if err != nil || len(raw) > 4<<20 {
			return fixedRoute{}, false
		}
	}
	if p.track == "http" {
		if path != "/gremlin" || req.Proto != "HTTP/1.1" || req.Header.Get("Content-Encoding") != "" || len(req.TransferEncoding) != 0 ||
			req.ContentLength != int64(len(raw)) || req.ContentLength < 1 || req.ContentLength > 65536 {
			return fixedRoute{}, false
		}
		path = string(raw)
	}
	route, ok := p.routes[path]
	if !ok || route.method != req.Method {
		return fixedRoute{}, false
	}
	if p.track == "graph" && req.Method == http.MethodPost {
		var body any
		if json.Unmarshal(raw, &body) != nil || !reflect.DeepEqual(body, route.request) {
			return fixedRoute{}, false
		}
	}
	return route, true
}

func (p *providerLoop) respond(w http.ResponseWriter, req *http.Request) {
	route, ok := p.lookup(req)
	encoding := req.Header.Get("Accept-Encoding")
	if !ok || (encoding != "gzip" && encoding != "identity") {
		p.errors["requestErrors"]++
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.requests++
	body := route.identity
	if encoding == "gzip" {
		body = route.compressed
	}
	w.Header().Set("Content-Type", "application/json")
	if p.track == "graph" || encoding == "gzip" {
		w.Header().Set("Content-Encoding", encoding)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(route.status)
	if n, err := w.Write(body); err != nil || n != len(body) {
		p.errors["responseErrors"]++
	}
}

func (p *providerLoop) sample(log *json.Encoder, final bool) error {
	now := time.Now()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return err
	}
	cpu := time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
	elapsed := now.Sub(p.last)
	if !p.last.IsZero() && elapsed > 0 {
		peak := int64(usage.Maxrss)
		if runtime.GOOS == "linux" {
			peak *= 1024
		}
		sample := map[string]any{"schemaVersion": 1, "kind": "http-go-calibration-sample", "index": p.samples, "final": final,
			"elapsedMs": float64(elapsed) / 1e6, "averageCpuCores": float64(cpu-p.cpu) / float64(elapsed),
			"eventLoopUtilization": float64(p.busy) / float64(elapsed), "requests": p.requests, "peakRssBytes": peak, "errors": p.errors}
		if err := log.Encode(sample); err != nil {
			return err
		}
		p.samples++
	}
	p.last, p.cpu, p.busy = now, cpu, 0
	return nil
}

func (p *providerLoop) serve(ctx context.Context, folder string) error {
	file, err := os.OpenFile(filepath.Join(folder, "samples.ndjson"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	log := json.NewEncoder(file)
	if err = p.sample(log, false); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	jobs := make(chan providerExchange)
	stopped := make(chan struct{})
	server := &http.Server{ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		job := providerExchange{w, r, make(chan struct{})}
		select {
		case jobs <- job:
			// The writer is valid until this HTTP handler returns.
			<-job.done
		case <-stopped:
			w.WriteHeader(http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer server.Close()
	defer close(stopped)
	endpoint := "/gremlin"
	if p.track == "graph" {
		endpoint = "/graph"
	}
	if err = json.NewEncoder(os.Stdout).Encode(map[string]string{"endpoint": "http://" + listener.Addr().String() + endpoint}); err != nil {
		return err
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case job := <-jobs:
			start := time.Now()
			p.respond(job.response, job.request)
			p.busy += time.Since(start)
			close(job.done)
		case <-tick.C:
			if err = p.sample(log, false); err != nil {
				return err
			}
		case err := <-done:
			return err
		case <-ctx.Done():
			if err = p.sample(log, true); err != nil {
				return err
			}
			return file.Sync()
		}
	}
}

func runCalibrationServer(dist, track, dir, wall, source, bundle string) error {
	ms, err := strconv.Atoi(wall)
	if err != nil || ms < 1000 || ms > 86400000 || !filepath.IsAbs(dir) || (track != "http" && track != "graph") {
		return errors.New("Invalid calibration provider budget or input")
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	lifetime, release := workflowLifetime()
	defer release()
	connected, stop := signal.NotifyContext(lifetime, syscall.SIGTERM, os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(connected, time.Duration(ms)*time.Millisecond)
	defer cancel()
	loop := providerLoop{track: track, errors: map[string]int{"requestErrors": 0, "responseErrors": 0}}
	if track == "graph" {
		loop.routes, err = graphCalibrationRoutes(filepath.Join(filepath.Dir(dir), "provider-input.json"))
	} else {
		suite, e := configSuiteFor(dist, bundle)
		if e != nil {
			return e
		}
		if bundle != "" && suite.SHA != bundle {
			return errors.New("HTTP calibration suite digest differs")
		}
		loop.routes, err = httpCalibrationRoutes(ctx, suite, filepath.Join(dir, "assets"), source)
	}
	if err != nil {
		return err
	}
	output := filepath.Join(dir, "provider")
	if err = os.Mkdir(output, 0700); err != nil {
		return err
	}
	err = loop.serve(ctx, output)
	status, reason := "completed", "SIGTERM"
	if err != nil {
		status, reason = "partial", err.Error()
	} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		status, reason = "expired", "deadline"
	} else if lifetime.Err() != nil {
		reason = "controller-eof"
	}
	summary := map[string]any{
		"schemaVersion": 1, "kind": "http-go-calibration-summary", "status": status, "reason": reason,
		"requests": loop.requests, "errors": loop.errors, "samples": loop.samples, "routes": len(loop.routes),
		"runtime": runtime.Version(), "track": track, "performanceAccepted": false,
		"scope": "Loopback fixed responses. Utilization measures elapsed time serving requests on the Go provider dispatch loop.",
	}
	wire, marshalErr := jsJSON(summary)
	if marshalErr != nil {
		return marshalErr
	}
	if _, saveErr := publishHTTPReceipt(context.Background(), filepath.Join(output, "summary.json"), wire); saveErr != nil {
		return fmt.Errorf("save calibration summary: %w", saveErr)
	}
	return err
}
