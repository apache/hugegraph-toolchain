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

import "encoding/json"

type capacityFixedWork struct {
	Total      int64 `json:"total"`
	Settle     int64 `json:"settleTotal"`
	WithSettle int64 `json:"includingSettleTotal"`
}
type capacityStudyBudget struct {
	Arms       int               `json:"arms"`
	Fixed      capacityFixedWork `json:"fixedBaselineMilliseconds"`
	Required   int64             `json:"requiredComparisons"`
	Declared   int64             `json:"declaredComparisons"`
	Controller int64             `json:"controller"`
	Safety     int64             `json:"safety"`
	Minimum    int64             `json:"minimumBudgetMilliseconds"`
	Evidence   int64             `json:"evidence"`
}

// Admission uses the frozen child receipts, including all points reserved by
// continuation. Apply it at the same publication boundary as the v1 scheduler.
func (p *capacityPolicy) budget(points []json.RawMessage) (capacityStudyBudget, error) {
	var total capacityStudyBudget
	if len(points) == 0 {
		return total, errProtocolCompatibility
	}
	// The v1 arithmetic is IEEE-754. Defer nonstandard receipts that would
	// take an aggregate outside the exact-integer range.
	limit := int64(maxJSSafeInteger-160000) / int64(len(points))
	inRange := func(n *int64) bool { return n != nil && *n >= 0 && *n <= limit }
	for _, raw := range points {
		var point struct {
			ExpectedArms int
			Estimate     struct {
				SafetyUpperBoundMilliseconds *int64
				FixedBaselineMilliseconds    map[string]*int64
			}
		}
		if err := json.Unmarshal(raw, &point); err != nil {
			return total, errProtocolCompatibility
		}
		fixed := point.Estimate.FixedBaselineMilliseconds
		baseline, settle, withSettle := fixed["total"], fixed["settleTotal"], fixed["includingSettleTotal"]
		if !inRange(baseline) || !inRange(settle) || !inRange(withSettle) || !inRange(point.Estimate.SafetyUpperBoundMilliseconds) || point.ExpectedArms < 1 || point.ExpectedArms > 40 {
			return total, errProtocolCompatibility
		}
		total.Arms += point.ExpectedArms
		total.Fixed.Total += *baseline
		total.Fixed.Settle += *settle
		total.Fixed.WithSettle += *withSettle
		total.Required += *point.Estimate.SafetyUpperBoundMilliseconds
	}
	count := int64(len(points))
	total.Declared = count * p.PointBudgets.MaxTotalMilliseconds
	total.Controller = count*int64(p.ControllerBudgets.PerPointMilliseconds) + int64(p.ControllerBudgets.TotalMilliseconds)
	total.Safety = total.Declared + total.Controller
	total.Minimum = total.Safety
	if p.Version == 2 && p.BudgetMode == "total" {
		const cleanupMs, validationMs = 100000, 60000
		total.Minimum = total.Fixed.WithSettle + cleanupMs + validationMs
	}
	if total.Minimum > p.StudyBudgets.MaxTotalMilliseconds {
		d := orderedObjectJSON(map[string]any{"requiredStudyMilliseconds": total.Minimum, "declaredStudyMilliseconds": p.StudyBudgets.MaxTotalMilliseconds, "points": count, "changedParameters": []any{}, "normalEtaMilliseconds": nil}, "requiredStudyMilliseconds declaredStudyMilliseconds points changedParameters normalEtaMilliseconds")
		return total, capacityFault("STUDY_TIME_BUDGET", "The declared workload and required reserves exceed the selected study deadline", d)
	}
	total.Evidence = count*p.PointBudgets.MaxTotalEvidenceBytes + p.StudyBudgets.MaxPlanBytes + temporaryCapacityPointBytes
	if p.Continuation != nil {
		total.Evidence += count * p.Continuation.MaxVerificationBytes
	}
	if total.Evidence > p.StudyBudgets.MaxEvidenceBytes {
		d := orderedObjectJSON(map[string]any{"requiredEvidenceBytes": total.Evidence, "declaredEvidenceBytes": p.StudyBudgets.MaxEvidenceBytes, "points": count}, "requiredEvidenceBytes declaredEvidenceBytes points")
		return total, capacityFault("STUDY_EVIDENCE_BUDGET", "All point evidence caps plus the plan reserve exceed the study byte cap", d)
	}
	return total, nil
}
