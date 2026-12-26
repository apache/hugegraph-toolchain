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
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
)

// JSON string tokens retain the original JS code units even for custom
// component arguments. Numbers have already passed the safe-integer schema.
type loaderLaunchJob struct {
	Config struct {
		Target struct {
			Host, Graph, GraphSpace json.RawMessage
			Port                    float64
		}
		BatchSize, BatchThreads, ParserThreads, TimeoutSeconds, HeapMiB float64
		CheckVertex                                                     *bool
	}
	Runtime       struct{ Command []json.RawMessage }
	Prerequisites json.RawMessage
}
type loaderLaunch struct {
	Executed    bool  `json:"executed"`
	Command     []any `json:"command"`
	Environment struct {
		JVMOpts string `json:"JVM_OPTS"`
	} `json:"environment"`
	Prerequisites json.RawMessage `json:"prerequisites"`
	OutcomePolicy string          `json:"outcomePolicy"`
}

func (j loaderLaunchJob) preview(mapping json.RawMessage) loaderLaunch {
	c := j.Config
	result := loaderLaunch{Prerequisites: j.Prerequisites, OutcomePolicy: "always-reconcile-after-dispatch"}
	for _, arg := range j.Runtime.Command {
		result.Command = append(result.Command, arg)
	}
	num := func(i float64) string { return strconv.FormatInt(int64(i), 10) }
	args := append(result.Command, "--file", mapping, "--host", c.Target.Host, "--port", num(c.Target.Port), "--graph", c.Target.Graph)
	if len(c.Target.GraphSpace) > 0 {
		args = append(args, "--graphspace", c.Target.GraphSpace)
	}
	check := c.CheckVertex == nil || *c.CheckVertex
	result.Command = append(args,
		"--batch-size", num(c.BatchSize), "--batch-insert-threads", num(c.BatchThreads),
		"--parser-threads", num(c.ParserThreads), "--timeout", num(c.TimeoutSeconds),
		"--retry-times", "0", "--batch-failure-fallback", "false", "--max-read-errors", "1",
		"--max-parse-errors", "1", "--max-insert-errors", "1", "--incremental-mode", "false",
		"--failure-mode", "false", "--check-vertex", strconv.FormatBool(check), "--create-graph", "false")
	result.Environment.JVMOpts = "-Xmx" + num(c.HeapMiB) + "m"
	return result
}

func loaderLaunchProtocol(r io.Reader, w io.Writer) error {
	var in struct {
		Job         loaderLaunchJob
		MappingPath json.RawMessage
	}
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(in.Job.preview(in.MappingPath))
}

func (checked *checkedLoaderJob) launch(outputDir string) (loaderLaunch, error) {
	// Use the exact object whose digest was verified. A typed Go decoder
	// can otherwise merge fields from duplicates that JSON.parse discarded.
	raw, err := jsJSON(map[string]any{"config": checked.config, "runtime": map[string]any{"command": checked.runtime["command"]}, "prerequisites": checked.prerequisites})
	if err != nil {
		return loaderLaunch{}, err
	}
	var job loaderLaunchJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return loaderLaunch{}, err
	}
	path, err := filepath.Abs(filepath.Join(outputDir, "struct.json"))
	if err != nil {
		return loaderLaunch{}, err
	}
	mapping, err := jsJSON(path)
	if err != nil {
		return loaderLaunch{}, err
	}
	return job.preview(mapping), nil
}

func loaderRunCommand(a componentAction, pretty bool) (int, bool) {
	if a.Path != "benchmark loader-run" {
		return 0, false
	}
	opts := a.optionValues()
	job, fault := readCheckedLoader(a.Args[0].(string), false)
	if fault != nil {
		return commandError(fault.Code, fault.Message, fault.Exit), true
	}
	if job == nil {
		return 0, false
	}
	if opts["execute"] == true {
		return executeLoaderCommand(job, opts["out"].(string), pretty)
	}
	p, err := job.launch(opts["out"].(string))
	if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6), true
	}
	return output("benchmark.loader-run", p, pretty), true
}
