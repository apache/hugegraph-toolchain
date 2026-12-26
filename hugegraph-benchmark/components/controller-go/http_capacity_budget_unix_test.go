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

//go:build unix

package main

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestCapacityBudgetReservesEveryPoint(t *testing.T) {
	var p capacityPolicy
	err := json.Unmarshal([]byte(`{"schemaVersion":2,"budgetMode":"total","pointBudgets":{"maxTotalMilliseconds":250000,"maxTotalEvidenceBytes":2000},"controllerBudgets":{"perPointMilliseconds":5000,"totalMilliseconds":4000},"studyBudgets":{"maxTotalMilliseconds":160600,"maxPlanBytes":8000,"maxEvidenceBytes":67121264},"continuation":{"maxVerificationBytes":200}}`), &p)
	if err != nil {
		t.Fatal(err)
	}
	receipt := json.RawMessage(`{"expectedArms":1,"estimate":{"safetyUpperBoundMilliseconds":4700,"fixedBaselineMilliseconds":{"total":250,"settleTotal":50,"includingSettleTotal":300}}}`)
	points := []json.RawMessage{receipt, receipt}
	totals, err := p.budget(points)
	if err != nil {
		t.Fatal(err)
	}
	if totals.Fixed != (capacityFixedWork{500, 100, 600}) || totals.Minimum != 160600 || totals.Arms != 2 || totals.Safety != 514000 || totals.Required != 9400 || totals.Evidence != 67121264 {
		t.Fatalf("unexpected reservations: %+v", totals)
	}
	rejected := func(code string) {
		t.Helper()
		_, err := p.budget(points)
		var f *workflowFault
		if !errors.As(err, &f) || f.Code != "HTTP_CAPACITY_"+code {
			t.Fatalf("wanted %s: %v", code, err)
		}
	}
	p.StudyBudgets.MaxEvidenceBytes--
	rejected("STUDY_EVIDENCE_BUDGET")
	p.BudgetMode = "stage-sum"
	rejected("STUDY_TIME_BUDGET")
	p.Version = 1
	p.BudgetMode = ""
	p.StudyBudgets.MaxTotalMilliseconds = totals.Safety
	p.Continuation = nil
	legacy, err := p.budget(points)
	if err != nil || legacy.Minimum != totals.Safety || legacy.Evidence != totals.Evidence-400 {
		t.Fatalf("legacy totals: %+v, %v", legacy, err)
	}
}
