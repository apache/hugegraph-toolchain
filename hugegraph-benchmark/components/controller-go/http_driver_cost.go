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
	"math"
)

type driverPhaseCost struct {
	sent, notSent, complete, correct, errors, decode int
	validationMs, decodeMs                           float64
}

func (c *driverPhaseCost) add(s traceSample) {
	if s.null("sentMs") {
		c.notSent++
		return
	}
	c.sent++
	if s["outcome"] == "ok" {
		c.correct++
	}
	if s["completeResponse"] != true {
		return
	}
	c.complete++
	if s["outcome"] != "ok" {
		c.errors++
	}
	c.validationMs += s.number("validationMs")
	if !s.null("decodeMs") {
		c.decode++
		c.decodeMs += s.number("decodeMs")
	}
}

func (c *driverPhaseCost) distribution(total float64, count int) json.RawMessage {
	reason := orderedObjectJSON(evidenceObject{"notSent": c.notSent, "incompleteResponses": c.sent - c.complete, "completeResponses": c.complete - count}, "notSent incompleteResponses completeResponses")
	status := "unavailable"
	var recorded, mean any
	if count > 0 {
		status = "recorded-descriptive"
		recorded = total
		mean = total / float64(count)
	}
	return orderedObjectJSON(evidenceObject{
		"status": status, "recordedCompleteResponses": count, "recordedTotalMs": recorded, "meanRecordedMs": mean, "unavailableOrNotRecorded": reason,
	}, "status recordedCompleteResponses recordedTotalMs meanRecordedMs unavailableOrNotRecorded")
}

func (c *driverPhaseCost) report(p *tracePhase) (json.RawMessage, error) {
	if math.IsInf(c.validationMs, 0) || math.IsInf(c.decodeMs, 0) {
		return nil, errors.New("HTTP_DRIVER_SELF_COST: recorded duration sum overflow")
	}
	if p.Scheduled != c.sent+c.notSent || c.sent != p.Sent || c.notSent != p.Dropped || p.Failed != c.sent-c.correct {
		return nil, errors.New("HTTP_DRIVER_SELF_COST: phase sample counts changed")
	}
	counts := orderedObjectJSON(evidenceObject{
		"records": p.Scheduled, "sent": c.sent, "notSent": c.notSent, "correct": c.correct, "sentErrors": p.Failed, "completeResponses": c.complete, "incompleteResponses": c.sent - c.complete,
		"completeResponseErrors": c.errors, "incompleteResponseErrors": p.Failed - c.errors,
	}, "records sent notSent correct sentErrors completeResponses incompleteResponses completeResponseErrors incompleteResponseErrors")
	return orderedObjectJSON(evidenceObject{"name": p.name, "counts": counts, "validation": c.distribution(c.validationMs, c.complete), "decode": c.distribution(c.decodeMs, c.decode)}, "name counts validation decode"), nil
}

func driverTraceProduction(record *graphState, raw viewObject, src json.RawMessage, count int) error {
	var run evidenceObject
	if json.Unmarshal(src, &run) != nil {
		return errProtocolCompatibility
	}
	size := evidenceNumber(run, "traceBytes")
	measured, exists := run["evidenceWriteMs"]
	if exists && !(evidenceNumber(run, "evidenceWriteMs") >= 0) {
		return errors.New("HTTP_DRIVER_SELF_COST: invalid evidenceWriteMs")
	}
	var reason, mean, perRecord any
	status := "unavailable"
	if count > 0 {
		perRecord = size / float64(count)
		if exists {
			mean = evidenceNumber(run, "evidenceWriteMs") / float64(count)
			status = "recorded-descriptive"
		}
	}
	cost := newGraphState()
	cost.set("status", status)
	cost.set("recordedEvidenceWriteMs", measured)
	cost.set("recordedRequestsIncludingWarmupAndMeasurement", count)
	cost.set("meanRecordedMsPerTraceRecord", mean)
	cost.set("bytesPerTraceRecord", perRecord)
	cost.set("scope", "entire run, all warmup+measurement records including unsent/dropped; never per phase")
	if raw["traceWriter"] != nil {
		// Both synchronous and async receipts were checked against the
		// actual runner's writer protocol by replayRow, including Go v1.
		if exists {
			return errors.New("HTTP_TRACE_WRITER: ambiguous synchronous and asynchronous cost metadata")
		}
		reason = "async-writer-costs-reported-separately"
	} else if !exists {
		reason = "legacy-missing-evidenceWriteMs"
	} else if count == 0 {
		reason = "no-recorded-requests"
	}
	cost.set("reason", reason)
	if raw["traceWriter"] != nil {
		cost.set("asynchronousWriter", raw["traceWriter"])
		cost.set("interpretation", "Synchronous serialization/enqueue, asynchronous write waits and final flush/sync are distinct overlapping wall durations; never add or interpret as isolated CPU cost")
	}
	record.set("traceBytes", raw["traceBytes"])
	record.set("traceProduction", cost.wire())
	return nil
}
