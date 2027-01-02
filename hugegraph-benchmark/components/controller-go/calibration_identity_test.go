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
	"strings"
	"testing"
)

func TestCalibrationCPUFeatureLinesPreserveTheOriginalTextAndOrder(t *testing.T) {
	lines := []string{"model name  : ABC", " microcode: leading space is excluded", "flags\t: aaa bbb", "frequency: 1000", "Features: def", "microcode\u00a0: 0x01", "flags-other: none"}
	source := strings.Join(lines, "\n")
	digest, err := cpuFeatureDigest(&source)
	expected, _ := valueDigest([]string{lines[0], lines[2], lines[4], lines[5]})
	if err != nil || digest != expected {
		t.Fatalf("CPU feature digest %s, want %s, error %v", digest, expected, err)
	}
	empty, err := cpuFeatureDigest(nil)
	expected, _ = valueDigest([]string{})
	if err != nil || empty != expected {
		t.Fatalf("absent cpuinfo: digest %s, want %s, error %v", empty, expected, err)
	}
}
