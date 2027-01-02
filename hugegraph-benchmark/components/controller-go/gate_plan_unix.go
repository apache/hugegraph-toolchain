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
	"maps"
	"path/filepath"
	"regexp"
	"strings"
)

const gateCommit = "d1239ef88d2d9b4b9b23fb920bcf7f6a387053d7"
const gatePlanningHelper = "9148d53e036a7cffbde2dbec77705752cfbb03d48e46556391ed49afed4bae78"
const gateLifecycleHelper = "015a850c1b0f7ee6fade380869bd61e1b7ac2d2cd1c50cb7f04ff16a7c4c5245"
const headroomGenerator = "140f9f6d116f8f49ad94c86ac41985ebe69ca581df49d531892f1351fbeaad7f"
const headroomExecutor = "88d32a7f731dc93d92d8542ca01ac4827ea3bc83680bca3888a091e60a19315b"
const observerGenerator = "6d794454072338269855bb5f964130e649b70780b501d652fc9daeb20d85210e"
const observerExecutor = "e0e0bbf2f07510d397163c8759a91d86cd663e8b532a70d40db2e4cc058828b0"

var gateOwner = regexp.MustCompile(`^[0-9]+:[0-9]+$`)
var gateToken = regexp.MustCompile(`^[a-f0-9]{16}$`)
var gateBootID = regexp.MustCompile(`^[a-f0-9-]{36}$`)
var gateMember = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)
var gateUnit = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:-]{0,239}\.service$`)

const gateProtectedUnit = "hgbench-sf100-docker-environment-v6.service"

var gateHeavyUnits = []string{"hgbench-sf100-convert-v1.service", "hgbench-sf100-reference-convert-v1.service", "hgbench-sf100-update-audit-v1.service"}

// Only compare recorded commands. Plan files never provide executable paths
// for the reader, even where historical receipts contain host commands.
type gatePlan struct {
	*gateEvidence
	locked                                                              map[string]presetFile
	source                                                              map[string]string
	seq, spec, build, settings, runtime, environment, budgets, dispatch evidenceObject
	arms                                                                []any
	commands                                                            gateCommands
}

func (p *gatePlan) checks() *gateChecks { return &gateChecks{prefix: p.code} }
func (p *gatePlan) member(g *gateChecks, name string) (evidenceObject, json.RawMessage) {
	key := "PLAN_REQUIRED_MEMBER"
	if p.code == "HEADROOM" {
		key = "REQUIRED_PLAN_MEMBER"
	} else if p.code == "OBSERVER" {
		key = "PLAN_REQUIRED"
	}
	f, ok := p.locked[name]
	g.need(ok, key)
	doc, raw := g.document(p.plan, name)
	g.need(lockedFile(name, raw) == f, "PLAN_MEMBER_CHANGED")
	return doc, raw
}
func (p *gatePlan) load(g *gateChecks, name string) evidenceObject {
	obj, _ := p.member(g, name)
	return obj
}
func (p *gatePlan) controlled(dir evidenceRoot, settings evidenceObject, endpoint string) (*environmentStudy, error) {
	shared := sharedStudy{settings: maps.Clone(settings), build: p.build, environment: p.environment, sources: evidenceRoot{p.ctx, filepath.Join(filepath.Dir(p.dist), "components/http")}}
	delete(shared.settings, "mode")
	var err error
	shared.files, err = buildInventory(p.build["files"])
	if err != nil {
		return nil, err
	}
	return dir.environment(shared, "forward", asText(p.dispatch["hostBootId"]), endpoint)
}
func (s *gateEvidence) readPlan() (*gatePlan, error) {
	p := &gatePlan{gateEvidence: s, locked: map[string]presetFile{}, source: map[string]string{}}
	g := p.checks()
	lock, raw := g.document(s.plan, "plan.lock.json")
	kind, version, generator, executor, count := "http-known-delay", "operation", gatePlanningHelper, gateLifecycleHelper, 16.
	switch s.code {
	case "HEADROOM":
		kind, generator, executor, count = "http-driver-headroom", headroomGenerator, headroomExecutor, 12.
		g.need(lock["generatorVersion"] == 3. && evAt(lock, "fixedPlanningHelper.sha256") == gatePlanningHelper, "PLAN_LOCK")
	case "OBSERVER":
		kind, version, generator, executor = "http-observer-cost", "plan", observerGenerator, observerExecutor
		g.need(evAt(lock, "fixedPlanningHelper.sha256") == gatePlanningHelper, "PLAN_LOCK")
	default:
		g.need(lock["schemaVersion"] == 1., "PLAN_LOCK")
	}
	files := asList(lock["files"])
	g.need(evidenceSHA(raw) == s.ref["planLockSha256"] && lock["kind"] == kind+"-"+version+"-lock" && evAt(lock, "generator.sha256") == generator && files != nil && len(files) <= 20000 && lock["contentDigest"] == evHash(files), "PLAN_LOCK")
	bytes := 0
	for _, v := range files {
		if g.err != nil {
			break
		}
		f := asObject(v)
		name := asText(f["path"])
		_, duplicate := p.locked[name]
		g.need(!duplicate && localArtifactPath(name) && gateMember.MatchString(name) && (s.code != "HEADROOM" || len(name) <= 512) && evInt(f["bytes"], 0) && evSHA(f["sha256"]), "PLAN_MEMBER")
		g.need(evNumber(f, "bytes") <= float64((256<<20)-bytes), "PLAN_BYTE_LIMIT")
		data := g.bytes(s.plan, name)
		bytes += len(data)
		changed := "PLAN_MEMBER_CHANGED"
		if s.code == "OBSERVER" {
			changed = "PLAN_CHANGED"
		}
		g.need(evFileMatches(f, data), changed)
		p.locked[name] = lockedFile(name, data)
	}
	source, raw := g.document(s.plan, "source-selection.lock.json")
	g.need(evidenceSHA(raw) == s.ref["sourceSelectionSha256"], "SOURCE_SELECTION")
	for _, f := range asList(source["files"]) {
		p.source[evText(f, "path")] = evText(f, "sha256")
	}
	g.need(len(p.source) == 529 && len(asList(source["files"])) == 529, "SOURCE_MEMBERS")
	p.seq = p.load(g, "sequence.json")
	p.arms = asList(p.seq["physicalArms"])
	p.runtime = p.load(g, "runtime-selection.json")
	p.build = p.load(g, "build.json")
	p.environment = p.load(g, "environment.json")
	p.budgets = p.load(g, "budgets.json")
	if s.code != "OBSERVER" {
		p.settings = p.load(g, "settings.json")
	}
	spec, raw := g.document(s.execution, "execution-spec.json")
	p.spec = spec
	executionLock := g.read(s.execution, "execution.lock.json")
	g.need(evidenceSHA(raw) == s.ref["executionSpecSha256"] && executionLock["kind"] == kind+"-execution-lock" && executionLock["specSha256"] == s.ref["executionSpecSha256"] && evidenceFields(spec, evidenceObject{"kind": kind + "-execution-spec", "planLockSha256": s.ref["planLockSha256"], "executorSha256": executor, "generatorSha256": generator, "sourceRoot": p.seq["sourceRoot"], "physicalArms": count}), "EXECUTION_SPEC")
	mode := p.seq["mode"]
	g.need((mode == "prepare" || mode == "draft") && p.seq["executed"] == false && p.seq["dispatchImplemented"] == false && matchesString(gateToken, p.seq["attemptToken"]) && float64(len(p.arms)) == count && matchesString(gateOwner, spec["owner"]), "SEQUENCE")
	if g.err != nil {
		return nil, g.err
	}
	return p, nil
}

func (p *gatePlan) checkSequenceCommands(g *gateChecks, arm evidenceObject) {
	ops := asList(arm["operations"])
	seen := map[string]bool{}
	for _, v := range ops {
		seen[evText(v, "id")] = true
	}
	g.need(ops != nil && len(ops) == len(seen), "OPERATIONS")
	for id, expected := range gateOperations(p.seq, p.spec, arm, p.code == "HEADROOM") {
		op := evFind(ops, "id", id)
		actual := op["argv"]
		if actual == nil {
			actual = op["argvTemplate"]
		}
		g.same(actual, expected, "OPERATION_TEMPLATE")
	}
}

func (p *gatePlan) environmentFiles(root string, names string) []string {
	out := []string{}
	for _, name := range strings.Fields(names) {
		out = append(out, root+"/"+name+".json")
	}
	return out
}
func (p *gatePlan) checkBindings(g *gateChecks, raw evidenceRoot, task evidenceObject, names []string) {
	impl := g.read(raw, "implementation.json")
	g.same(impl["nodeExecutableSha256"], evAt(p.spec, "nodeExecutable.sha256"), "ACTUAL_NODE")
	items := asList(impl["files"])
	g.need(len(items) == len(names), "HTTP_IMPLEMENTATION_INVENTORY")
	for _, name := range names {
		document := evFind(items, "file", name)
		hash := p.source["components/http/"+name]
		g.need(document != nil, "HTTP_IMPLEMENTATION_INVENTORY")
		g.need(hash != "" && document["sha256"] == hash, "HTTP_SOURCE_BINDING")
		g.need(evFileSHA(task["files"], "/source/components/http/"+name) == hash, "TASK_SOURCE_BINDING")
	}
	g.need(evFileSHA(task["files"], "/node/bin/node") == evAt(p.spec, "nodeExecutable.sha256"), "TASK_NODE_BINDING")
}
func (p *gatePlan) checkInputs(g *gateChecks, folder evidenceRoot, task evidenceObject, targets []string) {
	raw := folder.child("output")
	for _, file := range []string{"profile.json", "target-evidence.json"} {
		sum := evidenceSHA(g.bytes(folder, file))
		g.need(evidenceSHA(g.bytes(raw, file)) == sum && evFileSHA(task["files"], "/evidence/http-plan/"+file) == sum, "TASK_INPUT_BINDING")
	}
	target := g.read(raw, "target-evidence.json")
	members := asList(target["files"])
	g.need(len(members) == len(targets), "TARGET_ATTACHMENTS")
	for i, name := range targets {
		actual := gateItem(members, i)
		f, ok := p.locked[name]
		g.need(ok && actual["bytes"] == float64(f.Bytes) && actual["sha256"] == f.SHA256, "TARGET_ATTACHMENTS")
	}
}
