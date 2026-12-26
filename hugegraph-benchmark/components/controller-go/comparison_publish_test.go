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
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestDisconnectBeforeComparisonPublication(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "report")
	requests, requestWriter := io.Pipe()
	replies, replyWriter := io.Pipe()
	completed := make(chan error, 1)
	go func() { completed <- comparisonPublication(requests, replyWriter); replyWriter.Close() }()
	defer requests.Close()
	defer replies.Close()
	defer requestWriter.Close()
	request := map[string]any{"directory": dir, "view": json.RawMessage(`{"title":"fixture","baseline":"base","groups":[],"cells":[],"inputs":[],"reporter":{"version":"1","buildId":"test","state":"test"}} `)}
	if err := json.NewEncoder(requestWriter).Encode(request); err != nil {
		t.Fatal(err)
	}
	var ready struct{ Action string }
	if err := json.NewDecoder(replies).Decode(&ready); err != nil || ready.Action != "publish" {
		t.Fatalf("publication request: %v %s", err, ready.Action)
	}
	requestWriter.Close()
	if err := <-completed; !errors.Is(err, io.EOF) {
		t.Fatalf("expected disconnect, got %v", err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("unexpected output after disconnect: %v", err)
	}
}
