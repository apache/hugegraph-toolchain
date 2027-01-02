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
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func isolateProvider(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func legacy(script string, args []string) int {
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	path, err := exec.LookPath(node)
	if err == nil {
		err = syscall.Exec(path, append([]string{path, script}, args...), os.Environ())
	}
	fmt.Fprintln(os.Stderr, err)
	return 6
}
