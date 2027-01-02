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

import "strconv"

type loaderReceiptIntent struct {
	RequestID         string `json:"requestId"`
	AttemptID         string `json:"attemptId"`
	RequestDigest     string `json:"requestDigest"`
	OutputBudgetBytes string `json:"outputBudgetBytes"`
}

func (i loaderReceiptIntent) valid() bool {
	return taskName.MatchString(i.RequestID) && taskName.MatchString(i.AttemptID) && digestPattern.MatchString(i.RequestDigest) && protocolBudget.MatchString(i.OutputBudgetBytes)
}
func loaderLogArtifact(name, sha string, bytes int64) namedProtocolArtifact {
	return namedProtocolArtifact{protocolArtifact: protocolArtifact{Path: name + ".log", SHA256: sha, Bytes: strconv.FormatInt(bytes, 10)}, Name: name}
}

// Even a successful Loader exit leaves the database outcome unknown. The
// checkpoint reader verifies the recorded bytes independently before sealing.
func (i loaderReceiptIntent) receipt(reason string, executed bool, logs []namedProtocolArtifact) (*wireReceipt, error) {
	r := &wireReceipt{Version: 1, Kind: "sf100-receipt", RequestID: i.RequestID, AttemptID: i.AttemptID, RequestDigest: i.RequestDigest,
		Status: "failed", Effect: "none", Artifacts: logs, Error: &wireReceiptError{Code: reason, Message: "Loader process ended; database state must be reconciled before reuse or retry"}}
	if executed {
		r.Effect = "unknown"
	}
	if reason == "CANCELLED" {
		r.Status = "cancelled"
	}
	e := protocolExchange{Request: wireRequest{Stage: "load", RequestID: i.RequestID, AttemptID: i.AttemptID, Budget: i.OutputBudgetBytes}, Digest: i.RequestDigest, Receipt: r}
	return r, e.validateReceipt()
}
