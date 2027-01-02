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
	"encoding/binary"
	"syscall"
)

func driverHardware() (string, []string, uint64) {
	release, _ := syscall.Sysctl("kern.osrelease")
	model, _ := syscall.Sysctl("machdep.cpu.brand_string")
	// Darwin's Sysctl string helper removes one trailing NUL byte.
	size, _ := syscall.Sysctl("hw.memsize")
	var raw [8]byte
	copy(raw[:], size)
	return release, []string{model}, binary.LittleEndian.Uint64(raw[:])
}
