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
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
)

func capacityReportRead(ctx context.Context, path string, cap int64) ([]byte, error) {
	raw, err := calibrationRead(ctx, path, cap)
	switch evCode(err, "") {
	case "CALIBRATION_INPUT_FILE":
		return nil, evIssue("CAPACITY_REPORT_INPUT_FILE")
	case "CALIBRATION_INPUT_CHANGED":
		return nil, evIssue("CAPACITY_REPORT_INPUT_CHANGED")
	}
	return raw, err
}

var nativeStudyBinary = regexp.MustCompile(`^dist/native/(?:(?:linux|darwin)-(?:arm64|x64)/hgbench|win32-(?:arm64|x64)/hgbench\.exe)$`)
var capacitySourceNames = []string{"components", "src", "dist", "release", "benchmarks", "presets"}

func capacityInventoryDigest(files []presetFile) (string, error) {
	raw, err := jsJSONLine(files, true)
	if err != nil {
		return "", err
	}
	return evidenceSHA(raw), nil
}

// Report provenance includes every real local component and release file,
// including binaries for other architectures in a portable installation.
func capacityImplementation(ctx context.Context, dist string) (json.RawMessage, error) {
	base := filepath.Dir(dist)
	files := []presetFile{}
	var total int64
	buf := make([]byte, 128<<10)
	for _, name := range append(slices.Clone(capacitySourceNames), "package.json") {
		err := filepath.WalkDir(filepath.Join(base, name), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(base, path)
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if strings.Count(rel, "/") > 16 {
					return evIssue("CAPACITY_REPORT_SOURCE_BUDGET")
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return evIssue("CAPACITY_REPORT_SOURCE_TYPE")
			}
			if len(files) >= 4096 {
				return evIssue("CAPACITY_REPORT_SOURCE_BUDGET")
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			controller := nativeStudyBinary.MatchString(rel)
			if info.Size() > 32<<20 || !controller && info.Size() > 8<<20 {
				return evIssue("CAPACITY_REPORT_INPUT_FILE")
			}
			if !controller {
				total += info.Size()
				if total > 32<<20 {
					return evIssue("CAPACITY_REPORT_SOURCE_BUDGET")
				}
			}
			sum, err := confirmationFileHash(ctx, path, info.Size(), buf)
			if err != nil {
				return err
			}
			files = append(files, presetFile{rel, int(info.Size()), sum})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(files, func(a, b presetFile) int {
		return slices.Compare(utf16.Encode([]rune(a.Path)), utf16.Encode([]rune(b.Path)))
	})
	digest, err := capacityInventoryDigest(files)
	if err != nil {
		return nil, err
	}
	return evRecord("scope files contentDigest", "physical-local-components-src-dist-release-benchmarks-presets-and-package; installed-dependency-bytes-not-attested", files, digest), nil
}

func capacityWorkerBody(ctx context.Context, dist string, args []string) error {
	if len(args) < 5 || args[1] != "--plan" || !filepath.IsAbs(args[2]) {
		return evIssue("CAPACITY_REPORT_COMMAND")
	}
	plan := args[2]
	switch args[0] {
	case "__verify-plan", "__verify-confirmation-plan":
		if len(args) != 5 || args[3] != "--out" || !filepath.IsAbs(args[4]) {
			return evIssue("CAPACITY_REPORT_OPTIONS")
		}
		var result json.RawMessage
		var err error
		if args[0] == "__verify-plan" {
			result, err = verifyCapacity(ctx, dist, plan, os.Getenv("HGBENCH_NODE"), installedConfigContracts(dist))
		} else {
			result, err = (confirmationWorkflowRequest{Action: "verify", File: plan, Independence: true}).run(ctx, dist)
		}
		if err != nil {
			return err
		}
		output := newGraphState()
		evView(result).copyTo(output, "plan contentDigest sourceIndependence")
		raw, err := prettyHTTPDocument(output.wire())
		if err != nil {
			return err
		}
		if len(raw) > 8<<20 {
			return evIssue("CAPACITY_REPORT_PLAN_OUTPUT")
		}
		return publishWorkflowBytes(ctx, args[4], raw)
	case "__point":
		if len(args) != 9 || args[3] != "--execution" || args[5] != "--out" || args[7] != "--max-bytes" || !filepath.IsAbs(args[4]) || !filepath.IsAbs(args[6]) {
			return evIssue("CAPACITY_REPORT_OPTIONS")
		}
		cap, err := strconv.ParseInt(args[8], 10, 64)
		if err != nil || cap < 1 || cap > 32<<20 {
			return evIssue("CAPACITY_REPORT_POINT_LIMIT")
		}
		result, err := normalizeStudy(ctx, dist, plan, args[4], true)
		if err != nil {
			return err
		}
		raw, err := prettyHTTPDocument(evRecord("verification analysis reportContext", result.Verification, result.Analysis, result.Context))
		if err != nil {
			return err
		}
		if int64(len(raw)) > cap {
			return evIssue("CAPACITY_REPORT_POINT_OUTPUT")
		}
		return publishWorkflowBytes(ctx, args[6], raw)
	}
	return evIssue("CAPACITY_REPORT_COMMAND")
}
func capacityWorkerCommand(dist string, args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	var sha string
	if len(args) > 0 && args[0] == "__boundary" {
		sha, err = capacityBoundaryWorker(ctx, dist, args)
	} else {
		err = capacityWorkerBody(ctx, dist, args)
	}
	if err != nil {
		_ = json.NewEncoder(os.Stderr).Encode(capacityReportError(err))
		return 6
	}
	if sha != "" {
		_ = json.NewEncoder(os.Stdout).Encode(evRecord("ok receiptSha256", true, sha))
	} else {
		fmt.Fprintln(os.Stdout, `{"ok":true}`)
	}
	return 0
}
func capacityReportError(err error) json.RawMessage {
	issue := studyFailure(err, "CAPACITY_REPORT_FAILED")
	var f *workflowFault
	if errors.As(err, &f) {
		issue = &studyProblem{f.Code, f.Message}
	}
	return evRecord("ok error", false, evRecord("code message retryable", issue.code, issue.message, false))
}

type capacityAudit struct {
	code    int
	failure string
	wire    *graphState
}

func runCapacityVerifier(ctx context.Context, args []string, timeout int64) capacityAudit {
	grace := 3 * time.Second
	if args[0] == "__verify-confirmation-plan" {
		grace = 7 * time.Second
	}
	cmd := groupedHTTPComponent{family: "capacity", title: "Capacity", operation: "Report worker", limit: 256 << 10}
	exe, err := os.Executable()
	var stdout, stderr []byte
	var status int
	if err == nil {
		stdout, stderr, status, err = cmd.run(ctx, exe, append([]string{"__capacity-verifier"}, args...), time.Duration(timeout)*time.Millisecond, grace)
	}
	a := capacityAudit{code: status, wire: newGraphState()}
	var code, failure any
	if err != nil {
		a.failure = "CAPACITY_REPORT_SPAWN"
		var fault *workflowFault
		if errors.As(err, &fault) {
			switch fault.Code {
			case "HTTP_CAPACITY_OUTPUT":
				a.failure = "CAPACITY_REPORT_COMMAND_OUTPUT"
			case "HTTP_CAPACITY_TIMEOUT":
				a.failure = "CAPACITY_REPORT_WORKER_TIMEOUT"
			case "HTTP_CAPACITY_CANCELLED":
				a.failure = "CAPACITY_REPORT_CANCELLED"
			}
		}
		if ctx.Err() != nil {
			a.failure = "CAPACITY_REPORT_CANCELLED"
		}
		failure = a.failure
	} else if status >= 0 {
		code = status
	}
	a.wire.set("code", code)
	a.wire.set("signal", nil)
	a.wire.set("failure", failure)
	a.wire.set("stdout", string(stdout))
	a.wire.set("stderr", string(stderr))
	return a
}
