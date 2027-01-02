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
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestBoundedAdapter(t *testing.T) {
	// Re-enter only this test to exercise a real child writing one stream,
	// then waiting indefinitely. Overflow must terminate it before the timeout.
	if n := len(os.Args); n >= 3 && os.Args[n-2] == "--adapter-stream" {
		f := os.Stdout
		if os.Args[n-1] == "stderr" {
			f = os.Stderr
		}
		fmt.Fprint(f, strings.Repeat("x", 4097))
		time.Sleep(time.Minute)
		return
	}
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a, b, err := adapterOutput(ctx, os.Args[0], []string{"-test.run=^TestBoundedAdapter$", "--", "--adapter-stream", stream}, 4096, os.Kill)
			if ctx.Err() != nil || err == nil || err.Error() != stream+" maxBuffer length exceeded" {
				t.Fatalf("component limit: %v, %v", ctx.Err(), err)
			}
			if stream == "stderr" {
				a, b = b, a
			}
			if len(a) != 4096 || len(b) != 0 {
				t.Fatalf("captured %d / %d bytes", len(a), len(b))
			}
		})
	}
}
