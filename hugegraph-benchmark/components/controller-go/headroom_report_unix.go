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
	"path/filepath"
)

func (s *gateEvidence) gateReferences() json.RawMessage {
	refs := s.references()
	refs.set("planInventorySha256", evHash(s.beforePlan.files))
	refs.set("executionInventorySha256", evHash(s.beforeExecution.files))
	return refs.wire()
}
func (g *gateInput) readerInventory(names []string) ([]presetFile, error) {
	files := []presetFile{}
	for _, name := range names {
		raw, err := studyRead(g.ctx, filepath.Join(filepath.Dir(g.dist), "components/http", name), 16<<20)
		if err != nil {
			return nil, err
		}
		files = append(files, lockedFile(name, raw))
	}
	return files, nil
}
func (p *gatePlan) headroomReport() (json.RawMessage, error) {
	if err := p.headroomContract(); err != nil {
		return nil, err
	}
	g := p.checks()
	registration, assets := p.registration(g)
	arms, verified, err := p.headroomArms(g)
	if err != nil {
		return nil, err
	}
	issues := []string{}
	if g.err != nil {
		issues = append(issues, gateIssue(g.err))
	}
	for _, file := range assets {
		data, err := calibrationRead(p.ctx, file.Path, 1<<20)
		if err != nil || file != lockedFile(file.Path, data) {
			return nil, p.failure("ASSESSMENT_CHANGED")
		}
	}
	names := []string{"headroom-evidence.mjs", "headroom002-contract.mjs", "paired-evidence.mjs", "resource-evidence.mjs", "jvm-evidence.mjs", "phase-windows.mjs", "completion-windows.mjs"}
	names = append(names, knownImplementation...)
	files, err := p.readerInventory(append(names, "../paired/core.mjs"))
	if err != nil {
		return nil, err
	}
	criterion, err := studyRead(p.ctx, filepath.Join(filepath.Dir(p.dist), "presets/http/headroom-engineering-3case-v1.json"), 1<<20)
	if err != nil || evidenceSHA(criterion) != headroomCriteria {
		return nil, p.failure("CRITERIA_CHANGED")
	}
	report, _ := readGraphState(evRecord("schemaVersion kind gateId operationVersion", 1, p.kind(), p.gate, p.operation))
	report.assign(assessHeadroom(arms, issues))
	report.set("verifiedPhysicalArms", verified)
	report.set("arms", arms)
	report.set("verification", evRecord("valid issues inputClosureStable", verified == 12 && len(issues) == 0, issues, true))
	report.set("registration", registration)
	report.set("references", p.gateReferences())
	report.set("criteria", json.RawMessage(criterion))
	report.set("provenance", evRecord("sourceSelectionMembersBound fullSourceBytesReverified installedDependenciesAttested externalAttestation readerFiles", 529, false, false, false, files))
	report.set("limits", headroomLimits)
	return report.wire(), nil
}

var headroomLimits = []string{"Scope is the preregistered three cases at 10, 20 and 40 arrivals/s, IF4, two CPU quotas and two blocks; no all-eleven, wider-rate, target capacity or statistical-equivalence acceptance.",
	"Window response P50/P95 compares two late-warmup with two early-measurement arrival cohorts; full measurement steady state is unassessed. Completion cohorts and drain are separate descriptive counts, with no 95% completion gate.",
	"Whole-phase Node CPU is recomputed from preserved user/system microseconds and elapsed milliseconds; ELU is source-bound recorded utilization because active/idle counters are unavailable.",
	"Collector, Docker, systemd and procfs records are offline producer evidence, not external execution attestation or a current container-absence observation. Raw HTTP clocks are not independently aligned to the host command clock.",
	"The exact original 529-member source selection is digest-bound. The entire physical source tree and installed dependencies are not reread or attested.",
}
