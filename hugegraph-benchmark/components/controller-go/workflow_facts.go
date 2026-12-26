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
)

type workflowSourceFault struct {
	workflowFault
	RunCode, Text string
}

func (e *workflowSourceFault) Unwrap() error { return &e.workflowFault }

type workflowFactReply struct {
	Value         json.RawMessage
	Fault         *workflowSourceFault
	ChildReleased bool
}

// Return source diagnostics to their originating SDK without losing the
// original exception type. A missing acknowledgement cannot complete a step.
func exchangeWorkflowFact(send, read func(any) error, step, dest any) (*workflowFactReply, error) {
	if err := send(step); err != nil {
		return nil, err
	}
	var r workflowFactReply
	if err := read(&r); err != nil {
		return nil, err
	}
	if r.Fault != nil {
		return &r, r.Fault
	}
	if len(r.Value) == 0 {
		return &r, errors.New("Missing workflow fact")
	}
	return &r, json.Unmarshal(r.Value, dest)
}

func writeSDKResult(out *json.Encoder, result json.RawMessage, err error) int {
	if err != nil {
		f := commandFault(err)
		var source *workflowSourceFault
		failure := map[string]any{"code": f.Code, "message": f.Message, "exitCode": f.ExitCode, "retryable": f.Retryable, "source": errors.As(err, &source)}
		if len(f.Details) > 0 {
			failure["details"] = f.Details
		}
		if out.Encode(map[string]any{"$failure": failure}) != nil {
			return 1
		}
		return 0
	}
	if out.Encode(map[string]any{"$result": result}) != nil {
		return 1
	}
	return 0
}
