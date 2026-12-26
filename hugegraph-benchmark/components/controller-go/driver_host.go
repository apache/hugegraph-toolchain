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
	"os"
	"runtime"
	"strings"
)

func registeredDriver(raw json.RawMessage) bool {
	var e struct{ Engine string }
	return json.Unmarshal(raw, &e) == nil && e.Engine == "go-http-v1"
}

func nativeDriverHost() (json.RawMessage, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	release, models, total := driverHardware()
	machine := map[string]any{
		"go": runtime.Version(), "hostname": host, "platform": runtime.GOOS, "arch": runtime.GOARCH,
		"release": strings.TrimSpace(release), "cpus": models, "totalmem": total, "logicalCPUs": runtime.NumCPU(),
	}
	return jsJSON(machine)
}
