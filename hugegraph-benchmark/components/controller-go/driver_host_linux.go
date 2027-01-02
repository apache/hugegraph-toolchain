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
	"os"
	"strconv"
	"strings"
)

func driverHardware() (string, []string, uint64) {
	release, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	cpu, _ := os.ReadFile("/proc/cpuinfo")
	mem, _ := os.ReadFile("/proc/meminfo")
	models := []string{}
	for _, line := range strings.Split(string(cpu), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if ok && (strings.TrimSpace(name) == "model name" || strings.TrimSpace(name) == "Processor") {
			models = append(models, strings.TrimSpace(value))
		}
	}
	var total uint64
	for _, line := range strings.Split(string(mem), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "MemTotal:" && fields[2] == "kB" {
			kb, _ := strconv.ParseUint(fields[1], 10, 64)
			total = kb * 1024
			break
		}
	}
	return string(release), models, total
}
