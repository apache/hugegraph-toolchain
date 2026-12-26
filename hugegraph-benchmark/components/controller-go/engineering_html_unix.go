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
	"strconv"
	"strings"
)

func engHTML(v any) string { return presetHTMLEscape.Replace(evString(v)) }
func engStatus(v any) string {
	return `<span class="` + engineeringState(v) + `">` + engHTML(v) + `</span>`
}
func engPre(v any) string {
	data, _ := jsJSONLine(v, true)
	return "<pre>" + presetHTMLEscape.Replace(strings.TrimSuffix(string(data), "\n")) + "</pre>"
}
func engList(values any) string {
	items := asList(values)
	if len(items) == 0 {
		return "<p>No limits recorded.</p>"
	}
	var b strings.Builder
	b.WriteString("<ul>")
	for _, v := range items {
		b.WriteString("<li>" + engHTML(v) + "</li>")
	}
	b.WriteString("</ul>")
	return b.String()
}
func engTable(headings string, rows []string) string {
	var b strings.Builder
	b.WriteString(`<div class="table-wrap"><table><thead><tr>`)
	for _, h := range strings.Split(headings, "|") {
		b.WriteString(`<th scope="col">` + engHTML(h) + "</th>")
	}
	b.WriteString("</tr></thead><tbody>")
	for _, row := range rows {
		b.WriteString(row)
	}
	b.WriteString("</tbody></table></div>")
	return b.String()
}
func engRow(cells ...string) string {
	return "<tr><td>" + strings.Join(cells, "</td><td>") + "</td></tr>"
}
func engCode(v any) string { return "<code>" + engHTML(v) + "</code>" }
func engOr(v any, fallback string) string {
	if v == nil {
		return engHTML(fallback)
	}
	return engHTML(v)
}
func engValue(v any) string {
	obj := asObject(v)
	if obj == nil {
		return engPre(v)
	}
	value := "<p>Value omitted in the source report; digest only.</p>"
	if evHas(obj, "value") {
		value = engPre(obj["value"])
	}
	if obj["sha256"] != nil {
		value += "<small>SHA-256: " + engCode(obj["sha256"]) + "</small>"
	}
	return value
}
func engSamples(samples any) string {
	values := []string{}
	counts := map[string]int{}
	for _, v := range asList(samples) {
		key := engValue(v)
		if counts[key] == 0 {
			values = append(values, key)
		}
		counts[key]++
	}
	if len(values) == 0 {
		return "<p>No calibrated value recorded.</p>"
	}
	var b strings.Builder
	for _, v := range values {
		b.WriteString("<div>" + v)
		if counts[v] > 1 {
			fmt.Fprintf(&b, "<p><small>Recorded %d times.</small></p>", counts[v])
		}
		b.WriteString("</div>")
	}
	return b.String()
}
func engDifferences(items any, empty string, unknown bool) string {
	rows := []string{}
	for _, v := range asList(items) {
		source := engOr(evAt(v, "contributionId"), "unknown")
		field := "<code>" + engOr(evAt(v, "field"), "unknown") + "</code>"
		if unknown {
			reason := engOr(evAt(v, "reason"), "No reason recorded.")
			if _, ok := v.(string); ok {
				reason = engHTML(v)
			}
			rows = append(rows, engRow(source, field, reason))
		} else {
			rows = append(rows, engRow(source, field, engValue(evAt(v, "formal")), engSamples(evAt(v, "calibrated"))))
		}
	}
	if len(rows) == 0 {
		return "<p>" + engHTML(empty) + "</p>"
	}
	if unknown {
		return engTable("Contribution|Field|Reason", rows)
	}
	return engTable("Contribution|Field|Formal plan|Calibrated evidence", rows)
}
func engComparisonHTML(c evidenceObject) string {
	if c == nil {
		return "<p>No formal comparison was supplied. Its parameter freeze and calibrated-condition match remain unknown.</p>"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<p>Content-lock status: %s. %s</p>\n", engStatus(c["status"]), engOr(evAt(c, "gate.reason"), "No lock reason recorded."))
	if data := asObject(c["conditions"]); data != nil {
		b.WriteString("<details><summary>Declared formal conditions</summary>" + engPre(orderedObjectJSON(data, "modes caseIds loads warmupMs durationMs runtimeAttachmentPresent measurementSourceAttachmentPresent declaredObservationTuple")) + "</details>")
	}
	fmt.Fprintf(&b, "\n<h3>Actual mismatches (%d)</h3>%s\n", len(asList(c["mismatches"])), engDifferences(c["mismatches"], "No actual mismatches recorded. This does not resolve unknown conditions.", false))
	fmt.Fprintf(&b, "<h3>Unknown conditions (%d)</h3>%s\n", len(asList(c["unknownConditions"])), engDifferences(c["unknownConditions"], "No unknown conditions recorded.", true))
	disclosures := asList(c["methodControlDisclosures"])
	fmt.Fprintf(&b, "<h3>Known-method control disclosures (%d)</h3>\n", len(disclosures))
	b.WriteString("<p>The fixed positive control retains its declared method scope. Its non-blocking disclosures grant no per-case, embedded-mode, headroom or observer-cost coverage.</p>\n")
	if len(disclosures) == 0 {
		b.WriteString("<p>No method-control disclosure recorded.</p>")
	}
	for _, v := range disclosures {
		d := asObject(v)
		fmt.Fprintf(&b, "<details><summary>%s · %s · blocking: %s</summary><p>Original gate %s: %s</p><p>%s</p><h4>Original control scope</h4>%s", engHTML(d["contributionId"]), engHTML(d["kind"]), engHTML(d["blocking"]), engHTML(d["gateId"]), engStatus(d["originalGateStatus"]), engOr(d["interpretation"], "No interpretation recorded."), engPre(d["originalScope"]))
		fmt.Fprintf(&b, "<h4>Disclosed differences (%d)</h4>%s", len(asList(d["differences"])), engDifferences(d["differences"], "No method-control differences recorded.", false))
		fmt.Fprintf(&b, "<h4>Disclosed unknown conditions (%d)</h4>%s</details>", len(asList(d["unknownConditions"])), engDifferences(d["unknownConditions"], "No method-control unknown conditions recorded.", true))
	}
	b.WriteString("\n" + engList(c["limits"]))
	return b.String()
}
func engOrdered(values any, fields string) []json.RawMessage {
	out := []json.RawMessage{}
	for _, v := range asList(values) {
		out = append(out, orderedObjectJSON(asObject(v), fields))
	}
	return out
}
func engNegatives(report evidenceObject) string {
	var b strings.Builder
	for _, v := range asList(report["contributions"]) {
		e := asObject(evAt(v, "observedEvidence"))
		if e == nil {
			continue
		}
		fmt.Fprintf(&b, "<h3>%s</h3><p>Verified physical arms: %s/%s; verified case cells: %s/%s. Full raw verification: false. Partial evidence grants no passed gate; missing cells remain unknown.</p>", engHTML(evAt(v, "id")), engHTML(e["verifiedPhysicalArms"]), engHTML(e["plannedPhysicalArms"]), engHTML(e["verifiedCaseCells"]), engHTML(e["plannedCaseCells"]))
		missing := evRecord("arms cells", engOrdered(e["missingArms"], "runId cellId issues"), engOrdered(e["missingCells"], "cellId caseId"))
		b.WriteString("<details><summary>Missing original arms and cells</summary>" + engPre(missing) + "</details>")
		rows := []string{}
		for _, item := range asList(evAt(v, "observedFailures")) {
			f := asObject(item)
			details := orderedObjectJSON(f, "symptoms phase metric observed maximum kind ratePerSecond blockId driverCpus status difference budget reference candidate")
			sources := engOrdered(f["sources"], "physicalArmRunId cellId caseId runId rawManifestSha256")
			criteria := engStatus("failed") + " " + engHTML(f["criterion"]) + "<br>" + engHTML(strings.Join(engineeringStrings(f["gateIds"]), ", "))
			rows = append(rows, engRow(engCode(f["caseId"]), criteria, engPre(details), engPre(sources)))
		}
		if len(rows) == 0 {
			b.WriteString("<p>No matched observed failure. Incomplete evidence remains unknown.</p>")
		} else {
			b.WriteString(engTable("Case|Failed criterion and gates|Observed evidence|Matched original raw/run sources", rows))
		}
	}
	if b.Len() == 0 {
		return "<p>No verified partial headroom negatives recorded.</p>"
	}
	return b.String()
}
func engCasesHTML(report evidenceObject) string {
	cases := []string{}
	for _, v := range asList(evAt(report, "coverage.cases")) {
		rows := []string{}
		for _, value := range asList(evAt(v, "gateCoverage")) {
			g := asObject(value)
			limits := g["limits"]
			if limits == nil {
				limits = evFind(evAt(report, "engineering.gates"), "id", g["id"])["limits"]
			}
			rows = append(rows, engRow(engCode(g["id"]), engStatus(g["status"]), engOr(g["coverage"], "No coverage recorded."), engList(limits)))
		}
		table := "<p>No per-gate coverage recorded.</p>"
		if len(rows) > 0 {
			table = engTable("Gate|Status|Coverage|Gate limits", rows)
		}
		details := `<details class="case-details"><summary>` + strconv.Itoa(len(rows)) + " recorded gate results and limits</summary>" + table + "<h4>Case limits</h4>" + engList(evAt(v, "limits")) + "</details>"
		cases = append(cases, engRow(engCode(evAt(v, "id")), engStatus(evAt(v, "status")), details))
	}
	return engTable("Case|Status|Recorded gate coverage and limits", cases)
}

const engHead = `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>HG-Bench engineering evidence</title>
<style>body{font:16px/1.5 system-ui;max-width:1200px;margin:32px auto;padding:0 20px;color:#17212d}h2{margin-top:36px}table{border-collapse:collapse;width:100%}th,td{padding:10px;text-align:left;vertical-align:top;border-bottom:1px solid #cbd5e1}th{background:#f1f5f9}code,pre{overflow-wrap:anywhere;white-space:pre-wrap}pre{font-size:13px;background:#f8fafc;padding:10px}li{margin:8px 0}details{border:1px solid #cbd5e1;border-radius:6px;padding:10px;margin:12px 0}summary{cursor:pointer;font-weight:600}.case-details{margin:0}.table-wrap{overflow-x:auto}td ul{padding-left:20px;margin-top:0}small{color:#475569}.unknown{color:#8a5800}.failed{color:#a32020}.passed{color:#146132}</style>
`

func engineeringHTML(report evidenceObject) []byte {
	var b strings.Builder
	b.WriteString(engHead)
	b.WriteString("<h1>Engineering evidence: " + engStatus(evAt(report, "engineering.status")) + "</h1><p>Performance and qualification accepted: false. Scoped calibration evidence is distinct from full11 coverage.</p>\n")
	b.WriteString(`<p><a href="report.json">Report JSON</a> · <a href="calibration-evidence-index.json">Calibration index</a> · <a href="report.lock.json">Output lock</a></p>
<table><thead><tr><th>Original gate</th><th>Status</th><th>Scope and reason</th></tr></thead><tbody>`)
	for _, value := range asList(evAt(report, "engineering.gates")) {
		g := asObject(value)
		scopes := []string{}
		for _, v := range asList(g["scope"]) {
			sv := asObject(v)
			modes := strings.Join(engineeringStrings(sv["modes"]), ",")
			if modes == "" {
				modes = "unknown"
			}
			scopes = append(scopes, asText(sv["kind"])+": "+strings.Join(engineeringStrings(sv["caseIds"]), ", ")+"; modes "+modes+"; rates "+strings.Join(engineeringStrings(sv["ratesPerSecond"]), ","))
		}
		fmt.Fprintf(&b, `<tr><td>%s</td><td class="%s">%s</td><td>%s<br><small>%s</small></td></tr>`, engHTML(g["id"]), engHTML(g["status"]), engHTML(g["status"]), engHTML(g["reason"]), engHTML(strings.Join(scopes, " | ")))
	}
	b.WriteString(`</tbody></table>
<h2>Frozen comparison and calibrated coverage</h2><p>A passed formal-parameter-freeze gate establishes the exact comparison and calibration-index content lock. It does not establish calibrated modes, workloads, loads, resources or observer settings. Actual mismatches and unknown conditions below retain their original meaning.</p>`)
	b.WriteString(engComparisonHTML(asObject(report["comparison"])))
	b.WriteString("\n<h2>All eleven cases</h2>" + engCasesHTML(report))
	b.WriteString("\n<h2>Observed failures in partial headroom evidence</h2>" + engNegatives(report))
	b.WriteString("\n<h2>Limits</h2>" + engList(report["limits"]) + "<p>No saved Docker, HTTP, SSH or task commands were executed by this report.</p></html>\n")
	return []byte(b.String())
}
