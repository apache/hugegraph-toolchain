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
	"math"
)

func normalizedGateArm(row evidenceObject, variant, conditions any, values json.RawMessage) json.RawMessage {
	return evRecord("runId evidenceSha256 variantDigest conditionsDigest status values", row["runId"], row["rawManifestSha256"], variant, conditions, "ok", values)
}
func (p *gatePlan) knownReport() (json.RawMessage, error) {
	raw, err := p.knownContract()
	if err != nil {
		return nil, err
	}
	policy := evDecode(raw)
	arms, issues, err := p.knownArms()
	if err != nil {
		return nil, err
	}
	rows := map[string]evidenceObject{}
	valid := 0
	for _, arm := range arms {
		row := evDecode(arm)
		rows[asText(row["blockId"])+asText(row["arm"])] = row
		if row["valid"] == true {
			valid++
		}
	}
	orders := pairedOrders(knownBlocks, asText(policy["orderSeed"]))
	pairs, negative := []json.RawMessage{}, []json.RawMessage{}
	for _, block := range knownBlocks {
		a, b := rows[block+"A"], rows[block+"B"]
		var delta, within any
		if a["valid"] == true && b["valid"] == true {
			normalize := func(row evidenceObject, variant string) json.RawMessage {
				values := evRecord("end-to-end-p99", evRecord("value observations", row["endToEndP99"], row["observations"]))
				return normalizedGateArm(row, policy[variant+"Digest"], evAt(policy, "contexts."+block), values)
			}
			pairs = append(pairs, evRecord("id observedOrder baseline candidate", block, orders[block], normalize(a, "baseline"), normalize(b, "candidate")))
			difference := evNumber(b, "diagnostics.goodput") - evNumber(a, "diagnostics.goodput")
			delta, within = difference, math.Abs(difference) <= 1
		}
		negative = append(negative, evRecord("id difference withinDeclaredDiagnosticBudget", block, delta, within))
	}
	input := evRecord("schemaVersion kind policy blocks", 1, "normalized-paired-observations", raw, pairs)
	analysis, err := analyzePaired(p.ctx, input)
	if err != nil {
		return nil, err
	}
	cell := analysis.Cells[0]
	ok := valid == 16 && len(issues) == 0 && len(pairs) == 8
	relation, status, detection := "not-assessed", "unknown", "inconclusive"
	var intervals any
	if ok && len(cell.Issues) == 0 && len(cell.Warnings) == 0 && cell.Bootstrap != nil {
		intervals = cell.Bootstrap
		relation = cell.Relation
		switch relation {
		case "above-both-budgets":
			status, detection = "passed", "detected"
		case "below-both-budgets", "within-at-least-one-budget":
			status, detection = "failed", "not-detected"
		}
	}
	metric, _ := evView(raw).list("metrics")
	files, err := p.readerFiles("known-regression-evidence.mjs", "known002-contract.mjs", "analyzer.mjs", "paired-evidence.mjs", "../paired/core.mjs")
	if err != nil {
		return nil, err
	}
	provenance := evRecord("sourceSelectionMembersBound fullSourceBytesReverified installedDependenciesAttested readerFiles", 529, false, false, files)
	verification := evRecord("valid issues inputClosureStable", ok, issues, true)
	detect := evRecord("status metric budgetRelation intervals", detection, metric[0], relation, intervals)
	control := evRecord("metric absoluteRunDifferenceBudget scope pairs", "correctCompletedInWindowPerSecond", 1, "descriptive low-rate count control, not an inference gate or throughput-capacity result", negative)
	return evRecord("schemaVersion kind gateId status operationVersion scope plannedArms plannedPairs verifiedArms verification detection arms analysis negativeControl references provenance limits inferenceAccepted performanceAccepted",
		1, p.kind(), p.gate, status, p.operation, "forward-arithmetic-sleep10-end-to-end-p99-positive-control", 16, 8, valid, verification, detect, arms, analysis, control, p.gateReferences(), provenance, knownLimits, false, false), nil
}

var knownLimits = []string{"Only the preregistered forward arithmetic sleep10 control; not the standard eleven cases, a throughput capacity result, or 1ms sensitivity.",
	"JVM observation and sustained resource collector are off; fine host/JVM/GC/JIT attribution is unavailable and is not a prerequisite for this scoped control.",
	"The fixed 529-member source selection is digest-bound; its full physical source/dependency tree and runtime provenance are not independently reread or attested.",
	"Original command and environment records are offline producer evidence, not an external execution attestation or current container-absence observation.",
	"Pre/run/post command order and endpoint JVM/container identities are checked; raw measurement timestamps are not independently mapped into the host command clock domain.",
}
