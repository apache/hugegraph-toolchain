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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

type httpSealRequest struct {
	Go, InPlace, ServiceChecks bool
	PlannedRuns                int
	Files, Runs                []string
	Reason, Unfinished         json.RawMessage
}

var unfinishedFile = regexp.MustCompile(`^(?:requests|runs|traces)/(r\d{4})\.`)
var failedProbeFile = regexp.MustCompile(`^(?:result\.json|p\d{4}\.(?:json|ndjson|request\.json))$`)

func (s httpSealRequest) failed() bool {
	var reason string
	return json.Unmarshal(s.Reason, &reason) == nil && reason != ""
}

// Read each artifact through a single descriptor for both its size and digest.
// Keep insertion order, even when a failed probe rediscovered a tracked file.
func (s httpSealRequest) inventory(ctx context.Context, root string) (json.RawMessage, error) {
	names := append([]string{}, s.Files...)
	failed := s.failed()
	if failed {
		for _, phase := range []string{"preflight", "postcheck"} {
			entries, err := os.ReadDir(filepath.Join(root, phase))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				if failedProbeFile.MatchString(entry.Name()) {
					names = append(names, phase+"/"+entry.Name())
				}
			}
		}
	}
	seen, completed := map[string]bool{}, map[string]bool{}
	for _, id := range s.Runs {
		completed[id] = true
	}
	files, partial := []httpAttachment{}, []httpAttachment{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if !localArtifactPath(name) {
			return nil, errors.New("Invalid workflow evidence path")
		}
		sum, n, err := fileDigestContext(ctx, filepath.Join(root, filepath.FromSlash(name)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		f := httpAttachment{name, sum, n}
		if failed {
			match := unfinishedFile.FindStringSubmatch(name)
			if len(match) > 0 && !completed[match[1]] {
				partial = append(partial, f)
				continue
			}
		}
		files = append(files, f)
	}
	lock := newGraphState()
	if s.Go {
		lock.set("schemaVersion", 3)
		lock.set("engine", "go-http-v1")
	} else {
		lock.set("schemaVersion", 2)
	}
	lock.set("kind", "http-raw-evidence")
	lock.set("serviceChecks", s.ServiceChecks)
	lock.set("runs", s.Runs)
	lock.set("files", files)
	if s.InPlace {
		status := "complete"
		if failed {
			status = "partial"
		}
		exec := newGraphState()
		exec.set("state", status)
		exec.set("reason", s.Reason)
		if len(s.Unfinished) > 0 && string(s.Unfinished) != "null" {
			exec.set("unfinished", s.Unfinished)
		}
		exec.set("plannedRuns", s.PlannedRuns)
		lock.set("execution", exec.wire())
		lock.set("partialFiles", partial)
	}
	return lock.wire(), nil
}

func publishWorkflowBytes(ctx context.Context, path string, body []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := publishNewHTTPFile(path, body)
	if errors.Is(err, os.ErrExist) {
		return &os.PathError{Op: "open", Path: path, Err: syscall.EEXIST}
	}
	if err != nil {
		var link *os.LinkError
		if !errors.As(err, &link) {
			return err
		}
		// A filesystem which cannot link the complete temporary file may
		// still support the original create-only writer.
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		info, _ := f.Stat()
		_, err = f.Write(body)
		if err == nil {
			err = f.Sync()
		}
		closed := f.Close()
		if err == nil {
			err = closed
		}
		if err != nil {
			if now, e := os.Lstat(path); e == nil && info != nil && os.SameFile(info, now) {
				_ = os.Remove(path)
			}
			return err
		}
	}
	return nil
}

func publishHTTPReceipt(ctx context.Context, path string, wire json.RawMessage) (string, error) {
	body, err := prettyHTTPDocument(wire)
	if err != nil {
		return "", err
	}
	if err = publishWorkflowBytes(ctx, path, body); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(body)), nil
}

func (s httpSealRequest) finish(ctx context.Context, root string, report func() error) error {
	wire, err := s.inventory(ctx, root)
	if err != nil {
		return err
	}
	manifest := filepath.Join(root, "raw.lock.json")
	sealed, err := publishHTTPReceipt(ctx, manifest, wire)
	if err != nil {
		return err
	}
	if err = report(); err != nil {
		return err
	}
	observed, _, err := fileDigestContext(ctx, manifest)
	if err != nil {
		return err
	}
	if observed != sealed {
		return errors.New("Raw manifest changed during analysis")
	}
	reportSHA, _, err := fileDigestContext(ctx, filepath.Join(root, "analysis", "report.json"))
	if err != nil {
		return err
	}
	marker := "completed"
	if s.failed() {
		marker = "partial"
	}
	receipt, err := jsJSON(struct {
		Version  int             `json:"schemaVersion"`
		Kind     string          `json:"kind"`
		Runs     int             `json:"runs"`
		Manifest string          `json:"rawManifestSha256"`
		Report   string          `json:"reportSha256"`
		Reason   json.RawMessage `json:"reason"`
		Accepted bool            `json:"performanceAccepted"`
	}{1, "http-workflow-" + marker, len(s.Runs), sealed, reportSHA, s.Reason, false})
	if err != nil {
		return err
	}
	_, err = publishHTTPReceipt(ctx, filepath.Join(root, marker+".json"), receipt)
	return err
}

func sealHTTPWorkflow(root string, input io.Reader, output io.Writer) error {
	defer workloadSignals()()
	in, out := json.NewDecoder(input), json.NewEncoder(output)
	out.SetEscapeHTML(false)
	var s httpSealRequest
	if err := in.Decode(&s); err != nil {
		return err
	}
	if !filepath.IsAbs(root) || s.Runs == nil || s.Files == nil {
		return errors.New("Invalid workflow seal request")
	}
	ctx, cancel, read := workflowFrames(in)
	defer cancel()
	err := s.finish(ctx, root, func() error {
		if err := out.Encode(map[string]string{"action": "report"}); err != nil {
			return err
		}
		var ack struct{ Reported bool }
		if err := read(&ack); err != nil {
			return err
		}
		if !ack.Reported {
			return errors.New("Missing workflow analysis acknowledgement")
		}
		return nil
	})
	var file *os.PathError
	switch {
	case err == nil:
		return out.Encode(map[string]string{"action": "done"})
	case errors.Is(err, io.EOF) || errors.Is(err, context.Canceled):
		return io.EOF
	case errors.As(err, &file):
		return out.Encode(map[string]any{"action": "file-error", "fault": artifactIO(file.Op, file.Path, file.Err)})
	default:
		return out.Encode(map[string]string{"action": "failure", "message": err.Error()})
	}
}
