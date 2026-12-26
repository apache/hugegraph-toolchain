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
	"strings"
)

var gateProperties = strings.Fields("Id LoadState ActiveState SubState MainPID ControlGroup Result")

func gateUnitCommand(unit string) []string {
	args := []string{"/usr/bin/systemctl", "--user", "show", unit}
	for _, key := range gateProperties {
		args = append(args, "-p", key)
	}
	return args
}
func (g *gateChecks) job(cmd gateCommand, unit, protected string) map[string]string {
	g.need(cmd.ok() && slices.Equal(cmd.argv, gateUnitCommand(unit)), "JOB_COMMAND")
	out := map[string]string{}
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(cmd.stdout)
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		_, repeated := out[key]
		g.need(ok && slices.Contains(gateProperties, key) && !repeated, "JOB_FIELDS")
		out[key] = value
	}
	g.need(len(out) == len(gateProperties), "JOB_FIELDS")
	g.need(out["Id"] == unit && (out["LoadState"] == "loaded" || out["LoadState"] == "not-found"), "JOB_IDENTITY")
	g.need(unit == protected || out["ActiveState"] == "inactive" && out["SubState"] == "dead" && out["MainPID"] == "0" && out["ControlGroup"] == "", "CONFLICTING_JOB_ACTIVE")
	return out
}
func gateAllowed(allowed map[string]bool, args []string) { allowed[evString(args)] = true }
func (g *gateChecks) declared(commands gateCommands, allowed map[string]bool) {
	for _, c := range commands {
		g.need(allowed[evString(c.argv)], "UNDECLARED_COMMAND")
	}
}

func (p *gatePlan) knownClosure(arms []*gateLifecycle) error {
	g := p.checks()
	allowed := map[string]bool{}
	for i, l := range arms {
		for id, argv := range l.ops {
			if id != "wait-original-http" && id != "driver-inspect-before-cleanup" {
				gateAllowed(allowed, argv)
			}
		}
		for _, id := range []string{l.target, l.driver, evText(p.arms[i], "runId") + "-driver"} {
			gateAllowed(allowed, p.inspect(id))
		}
	}
	units := append([]string{}, gateHeavyUnits...)
	for _, v := range asList(p.seq["additionalInactiveUnits"]) {
		if !slices.Contains(units, asText(v)) {
			units = append(units, asText(v))
		}
	}
	units = append(units, gateProtectedUnit)
	for _, unit := range units {
		gateAllowed(allowed, gateUnitCommand(unit))
	}
	g.need(gateAbsolute(p.dispatch["executionRoot"]), "DISPATCH_ROOT")
	root := asText(p.dispatch["executionRoot"])
	final := []string{asText(p.spec["node"]), asText(p.spec["sourceRoot"]) + "/components/paired/analyzer.mjs", "--input", root + "/verified-observations.json", "--output", root + "/paired-analysis"}
	rows := p.commands.find(final)
	g.need(len(rows) == 0 || len(rows) == 1 && rows[0].ok(), "ANALYSIS_COMMAND")
	gateAllowed(allowed, final)
	g.declared(p.commands, allowed)
	jobs := p.commands.filter(func(c gateCommand) bool { return c.word(0) == "/usr/bin/systemctl" })
	cursor := -1
	used := map[int]bool{}
	check := func(list gateCommands) {
		g.need(len(list) == len(units), "JOB_PHASE_INCOMPLETE")
		seen := map[string]bool{}
		for _, cmd := range list {
			unit := cmd.word(3)
			g.need(slices.Contains(units, unit) && !seen[unit] && !used[cmd.index], "JOB_COMMAND")
			g.job(cmd, unit, gateProtectedUnit)
			seen[unit], used[cmd.index] = true, true
		}
	}
	for i, l := range arms {
		start, end := l.steps["start-fresh-target"].index, l.steps["independent-http-rebuild"].index
		next := len(p.commands)
		if i+1 < len(arms) {
			next = arms[i+1].steps["start-fresh-target"].index
		}
		g.need(cursor < start && start < end && end < next, "JOB_LIFECYCLE_WINDOW")
		check(jobs.filter(func(c gateCommand) bool { return c.between(cursor, start) }))
		after := jobs.filter(func(c gateCommand) bool { return c.between(end, next) })
		after = after[:min(len(units), len(after))]
		check(after)
		if g.err != nil {
			return g.err
		}
		cursor = after[len(after)-1].index
	}
	g.need(len(used) == len(jobs), "JOB_COMMAND_OUTSIDE_PHASE")
	return g.err
}
