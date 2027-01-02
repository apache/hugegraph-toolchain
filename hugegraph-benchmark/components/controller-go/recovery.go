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
	"fmt"
	"io"
	"path/filepath"
)

// Evidence producers admit only observations bound to the saved request, epoch
// and shard. An absent observation is distinct from a verified "unknown" one.
type recoveryInput struct {
	RequestDigest  string
	Stage          string
	Completed      bool
	Disposition    *string
	VerifiedOutput bool
}

func recoveryAction(input recoveryInput) (action, reason string, err error) {
	switch input.Stage {
	case "load":
		if input.Disposition == nil {
			return "reconcile", "No verified whole-shard observation; do not replay database writes", nil
		}
		disposition := *input.Disposition
		if input.Completed && (disposition == "partial" || disposition == "absent") {
			return "restore-and-reload", "Completed receipt conflicts with current shard observation; restore a clean epoch", nil
		}
		switch disposition {
		case "committed":
			return "skip", "Whole-shard observation accepted for this target epoch", nil
		case "absent":
			return "retry-new-attempt", "Writer quiesced and whole shard confirmed absent", nil
		case "partial":
			return "restore-and-reload", "Partial application requires a clean target epoch before reload", nil
		case "unknown":
			return "reconcile", "The observation still cannot establish the outcome", nil
		}
	case "convert":
		if input.Completed && input.VerifiedOutput {
			return "reuse-shard", "Immutable output bytes and request identity verified", nil
		}
		return "retry-new-attempt", "Unsealed conversion output cannot be reused; use a new attempt directory", nil
	case "restore", "validate", "measure":
		return "restore-new-attempt", "Driver/restore attempts are never resumed by appending partial measurements", nil
	}
	return "", "", fmt.Errorf("invalid recovery input")
}

type recoveryResult struct {
	RequestDigest        string `json:"requestDigest"`
	Action               string `json:"action"`
	Reason               string `json:"reason"`
	Executed             bool   `json:"executed"`
	LiveDatabaseVerified bool   `json:"liveDatabaseVerified"`
	EvidenceTrust        string `json:"evidenceTrust"`
}

func decideRecovery(input recoveryInput) (recoveryResult, error) {
	action, reason, err := recoveryAction(input)
	return recoveryResult{RequestDigest: input.RequestDigest, Action: action, Reason: reason,
		EvidenceTrust: "local integrity checked; producer observations require trusted provenance"}, err
}

func recoverSF100(r io.Reader, w io.Writer) error {
	var input recoveryInput
	if err := json.NewDecoder(r).Decode(&input); err != nil {
		return err
	}
	result, err := decideRecovery(input)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(result)
}

func recoveryCommand(a componentAction, dist string, pretty bool) int {
	opts := a.optionValues()
	opts["request"] = a.Args[0]
	data, err := json.Marshal(opts)
	if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	args := []string{filepath.Join(dist, "sf100-protocol.js"), "--recovery-input"}
	var input recoveryInput
	if code := nodeAction(context.Background(), "Recovery", args, bytes.NewReader(data), &input); code != 0 {
		return code
	}
	result, err := decideRecovery(input)
	if err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	return output("benchmark.recover", result, pretty)
}
