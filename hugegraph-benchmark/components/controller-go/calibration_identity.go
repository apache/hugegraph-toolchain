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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func calibrationText(path string, source planSource) (*string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	} // Missing/unsupported host counters are recorded as null.
	text := string(raw)
	if !utf8.Valid(raw) {
		if err = source(planSourceStep{Action: "decode-text", Bytes: raw}, &text); err != nil {
			return nil, err
		}
	}
	text = strings.Trim(text, ecmaWhitespace)
	return &text, nil
}

func cpuFeatureDigest(info *string) (string, error) {
	lines := []string{}
	if info != nil {
		for _, line := range strings.Split(*info, "\n") {
			prefix, _, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			switch strings.TrimRight(prefix, ecmaWhitespace) {
			case "flags", "Features", "model name", "microcode":
				lines = append(lines, line)
			}
		}
	}
	return valueDigest(lines)
}

// A Go provider and a V8 provider have distinct sampling and execution
// identities. Reuse requires the same provider, driver, plan and raw reader.
func (r throughputPlanRequest) driverIdentity(dist string, host json.RawMessage, nodeBinary string, source planSource) (*graphState, error) {
	facts, err := readGraphState(host)
	if err != nil {
		return nil, err
	}
	identity := newGraphState()
	native := registeredDriver(r.Executor)
	fields := []string{"hostname", "platform", "arch", "release", "cpus", "totalmem"}
	if native {
		identity.set("policy", "light-go-driver-v1")
		fields = append(fields, "go", "logicalCPUs")
	} else {
		identity.set("policy", "light-http-driver-v1")
		fields = append(fields, "node")
	}
	for _, name := range fields {
		value := facts.get(name)
		if value == nil {
			return nil, fmt.Errorf("Missing driver runtime field: %s", name)
		}
		identity.set(name, value)
	}
	boot, err := calibrationText("/proc/sys/kernel/random/boot_id", source)
	if err != nil {
		return nil, err
	}
	identity.set("boot", boot)
	info, err := calibrationText("/proc/cpuinfo", source)
	if err != nil {
		return nil, err
	}
	features, err := cpuFeatureDigest(info)
	if err != nil {
		return nil, err
	}
	identity.set("cpuFeatures", features)
	for _, field := range [][2]string{{"quota", "/sys/fs/cgroup/cpu.max"}, {"memoryMax", "/sys/fs/cgroup/memory.max"}} {
		v, err := calibrationText(field[1], source)
		if err != nil {
			return nil, err
		}
		identity.set(field[0], v)
	}
	if len(r.Executor) > 0 {
		executor, err := readGraphState(r.Executor)
		if err != nil {
			return nil, err
		}
		binary, err := readGraphState(executor.get("binary"))
		if err != nil {
			return nil, err
		}
		binary.remove("path")
		executor.set("binary", binary.wire())
		identity.set("executor", executor.wire())
	} else {
		sum, _, err := fileDigest(nodeBinary)
		if err != nil {
			return nil, err
		}
		identity.set("executor", map[string]string{"engine": "node", "sha256": sum})
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	reader, _, err := fileDigest(exe)
	if err != nil {
		return nil, err
	}
	identity.set("rawReaderSha256", reader)
	dir := filepath.Join(filepath.Dir(dist), "components", "http")
	files := [][2]string{}
	programs := []string{"runner.mjs", "analyzer.mjs", "go-engine.mjs", "light-provider.mjs", "generator-provider.mjs"}
	if native {
		programs = nil
		files = append(files, [2]string{"hgbench", reader})
	}
	for _, name := range programs {
		sum, _, err := fileDigest(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		files = append(files, [2]string{name, sum})
	}
	identity.set("implementation", files)
	identity.set("requestTimeoutMs", r.RequestTimeoutMs)
	identity.set("drainMs", r.DrainMs)
	identity.set("maxResponseBytes", r.MaxResponseBytes)
	identity.set("authorization", r.Authorization)
	identity.set("encoding", r.Encoding)
	identity.set("validation", "full-canonical-answer")
	identity.set("connection", "http1-keepalive-default")
	if r.Track == "graph" {
		identity.set("graphProtocol", "graph-pool-v1")
		for _, field := range [][2]string{{"validator", "graph-validation.mjs"}, {"provider", "graph-provider.mjs"}} {
			if native {
				identity.set(field[0], reader)
				continue
			}
			sum, _, err := fileDigest(filepath.Join(dir, field[1]))
			if err != nil {
				return nil, err
			}
			identity.set(field[0], sum)
		}
	}
	return identity, nil
}
