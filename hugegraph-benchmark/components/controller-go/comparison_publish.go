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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func prepareReportDirectory(dir string) *reportFault {
	parent := filepath.Dir(dir)
	err := os.MkdirAll(parent, 0700)
	parentReady := err == nil
	if parentReady {
		err = os.Mkdir(dir, 0700)
	}
	if err == nil {
		return nil
	}
	cause := filesystemCode(err)
	if !parentReady && cause == "ENOTDIR" {
		// mkdir({recursive:true}) reports EEXIST when the final parent
		// component is a file, ENOTDIR when a preceding component is a file.
		if _, e := os.Lstat(parent); e == nil {
			cause = "EEXIST"
		}
	}
	details := map[string]string{"path": dir, "cause": cause}
	if parentReady && cause == "EEXIST" {
		return &reportFault{"REPORT_OUTPUT_EXISTS", "Output exists; choose a new --out directory: " + dir, details}
	}
	return &reportFault{"REPORT_OUTPUT_PATH", fmt.Sprintf("Cannot create output %s; check parent directory and permissions (%s)", dir, cause), details}
}

type comparisonReceipt struct {
	Report              string `json:"report"`
	JSON                string `json:"json"`
	Charts              int    `json:"charts"`
	Bytes               int    `json:"bytes"`
	PerformanceAccepted bool   `json:"performanceAccepted"`
}

func writeReportFile(ctx context.Context, path string, mode fs.FileMode, contents io.WriterTo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = contents.WriteTo(f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

type reportPublication struct {
	files        [][2]string
	attachments  []throughputAttachment
	json         string
	size, charts int
	partial      bool
}

func (p reportPublication) publish(ctx context.Context, dir string) (comparisonReceipt, *reportFault, error) {
	var receipt comparisonReceipt
	if err := ctx.Err(); err != nil {
		return receipt, nil, err
	}
	for _, f := range p.files {
		if !localArtifactPath(f[0]) {
			return receipt, nil, fmt.Errorf("invalid report artifact path")
		}
	}
	for _, f := range p.attachments {
		if !localArtifactPath(f.Path) {
			return receipt, nil, fmt.Errorf("invalid diagnostic attachment path")
		}
	}
	dirMode, fileMode := fs.FileMode(0700), fs.FileMode(0600)
	if p.partial {
		// Partial throughput reports historically require an existing parent.
		if err := os.Mkdir(dir, 0700); err != nil {
			return receipt, nil, err
		}
		dirMode, fileMode = 0777, 0666
	} else if fault := prepareReportDirectory(dir); fault != nil {
		return receipt, fault, nil
	}
	if err := os.Mkdir(filepath.Join(dir, "charts"), dirMode); err != nil {
		return receipt, nil, err
	}
	for _, f := range p.files {
		mode := fileMode
		if strings.HasSuffix(f[0], "-concurrency.svg") {
			mode = 0666
		}
		if err := writeReportFile(ctx, filepath.Join(dir, filepath.FromSlash(f[0])), mode, strings.NewReader(f[1])); err != nil {
			return receipt, nil, err
		}
	}
	for _, f := range p.attachments {
		if err := ctx.Err(); err != nil {
			return receipt, nil, err
		}
		path := filepath.Join(dir, "target-diagnostics", filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
			return receipt, nil, err
		}
		if err := writeReportFile(ctx, path, 0666, bytes.NewReader(f.Bytes)); err != nil {
			return receipt, nil, err
		}
	}
	if err := writeReportFile(ctx, filepath.Join(dir, "report.json"), fileMode, strings.NewReader(p.json)); err != nil {
		return receipt, nil, err
	}
	return comparisonReceipt{Report: filepath.Join(dir, "report.html"), JSON: filepath.Join(dir, "report.json"), Charts: p.charts, Bytes: p.size}, nil, nil
}

// The comparison view has its own output budget. Version 0.2 adds the
// throughput introduction, concurrency charts and bounded diagnostic archive.
func preparePublication(view, report json.RawMessage, curves []chartCurveGroup, throughput *throughputPageOptions) (reportPublication, *reportFault, error) {
	p := reportPublication{partial: len(view) == 0}
	if len(report) == 0 {
		report = view
	}
	if len(report) == 0 {
		return p, nil, fmt.Errorf("missing report data")
	}
	p.json = prettyReportJSON(report) + "\n"
	p.size = len(p.json)
	if p.partial {
		if throughput == nil {
			return p, nil, fmt.Errorf("missing comparison view")
		}
		p.files = [][2]string{{"report.html", "<!doctype html><html><head><meta charset='utf-8'><title>HTTP throughput</title></head><body><p>No target measurement completed.</p></body></html>"}}
		p.size += len(p.files[0][1])
	} else {
		files, fault, err := renderComparison(view, curves)
		if fault != nil || err != nil {
			return p, fault, err
		}
		p.files = files
		p.charts = len(files) - 4
		for _, f := range files {
			p.size += len(f[1])
		}
		if p.size > reportContract.MaxBytes {
			return p, &reportFault{Code: "REPORT_TOO_LARGE", Message: "Report exceeds 64 MiB; split inputs into smaller comparisons"}, nil
		}
	}
	if throughput != nil {
		intro, extra, err := throughputExtras(*throughput, report)
		if err != nil {
			return p, nil, err
		}
		p.files[0][1] = strings.Replace(p.files[0][1], "<body>", "<body>"+intro, 1)
		p.files = append(p.files, extra...)
		p.charts += len(extra)
		p.size += len(intro)
		for _, f := range extra {
			p.size += len(f[1])
		}
		p.attachments = throughput.Attachments
		for _, f := range p.attachments {
			p.size += len(f.Bytes)
		}
	}
	return p, nil, nil
}
func comparisonPublication(r io.Reader, w io.Writer) error {
	var request struct {
		View, Report json.RawMessage
		Curves       []chartCurveGroup
		Directory    string
		Throughput   *throughputPageOptions
	}
	in, out := json.NewDecoder(r), json.NewEncoder(w)
	if err := in.Decode(&request); err != nil {
		return err
	}
	if !filepath.IsAbs(request.Directory) {
		return fmt.Errorf("expected absolute report destination")
	}
	publication, fault, err := preparePublication(request.View, request.Report, request.Curves, request.Throughput)
	if err != nil {
		return err
	}
	finish := func(v any) error { return out.Encode(map[string]any{"action": "done", "result": v}) }
	if fault != nil {
		return finish(map[string]any{"error": fault})
	}
	// No directory exists until the caller is still present after rendering.
	if err := out.Encode(map[string]string{"action": "publish"}); err != nil {
		return err
	}
	var ack struct{ Publish bool }
	if err := in.Decode(&ack); err != nil {
		return err
	}
	if !ack.Publish {
		return fmt.Errorf("missing report publication acknowledgement")
	}
	ctx, cancel := whileConnected(in)
	defer cancel()
	receipt, fault, err := publication.publish(ctx, request.Directory)
	if err != nil {
		var failure *os.PathError
		if errors.As(err, &failure) {
			return finish(map[string]any{"error": reportFault{Code: filesystemCode(err), Message: failure.Error()}})
		}
		return err
	}
	if fault != nil {
		return finish(map[string]any{"error": fault})
	}
	return finish(map[string]any{"data": receipt})
}
