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
	"slices"
	"testing"
)

func TestConditionalObserverSchedule(t *testing.T) {
	rows := observerSchedule()
	if len(rows) != 16 {
		t.Fatal(len(rows))
	}
	counts := map[string]int{}
	for i, wire := range rows {
		row := evDecode(wire)
		group, block, arm := asText(row["group"]), asText(row["blockId"]), asText(row["arm"])
		if row["jvmObservation"] != (group == "C" || arm == "B") || row["collector"] != (group == "J" || arm == "B") {
			t.Fatal(i, string(wire))
		}
		if i%2 == 0 {
			counts[group+arm]++
		} else if previous := evDecode(rows[i-1]); previous["blockId"] != block || previous["arm"] == arm {
			t.Fatal("unpaired", i)
		}
	}
	for _, key := range []string{"JA", "JB", "CA", "CB"} {
		if counts[key] != 2 {
			t.Fatal(counts)
		}
	}
	if scope := evDecode(observerScope()); len(asList(scope["unmeasuredCaseIds"])) != 8 || scope["fullElevenCaseObserverGateSatisfied"] != false {
		t.Fatal(scope)
	}
}
func TestObserverJobMissingDoesNotCertifySuccess(t *testing.T) {
	name := "old.service"
	c := gateCommand{argv: gateUnitCommand(name), clean: true, stdout: "Id=old.service\nLoadState=not-found\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlGroup=\nResult=success\n"}
	g := gateChecks{prefix: "OBSERVER"}
	data := g.observerJob(c, name)
	if g.err != nil || data["stateEvidence"] != "unit-absent" || data["priorTaskSuccessProven"] != false || data["wholeHostExclusivityProven"] != false {
		t.Fatal(g.err, data)
	}
	c.stdout += "MainPID=1\n"
	g.observerJob(c, name)
	if g.err == nil {
		t.Fatal("accepted duplicate process identity")
	}
}
func TestGateCommandEvidenceBindsExactRemoval(t *testing.T) {
	cid := evidenceSHA([]byte("test"))
	c := gateCommand{clean: true, exit: 1, stdout: "[]\n", stderr: "Error response from daemon: No such container: " + cid + "\n"}
	if !c.absent(cid) || c.absent(evidenceSHA(nil)) {
		t.Fatal("incorrect removal binding")
	}
	c.stderr = "permission denied"
	if c.absent(cid) {
		t.Fatal("daemon failure treated as proof of absence")
	}
	if slices.Equal(gateUnitCommand("x"), gateUnitCommand("y")) {
		t.Fatal("unit is unbound")
	}
}
