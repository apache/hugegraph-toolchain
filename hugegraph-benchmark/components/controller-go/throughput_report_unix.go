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
	"path/filepath"
)

// Raw evidence and optional target diagnostics share one reader per report.
func nativeArchiveReport(ctx context.Context, dist string, r archiveReportRequest) (json.RawMessage, error) {
	var proc *workflowProcess
	defer func() {
		if proc != nil {
			proc.close()
		}
	}()
	source := func(step reportSourceStep, dest any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if step.Action == "analyze" {
			stage, err := readNativeRawStage(ctx, step.Directory, nil)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !errors.Is(err, errProtocolCompatibility) {
				reading := dest.(*reportStageReading)
				if err != nil {
					reading.Issue = "Error: " + err.Error()
				} else {
					reading.Analysis = stage.Analysis
				}
				return nil
			}
		}
		if proc == nil {
			node := os.Getenv("HGBENCH_NODE")
			if node == "" {
				node = "node"
			}
			var err error
			proc, err = startWorkflowProcess(ctx, node, filepath.Join(filepath.Dir(dist), "components/http/throughput-reader.mjs"), "report-facts")
			if err != nil {
				return err
			}
			if err = proc.out.Encode(r); err != nil {
				return err
			}
		}
		_, err := exchangeWorkflowFact(proc.out.Encode, proc.in.Decode, step, dest)
		return err
	}
	result, err := replayThroughputReport(ctx, dist, r, source)
	if errors.Is(err, errProtocolCompatibility) {
		var data json.RawMessage
		err = source(reportSourceStep{Action: "legacy-report"}, &data)
		return data, err
	}
	if err != nil {
		return nil, err
	}
	return jsJSON(result)
}
