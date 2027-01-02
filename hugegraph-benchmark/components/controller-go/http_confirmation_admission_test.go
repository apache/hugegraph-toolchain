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
	"testing"
)

func TestConfirmationAdmissionHonorsFrozenRatesAndEightArmBudget(t *testing.T) {
	var in confirmationSelectionInput
	raw := `{"plan":{"policy":{"http":{"maxRequestsPerPhase":3},"confirmation":{"warmupMs":100,"durationMs":1000},"pointBudgets":{"settleMs":100},"analysis":{"maxMilliseconds":500}}},"request":{"schemaVersion":2,"budgetMode":"total","budgets":{"point":{"settleMs":100,"stopMs":200,"sealAndAnalyzeMs":500,"maxTotalMilliseconds":200000,"maxTotalEvidenceBytes":2000},"controller":{"perPointMilliseconds":370700,"totalMilliseconds":4000},"study":{"maxTotalMilliseconds":169600,"maxPlanBytes":4096,"maxEvidenceBytes":67114960}}}}`
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	conditions := []confirmationCondition{{Rate: 2.5}}
	if err := in.admit(conditions); err != nil {
		t.Fatal(err)
	}
	rejected := func(code string) {
		t.Helper()
		err := in.admit(conditions)
		var f *workflowFault
		if !errors.As(err, &f) || f.Code != "HTTP_CONFIRMATION_"+code {
			t.Fatalf("wanted %s, got %v", code, err)
		}
	}
	in.Request.Budgets.Study.MaxTotalMilliseconds--
	rejected("STUDY_TIME_BUDGET")
	in.Request.Budgets.Study.MaxTotalMilliseconds++
	in.Request.Budgets.Study.MaxEvidenceBytes--
	rejected("STUDY_EVIDENCE_BUDGET")
	in.Request.Budgets.Study.MaxEvidenceBytes++
	in.Plan.Policy.HTTP.MaxRequestsPerPhase = 2
	rejected("REQUEST_BUDGET")
	in.Plan.Policy.HTTP.MaxRequestsPerPhase = 3
	in.Request.BudgetMode = "stage-sum"
	rejected("STUDY_TIME_BUDGET")
	in.Request.Budgets.Study.MaxTotalMilliseconds = 574700
	if err := in.admit(conditions); err != nil {
		t.Fatal(err)
	}
	in.Request.Budgets.Controller.PerPointMilliseconds--
	rejected("CONTROLLER_BUDGET")
	in.Request.Budgets.Point.SettleMs--
	rejected("CONDITION_DRIFT")
}
