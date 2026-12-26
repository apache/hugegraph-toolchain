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
	"math/big"
)

func (p *gatePlan) observerArms() ([]json.RawMessage, []string, error) {
	g := p.checks()
	p.begin(g, "observer-cost-dispatch.json")
	if g.err == nil {
		g.need(gateAbsolute(p.dispatch["executionRoot"]), "DISPATCH")
		elapsed := new(big.Int).Sub(p.commands[len(p.commands)-1].end, g.ns(p.dispatch["startedMonotonicNs"]))
		g.need(elapsed.Cmp(big.NewInt(30000000*1000000)) <= 0, "DISPATCH_TIME")
	}
	rows := make([]*graphState, len(p.arms))
	steps := make([]*gateLifecycle, len(p.arms))
	complete := g.err == nil
	for i, item := range p.arms {
		if err := p.ctx.Err(); err != nil {
			return nil, nil, err
		}
		arm := asObject(item)
		issue := "OBSERVER_ARM_UNVERIFIED"
		if g.err == nil {
			row, action, err := p.observerArm(arm)
			if err == nil {
				rows[i], steps[i] = row, action
				continue
			}
			complete = false
			issue = gateIssue(err)
		}
		rows[i] = gateArmIdentity(arm, issue)
	}
	if complete {
		g.check(p.observerClosure(steps, rows))
	}
	issues := []string{}
	if g.err == nil {
		seen := map[string]bool{}
		end := new(big.Int)
		for i, row := range rows {
			step := steps[i]
			if step == nil {
				continue
			}
			id := evDecode(row.get("javaIdentity"))
			problems := []string{}
			for _, key := range []string{"raw:" + reportInputString(row.get("rawManifestSha256")), "cid:" + step.target, "cid:" + step.driver, "java:" + asText(id["bootId"]) + ":" + evString(id["pid"]) + ":" + asText(id["startTimeTicks"])} {
				if seen[key] {
					problems = append(problems, "OBSERVER_IDENTITY_REUSED")
				}
				seen[key] = true
			}
			if g.ns(step.start).Cmp(end) < 0 {
				problems = append(problems, "OBSERVER_OVERLAPPING_ARMS")
			}
			end = g.ns(step.end)
			if len(problems) > 0 {
				row.set("valid", false)
				row.set("issues", problems)
			}
		}
	}
	if g.err != nil {
		issues = append(issues, gateIssue(g.err))
	}
	output := make([]json.RawMessage, len(rows))
	for i, row := range rows {
		output[i] = row.wire()
	}
	return output, issues, nil
}

func (p *gatePlan) observerReport() (json.RawMessage, error) {
	policies, err := p.observerContract()
	if err != nil {
		return nil, err
	}
	arms, issues, err := p.observerArms()
	if err != nil {
		return nil, err
	}
	valid := len(issues) == 0 && len(arms) == 16
	index := map[string]evidenceObject{}
	for _, wire := range arms {
		arm := evDecode(wire)
		if arm["valid"] != true {
			valid = false
			continue
		}
		index[asText(arm["group"])+asText(arm["blockId"])+asText(arm["arm"])] = arm
	}
	groups := []json.RawMessage{}
	measured := valid
	for _, group := range observerGroups {
		policy := evDecode(policies[group])
		orders := pairedOrders(observerPairs, asText(policy["orderSeed"]))
		pairs := []json.RawMessage{}
		for _, id := range observerPairs {
			a, b := index[group+id+"A"], index[group+id+"B"]
			if a == nil || b == nil {
				continue
			}
			normalize := func(row evidenceObject, variant string) json.RawMessage {
				values, _ := jsJSON(row["values"])
				return normalizedGateArm(row, policy[variant+"Digest"], evAt(policy, "contexts."+id), values)
			}
			pairs = append(pairs, evRecord("id observedOrder baseline candidate", id, orders[id], normalize(a, "baseline"), normalize(b, "candidate")))
		}
		analysis, err := analyzePaired(p.ctx, evRecord("schemaVersion kind policy blocks", 1, "normalized-paired-observations", policies[group], pairs))
		if err != nil {
			return nil, err
		}
		usable := len(analysis.Cells) == 6
		for _, cell := range analysis.Cells {
			usable = usable && cell.Observed == 4 && len(cell.Issues) == 0 && len(cell.Warnings) == 0 && cell.Bootstrap != nil
		}
		groups = append(groups, evRecord("id plannedPairs plannedMetrics analysis usable effectInterpretation", group, 4, 6, analysis, usable, "above/below/cross/within budgets are measured conditional effects; a nonzero cost is not an engineering rejection"))
		measured = measured && usable
	}
	status := "unknown"
	if measured {
		status = "passed"
	}
	other := []json.RawMessage{}
	for _, name := range observerOther {
		other = append(other, evRecord("id status", name, "unknown"))
	}
	sources, err := p.readerFiles("observer-cost-evidence.mjs", "observer003-contract.mjs", "analyzer.mjs", "paired-evidence.mjs", "resource-evidence.mjs", "jvm-evidence.mjs", "../paired/core.mjs")
	if err != nil {
		return nil, err
	}
	provenance := evRecord("sourceSelectionMembersBound fullSourceBytesReverified readerFiles", 529, false, sources)
	check := evRecord("valid issues inputClosureStable", valid, issues, true)
	trace := evRecord("enabled counterfactualWholeSystemCost", true, "unknown")
	return evRecord("schemaVersion kind gateId evidenceVerified scopedCostMeasured status groups verification scope plannedArms plannedCaseRuns arms unmeasuredCases fullElevenStatus conditionalCostsAdditive validatorTrace limitations references provenance inferenceAccepted performanceAccepted", 1, p.kind(), "observer-and-validator-cost", valid, measured, status, groups, check, observerScope(), 16, 48, arms, other, "unknown", false, trace, observerLimits, p.gateReferences(), provenance, false, false), nil
}

var observerLimits = []string{"Only the three declared cases/open10/forward/source/resource stratum; other eight cases remain unknown.",
	"Two conditional effects cannot be added. A measured nonzero cost is disclosed, not automatically rejected.",
	"Correctness and trace stay on; their counterfactual whole-system cost is unknown. Unit self-times do not establish throughput without them.",
	"Raw phase-to-host/JVM clock, GC/JIT causal attribution, general capacity and empirical bootstrap coverage are unqualified.",
	"Source inventory and measured components are digest-bound; full physical source/dependency/runtime provenance is not independently reread or attested.",
	"Declared predecessor unit inactivity is observed; prior task success and whole-host exclusivity are not inferred from unit absence.",
}
