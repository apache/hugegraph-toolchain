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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type attemptCalibration struct {
	Identity        json.RawMessage
	Representatives []calibrationRepresentative
}
type throughputAttemptRequest struct {
	Calibration                      *attemptCalibration
	ControllerSubmissions            bool
	Preview, Profile                 json.RawMessage
	Directory, InputSHA256, TaskRoot string
	SuiteSize                        int
	StartedAtMs                      *int64
}

type pendingThroughputCase struct {
	CaseID string `json:"caseId"`
	Stage  string `json:"stage"`
}

// Reserve the attempt before creating any artifacts. A crash leaves an
// inspectable attempt; another run must never adopt it or change its files.
func (r throughputAttemptRequest) start() (json.RawMessage, error) {
	state, err := readGraphState(r.Preview)
	if err != nil {
		return nil, err
	}
	var ids []string
	if !filepath.IsAbs(r.Directory) || !digestPattern.MatchString(r.InputSHA256) || json.Unmarshal(state.get("cases"), &ids) != nil || len(ids) == 0 || !json.Valid(r.Profile) {
		return nil, errors.New("Invalid throughput attempt input")
	}
	state.set("profile", r.Profile)
	var plan bytes.Buffer
	if err = json.Indent(&plan, state.wire(), "", "  "); err != nil {
		return nil, err
	}
	plan.WriteByte('\n')
	state.remove("profile")
	state.set("directory", r.Directory)
	state.set("inputSha256", r.InputSHA256)
	state.set("status", "running")
	state.set("stages", []any{})
	state.set("selections", []any{})
	state.set("calibration", nil)
	state.set("activeTask", nil)
	state.set("failure", nil)
	state.set("usedTraceBytes", 0)
	pending := make([]pendingThroughputCase, len(ids))
	for i, id := range ids {
		pending[i] = pendingThroughputCase{id, "exploration-and-confirmation"}
	}
	state.set("incomplete", pending)

	if err = os.MkdirAll(filepath.Dir(r.Directory), 0700); err != nil {
		return nil, err
	}
	if err = os.Mkdir(r.Directory, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, invalidConfig("THROUGHPUT_EXISTS", "Existing attempt is never replayed; inspect state.json and its original active task")
		}
		return nil, err
	}
	statePath := filepath.Join(r.Directory, "state.json")
	if err = syncBytes(statePath, append(state.wire(), '\n')); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(r.Directory, "plan.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(plan.Bytes())
	if err == nil {
		err = f.Sync()
	}
	closed := f.Close()
	if err != nil {
		return nil, err
	}
	if closed != nil {
		return nil, closed
	}
	state.set("planSha256", fmt.Sprintf("%x", sha256.Sum256(plan.Bytes())))
	result := state.wire()
	return result, syncBytes(statePath, append(result, '\n'))
}

func startThroughputAttempt(input io.Reader, output io.Writer) int {
	var req throughputAttemptRequest
	if err := json.NewDecoder(input).Decode(&req); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	state, err := req.start()
	var issue *configProblem
	if errors.As(err, &issue) {
		return detailedCommandError(issue.Code, issue.Message, issue.ExitCode, false, issue.Details)
	}
	var path *os.PathError
	var file *artifactFault
	if errors.As(err, &path) {
		file = artifactIO(path.Op, path.Path, path.Err)
	} else if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	enc := json.NewEncoder(output)
	enc.SetEscapeHTML(false)
	if enc.Encode(struct {
		State json.RawMessage `json:"state,omitempty"`
		File  *artifactFault  `json:"file,omitempty"`
	}{state, file}) != nil {
		return 6
	}
	return 0
}
