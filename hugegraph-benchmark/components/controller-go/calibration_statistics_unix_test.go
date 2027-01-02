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
	"math"
	"testing"
)

func TestTrialRateEnvelope(t *testing.T) {
	if binomialInterval(1, 0, .95) != nil {
		t.Fatal("empty cohort acquired a confidence interval")
	}
	for _, row := range []struct {
		x, n      int
		low, high float64
	}{
		{0, 10, 0, 1 - math.Pow(.025, .1)}, {10, 10, math.Pow(.025, .1), 1}, {5, 10, .18708602844739852, .8129139715526015},
	} {
		r := binomialInterval(row.x, row.n, .95)
		if r == nil || math.Abs(r.Low-row.low) > 1e-13 || math.Abs(r.High-row.high) > 1e-13 {
			t.Fatal(row, r)
		}
	}
	policy := evidenceObject{"confidence": .95, "maximumFamilyFalsePositiveRate": .05, "minimumExperiments": 2.0}
	partial := assessCohort([]*aaAssessment{{eligible: true}, {eligible: true, change: true}, {}}, policy)
	if partial.rate != "insufficient-evidence" || partial.valid != 2 || partial.changes != 1 || partial.trials != 3 {
		t.Fatal(partial)
	}
	bounds := evDecode(partial.envelope)
	if evidenceNumber(bounds, "low") >= partial.interval.Low || evidenceNumber(bounds, "high") <= partial.interval.High {
		t.Fatal("missing trials were treated as negative outcomes")
	}
}

func TestAssessmentDemandsQualifiedIntervals(t *testing.T) {
	v := evRecord("valid statisticsEligible", true, true)
	c := evidenceObject{"issues": []string{}, "warnings": []string{}, "metric": evidenceObject{"id": "cost", "absoluteBudget": 2, "relativeBudget": 0.1}, "bootstrapIntervals": evidenceObject{"absolute": pairInterval{3, 4}, "relative": pairInterval{.2, .4}}, "budgetRelation": "above-both-budgets"}
	assess := func() *aaAssessment { return assessAA(v, evRecord("cells", []any{c}), nil) }
	if result := assess(); !result.eligible || !result.change {
		t.Fatal(result)
	}
	c["budgetRelation"] = "within-at-least-one-budget"
	if result := assess(); result.eligible || result.state != "unknown" {
		t.Fatal(result)
	}
	c["budgetRelation"] = "above-both-budgets"
	c["warnings"] = []string{"degenerate"}
	if result := assess(); result.eligible || result.state != "unknown" {
		t.Fatal(result)
	}
}
