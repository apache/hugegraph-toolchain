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
	"fmt"
	"regexp"
)

// Java Loader emits decimal counters. Match ECMAScript whitespace from the
// original acknowledgement reader, including non-breaking spaces and BOM.
const loaderSpace = `[\s\v\p{Zs}\x{2028}\x{2029}\x{FEFF}]*`

var loaderCounter = regexp.MustCompile(`(vertex|edge) (parse|insert) (success|failure)` + loaderSpace + `:` + loaderSpace + `([0-9]+)`)

type counterKey struct{ kind, phase, result string }

func checkLoaderSummary(log []byte, category, records string) string {
	if !bytes.Contains(log, []byte("All the insert tasks finished")) {
		return "Synchronous insert completion is unproven"
	}
	if category != "vertex" && category != "edge" {
		return "Ambiguous Loader category"
	}
	// Keep bounded state even when the log repeats counters at every progress update.
	present, conflict := map[counterKey]bool{}, map[counterKey]bool{}
	for len(log) > 0 {
		match := loaderCounter.FindSubmatchIndex(log)
		if match == nil {
			break
		}
		k := counterKey{string(log[match[2]:match[3]]), string(log[match[4]:match[5]]), string(log[match[6]:match[7]])}
		present[k] = true
		want := "0"
		if k.kind == category && k.result == "success" {
			want = records
		}
		digits := bytes.TrimLeft(log[match[8]:match[9]], "0")
		if !bytes.Equal(digits, bytes.TrimLeft([]byte(want), "0")) {
			conflict[k] = true
		}
		log = log[match[1]:]
	}
	for _, kind := range []string{"vertex", "edge"} {
		for _, phase := range []string{"parse", "insert"} {
			for _, result := range []string{"success", "failure"} {
				k := counterKey{kind, phase, result}
				if !present[k] || conflict[k] {
					return fmt.Sprintf("Loader %s/%s/%s count differs", kind, phase, result)
				}
			}
		}
	}
	return ""
}
