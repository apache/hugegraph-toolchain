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
	"context"
	"encoding/json"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

func clockEvidenceCommand(a componentAction, dist string, pretty bool) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := a.optionValues()
	request := map[string]any{"directory": a.Args[0]}
	if a.Path == "http engine process-verify" {
		request["association"] = map[string]any{"clockProof": opts["clockProof"], "runFile": opts["run"], "requestFile": opts["request"], "markerDirectory": opts["markers"]}
	}
	if err := clockEvidenceFiles(ctx, dist, request); err != nil {
		return commandOutcome(err)
	}
	if _, native := stockControllerRuntime(); native {
		data, err := clockVerification(ctx, dist, request)
		if err != nil {
			return commandOutcome(err)
		}
		return output(strings.ReplaceAll(a.Path, " ", "."), data, pretty)
	}
	body, err := jsJSON(request)
	if err != nil {
		return commandOutcome(err)
	}
	var result json.RawMessage
	err = nodeValue(ctx, "clock evidence", []string{filepath.Join(dist, "http-clock-reader.js"), "--read"}, bytes.NewReader(body), &result)
	if err != nil {
		return commandOutcome(err)
	}
	return output(strings.ReplaceAll(a.Path, " ", "."), result, pretty)
}
