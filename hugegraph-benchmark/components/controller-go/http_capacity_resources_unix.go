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

// These are admission bounds. Reading an adequate budget never certifies the
// available host, runtime inventory, observed windows or actual throughput.
func capacityResources(target, runtime, policy, binding json.RawMessage, points []json.RawMessage) (json.RawMessage, error) {
	var maxArms, workflow int64
	for _, data := range points {
		var point struct{ ExpectedArms, WorkflowMaxMilliseconds int64 }
		if json.Unmarshal(data, &point) != nil || point.ExpectedArms < 1 || point.ExpectedArms > 40 {
			return nil, capacityFault("RESOURCE_POINTS", "Resource validation requires explicit nonempty physical arm counts", nil)
		}
		maxArms = max(maxArms, point.ExpectedArms)
		workflow = max(workflow, point.WorkflowMaxMilliseconds)
	}
	if len(points) == 0 {
		return nil, capacityFault("RESOURCE_POINTS", "Resource validation requires explicit nonempty physical arm counts", nil)
	}
	var rt, host, bind viewObject
	if json.Unmarshal(target, &host) != nil || json.Unmarshal(runtime, &rt) != nil || json.Unmarshal(binding, &bind) != nil {
		return nil, errProtocolCompatibility
	}
	var runtimeBounds struct {
		SourceRoot *string
		Driver     struct{ WallSeconds, MaxLogBytes int64 }
		Collector  struct{ DurationMs, IntervalMs, MaxSamples, MaxOutputBytes int64 }
		Supervisor struct{ MaxCommandBytes int64 }
	}
	var limits struct {
		HTTP         struct{ MaxTraceBytes int64 }
		PointBudgets struct{ StartMs, ModeProbeMs, SettleMs, SealAndAnalyzeMs, MaxEvidenceBytesPerArm int64 }
		Analysis     struct{ MaxMilliseconds int64 }
		Continuation *struct{ MaxVerificationMilliseconds, MaxVerificationBytes int64 }
	}
	var machine struct {
		Budget         struct{ WallSeconds, MaxLogBytes int64 }
		JVMObservation *struct {
			MaxRawBytes int64
			Parser      struct{ MaxOutputBytes, TimeoutMs int64 }
		}
	}
	if json.Unmarshal(runtime, &runtimeBounds) != nil || json.Unmarshal(policy, &limits) != nil || json.Unmarshal(target, &machine) != nil ||
		runtimeBounds.SourceRoot == nil {
		return nil, errProtocolCompatibility
	}
	collector, driver, supervisor := runtimeBounds.Collector, runtimeBounds.Driver, runtimeBounds.Supervisor
	for _, v := range []int64{collector.DurationMs, collector.IntervalMs, collector.MaxSamples, collector.MaxOutputBytes, driver.WallSeconds, driver.MaxLogBytes, supervisor.MaxCommandBytes} {
		if v <= 0 || v > int64(maxJSSafeInteger)/1024 {
			return nil, errProtocolCompatibility
		}
	}
	point := limits.PointBudgets
	collectorMin := workflow + 3*collector.IntervalMs
	driverMin := collector.DurationMs + 30000
	targetMin := point.StartMs + 2*point.ModeProbeMs + point.SettleMs + collector.DurationMs + 30000
	var jvmBytes, parseMs int64
	observation := machine.JVMObservation
	if observation != nil {
		jvmBytes = observation.MaxRawBytes + observation.Parser.MaxOutputBytes + 2<<20
		parseMs = observation.Parser.TimeoutMs + 5000
	}
	if cont := limits.Continuation; cont != nil {
		required := 60000 + max(int64(60000), point.SealAndAnalyzeMs, limits.Analysis.MaxMilliseconds+60000+4*parseMs)
		if cont.MaxVerificationMilliseconds < required || cont.MaxVerificationBytes < jvmBytes+2<<20 {
			details := orderedObjectJSON(evidenceObject{"requiredVerificationMilliseconds": required, "requiredVerificationBytes": jvmBytes + 2<<20}, "requiredVerificationMilliseconds requiredVerificationBytes")
			return nil, capacityFault("CONTINUATION_BUDGET", "Continuation must cover complete parent/point revalidation and temporary JVM/output evidence", details)
		}
	}
	known := limits.HTTP.MaxTraceBytes + collector.MaxOutputBytes + 8<<20 + jvmBytes + 4*driver.MaxLogBytes + 20*supervisor.MaxCommandBytes
	mins := evidenceObject{"collectorMinimumMs": collectorMin, "driverMinimumMs": driverMin, "targetMinimumMs": targetMin}
	if collector.DurationMs < collectorMin || collector.MaxSamples < int64(math.Ceil(float64(collector.DurationMs)/float64(collector.IntervalMs)))+1 || driver.WallSeconds*1000 < driverMin || machine.Budget.WallSeconds*1000 < targetMin {
		return nil, capacityFault("RUNTIME_BUDGET", "Saved resources do not cover a point; freeze a new project runtime explicitly", orderedObjectJSON(mins, "collectorMinimumMs driverMinimumMs targetMinimumMs"))
	}
	if known >= point.MaxEvidenceBytesPerArm {
		details := orderedObjectJSON(evidenceObject{"knownArmBytes": known, "declaredArmBytes": point.MaxEvidenceBytesPerArm, "additionalRuntimeInventoryAndAttachments": "not yet measured; existing prepare remains required"}, "knownArmBytes declaredArmBytes additionalRuntimeInventoryAndAttachments")
		return nil, capacityFault("EVIDENCE_BUDGET", "Known trace/collector/JVM/command reserves exhaust the per-arm cap", details)
	}
	if observation != nil && (observation.MaxRawBytes != machine.Budget.MaxLogBytes || observation.Parser.MaxOutputBytes < observation.MaxRawBytes+2<<20 || maxArms*parseMs+limits.Analysis.MaxMilliseconds+60000 > point.SealAndAnalyzeMs) {
		return nil, capacityFault("JVM_BUDGET", "JVM raw/parser bounds or independent reparse do not fit the existing seal budget", nil)
	}
	mins["workflowMaxMilliseconds"] = workflow
	mins["knownArmEvidenceBytes"] = known
	current := reportInputString(bind["planningToolSourceRoot"])
	src, err := configAbs(*runtimeBounds.SourceRoot)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	tool, err := configAbs(current)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	resources := newGraphState()
	resources.set("target", host["budget"])
	if host["jvm"] != nil {
		resources.set("jvm", host["jvm"])
	}
	resources.set("jvmObservation", host["jvmObservation"])
	for _, key := range []string{"driver", "collector", "supervisor"} {
		resources.set(key, rt[key])
	}
	resources.set("necessaryBounds", orderedObjectJSON(mins, "workflowMaxMilliseconds collectorMinimumMs driverMinimumMs targetMinimumMs knownArmEvidenceBytes"))
	resources.set("unchanged", true)
	resources.set("runtimeCompatibility", orderedObjectJSON(evidenceObject{
		"declaredSourceRoot": *runtimeBounds.SourceRoot, "planningToolSourceRoot": current, "sourceRootMatchesCurrentTool": src == tool,
		"actualAssetsAndCombinedEvidence": "pending existing comparison prepare; resources were not changed",
	}, "declaredSourceRoot planningToolSourceRoot sourceRootMatchesCurrentTool actualAssetsAndCombinedEvidence"))
	return resources.wire(), nil
}
