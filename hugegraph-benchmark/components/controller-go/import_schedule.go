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
	"fmt"
	"io"
)

// All writes are sequential. A stopped prefix may extend past the requested
// threshold; keep it and perform only the remaining verified work.
func runImportSchedule(input io.Reader, output io.Writer) error {
	return exchangeImport(json.NewDecoder(input), json.NewEncoder(output))
}

func exchangeImport(in *json.Decoder, out *json.Encoder) error {
	var message struct {
		importSchedule
		GraphWrites *graphWritePlan `json:"graphWrites"`
	}
	if err := readWorkflowFrame(in, &message); err != nil {
		return err
	}
	if message.GraphWrites != nil {
		return exchangeGraphWrites(*message.GraphWrites, in, out)
	}
	plan := message.importSchedule
	next := func(action string, index int) error {
		if err := out.Encode(struct {
			Action string `json:"action"`
			Index  int    `json:"index"`
		}{action, index}); err != nil {
			return err
		}
		var ack struct{}
		return readWorkflowFrame(in, &ack)
	}
	if err := plan.run(next); err != nil {
		return err
	}
	return out.Encode(map[string]string{"action": "done"})
}

type importSchedule struct {
	Jobs, Prefix, FirstEdge, StopAt    int
	VertexAdmission, FinalVerification string
}

func (plan importSchedule) run(next func(string, int) error) error {
	if plan.Prefix < 0 || plan.Prefix > plan.Jobs || plan.FirstEdge < 1 || plan.FirstEdge >= plan.Jobs ||
		plan.StopAt < plan.FirstEdge || plan.StopAt > plan.Jobs ||
		(plan.VertexAdmission != "content" && plan.VertexAdmission != "acknowledged-writes") ||
		(plan.FinalVerification != "write-acknowledgements" && plan.FinalVerification != "full-content") {
		return fmt.Errorf("invalid import schedule")
	}
	for i := plan.Prefix; i < plan.FirstEdge; i++ {
		if err := next("load", i); err != nil {
			return err
		}
	}
	vertex := "verify-vertices"
	if plan.VertexAdmission == "acknowledged-writes" {
		vertex = "defer-vertices"
	}
	if err := next(vertex, -1); err != nil {
		return err
	}
	for i := max(plan.Prefix, plan.FirstEdge); i < plan.StopAt; i++ {
		if err := next("load", i); err != nil {
			return err
		}
	}
	if err := next(plan.FinalVerification, -1); err != nil {
		return err
	}
	return nil
}
