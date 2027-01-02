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
	"fmt"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

// Keep the first failed contract for each scope. The parent and each arm use
// independent checks so one invalid arm never hides the remaining observations.
type gateChecks struct {
	prefix string
	err    error
}

func (g *gateChecks) need(ok bool, code string) {
	if !ok && g.err == nil {
		g.err = evIssue(g.prefix + "_" + code)
	}
}
func (g *gateChecks) check(err error) {
	if g.err == nil {
		g.err = err
	}
}
func (g *gateChecks) same(a, b any, code string) {
	if g.err == nil {
		g.need(evSame(a, b), code)
	}
}
func (g *gateChecks) document(root evidenceRoot, name string) (evidenceObject, []byte) {
	if g.err != nil {
		return evidenceObject{}, nil
	}
	obj, raw, err := root.document(name, 16<<20)
	g.check(err)
	if obj == nil {
		return evidenceObject{}, nil
	}
	return obj, raw
}
func (g *gateChecks) read(root evidenceRoot, name string) evidenceObject {
	obj, _ := g.document(root, name)
	return obj
}
func (g *gateChecks) bytes(root evidenceRoot, name string) []byte {
	if g.err != nil {
		return nil
	}
	data, err := root.bytes(name, 16<<20)
	g.check(err)
	return data
}

var gateNumeral = regexp.MustCompile(`^[0-9]{1,24}$`)

func (g *gateChecks) ns(value any) *big.Int {
	n := new(big.Int)
	if !matchesString(gateNumeral, value) {
		g.need(false, "COMMAND_TIME")
	} else {
		n.SetString(asText(value), 10)
	}
	return n
}
func gateTaskID(request string) string {
	raw, _ := jsJSON(request)
	return "task-" + evidenceSHA(raw)[:32]
}
func (g *gateChecks) task(plan, terminal evidenceObject, request string) string {
	digest := asText(plan["digest"])
	delete(plan, "digest")
	g.need(plan["kind"] == "frozen-component-task" && plan["schemaVersion"] == 1. && digest != "" && digest == evHash(plan), "TASK_PLAN")
	plan["digest"] = digest
	g.need(evidenceFields(terminal, evidenceObject{"taskId": gateTaskID(request), "planDigest": digest, "state": "completed", "terminal": true, "interrupted": false, "processExitCode": 0., "error": nil}) && terminal["reused"] != true, "TASK_TERMINAL")
	return digest
}
func gateItem(list any, i int) evidenceObject {
	a := asList(list)
	if i < 0 || i >= len(a) {
		return nil
	}
	return asObject(a[i])
}

type gateCommand struct {
	index              int
	argv               []string
	stdout, stderr     string
	exit               int
	clean              bool
	start, end         *big.Int
	startText, endText string
}
type gateCommands []gateCommand

func (c gateCommand) ok() bool                { return c.clean && c.exit == 0 }
func (c gateCommand) between(lo, hi int) bool { return c.index > lo && c.index < hi }
func (c gateCommand) word(index int) string {
	if index < 0 || len(c.argv) <= index {
		return ""
	}
	return c.argv[index]
}
func (c gateCommand) contains(w evWindow) bool {
	return c.start != nil && c.end != nil && w.start != nil && w.end != nil && c.start.Cmp(w.start) <= 0 && w.end.Cmp(c.end) <= 0
}
func (c gateCommand) value() any { var v any; _ = json.Unmarshal([]byte(c.stdout), &v); return v }
func (c gateCommand) absent(cid string) bool {
	if !evSHA(cid) || c.exit == 0 || !c.clean {
		return false
	}
	if strings.TrimSpace(c.stdout) != "" {
		list := asList(c.value())
		if list == nil || len(list) != 0 {
			return false
		}
	}
	text := strings.ToLower(strings.TrimSpace(c.stderr))
	for _, prefix := range []string{"error: no such ", "error response from daemon: no such "} {
		if text == prefix+"object: "+cid || text == prefix+"container: "+cid {
			return true
		}
	}
	return false
}

func (g *gateChecks) commandData(c gateCommand) evidenceObject {
	g.need(c.ok(), "COMMAND_FAILED")
	response := evDecode([]byte(c.stdout))
	data := asObject(response["data"])
	g.need(response["ok"] == true && data != nil, "COMMAND_RESPONSE")
	return data
}
func (commands gateCommands) filter(test func(gateCommand) bool) gateCommands {
	var selected gateCommands
	for _, v := range commands {
		if test(v) {
			selected = append(selected, v)
		}
	}
	return selected
}
func (commands gateCommands) find(argv []string) gateCommands {
	return commands.filter(func(c gateCommand) bool { return slices.Equal(c.argv, argv) })
}
func (g *gateChecks) once(commands gateCommands, id string, argv []string) gateCommand {
	rows := commands.find(argv)
	if len(rows) != 1 || !rows[0].ok() {
		g.need(false, "COMMAND_REQUIRED:"+id)
		return gateCommand{index: -1, start: new(big.Int), end: new(big.Int)}
	}
	return rows[0]
}
func (g *gateChecks) ordered(commands gateCommands, ops map[string][]string, ids string) map[string]gateCommand {
	selected := map[string]gateCommand{}
	prior := -1
	ordered := true
	for _, id := range strings.Fields(ids) {
		c := g.once(commands, id, ops[id])
		ordered = ordered && prior < c.index
		prior = c.index
		selected[id] = c
	}
	g.need(ordered, "LIFECYCLE_ORDER")
	return selected
}
func (p *gateInput) readCommands() (gateCommands, error) {
	folder := p.execution.child("commands")
	names, err := os.ReadDir(folder.root)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 || len(names) > 8192 {
		return nil, p.failure("COMMAND_INVENTORY")
	}
	commands := make(gateCommands, 0, len(names))
	g := gateChecks{prefix: p.code}
	last := new(big.Int)
	limit := 8192
	if p.code == "OBSERVER" {
		limit = 16384
	}
	for i, entry := range names {
		if entry.Name() != fmt.Sprintf("%05d.json", i+1) {
			return nil, p.failure("COMMAND_INVENTORY")
		}
		v, _, err := folder.document(entry.Name(), 2<<20)
		if err != nil {
			return nil, err
		}
		c := gateCommand{index: i, stdout: asText(v["stdout"]), stderr: asText(v["stderr"]), clean: evHas(v, "error") && v["error"] == nil, startText: asText(v["startedMonotonicNs"]), endText: asText(v["finishedMonotonicNs"])}
		argv := asList(v["argv"])
		g.need(argv != nil && len(argv) <= 256 && evStrings(v, "stdout stderr") && len(c.stdout)+len(c.stderr) <= 2<<20 && evInt(v["exitCode"], -maxJSSafeInteger), "COMMAND_RECORD")
		for _, item := range argv {
			text, ok := item.(string)
			g.need(ok && len(utf16.Encode([]rune(text))) <= limit, "COMMAND_RECORD")
			c.argv = append(c.argv, text)
		}
		c.exit = int(evNumber(v, "exitCode"))
		c.start, c.end = g.ns(c.startText), g.ns(c.endText)
		code := "COMMAND_ORDER"
		if p.code == "OBSERVER" {
			code = "COMMAND_RECORD"
		}
		g.need(last.Cmp(c.start) <= 0 && c.start.Cmp(c.end) < 0, code)
		if g.err != nil {
			return nil, g.err
		}
		last = c.end
		commands = append(commands, c)
	}
	return commands, nil
}
