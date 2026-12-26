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
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"text/template"
)

//go:embed study_pair.html.tmpl
var studyPairSource string
var studyPairPage = template.Must(template.New("studyPair").Option("missingkey=error").Parse(studyPairSource))

func studyEscape(v any) string {
	if v == nil {
		return "—"
	}
	return presetHTMLEscape.Replace(evString(v))
}
func studyPre(raw json.RawMessage) string {
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	return "<pre>" + presetHTMLEscape.Replace(prettyReportJSON(raw)) + "</pre>"
}
func studyList(items []any) string {
	if len(items) == 0 {
		return "无"
	}
	var b strings.Builder
	b.WriteString("<ul>")
	for _, v := range items {
		b.WriteString("<li>" + studyEscape(v) + "</li>")
	}
	b.WriteString("</ul>")
	return b.String()
}

// Match Intl.NumberFormat's significant digits on the shortest decimal,
// with half-expand rounding before adding en-US thousands separators.
func studyNumber(v any, scale float64) string { return studyDigits(v, scale, 5) }
func studyDigits(v any, scale float64, digits int) string {
	x, ok := v.(float64)
	if !ok || math.IsNaN(x) || math.IsInf(x, 0) {
		return "—"
	}
	x *= scale
	sign := ""
	if math.Signbit(x) {
		sign = "-"
		x = -x
	}
	if x == 0 {
		return sign + "0"
	}
	_, exp, _ := strings.Cut(strconv.FormatFloat(x, 'e', -1, 64), "e")
	power, _ := strconv.Atoi(exp)
	n, ok := new(big.Rat).SetString(strconv.FormatFloat(x, 'f', -1, 64))
	if !ok {
		return "—"
	}
	places := digits - 1 - power
	if places < 0 {
		base := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-places)), nil)
		n.Quo(n, new(big.Rat).SetInt(base))
	}
	full := n.FloatString(max(0, places))
	if places < 0 {
		full += strings.Repeat("0", -places)
	}
	whole, fraction, _ := strings.Cut(full, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if rest := strings.TrimRight(fraction, "0"); rest != "" {
		whole += "." + rest
	}
	return sign + whole
}
func studyRange(v any, scale float64) string {
	if v == nil {
		return "—"
	}
	return "[" + studyNumber(asObject(v)["low"], scale) + ", " + studyNumber(asObject(v)["high"], scale) + "]"
}
func studyPass(v any) string {
	if v == true {
		return "通过"
	}
	return "未通过"
}

func studyMetricRows(cells, bindings []any) (string, error) {
	var b strings.Builder
	for _, entry := range cells {
		c := asObject(entry)
		id, unit := evText(c, "metric.id"), evText(c, "metric.unit")
		label, path := id, unit
		if binding := evFind(bindings, "id", id); binding != nil {
			label = asText(binding["caseId"]) + " · " + asText(binding["loadId"])
			path = asText(binding["valuePath"])
		}
		warnings := append(append([]any{}, asList(c["issues"])...), asList(c["warnings"])...)
		var pairs strings.Builder
		for _, p := range asList(c["pairs"]) {
			block := evAt(p, "blockId")
			if block == nil {
				block = evAt(p, "id")
			}
			fmt.Fprintf(&pairs, "<tr><td>%s</td><td>%s</td><td>%s</td></tr>", studyEscape(block), studyNumber(evAt(p, "baseline"), 1), studyNumber(evAt(p, "candidate"), 1))
		}
		rel, ci := "—", "—"
		if c["point"] != nil {
			rel = studyNumber(evAt(c, "point.relativeMedian"), 100) + "%"
		}
		if c["bootstrapIntervals"] != nil {
			ci = studyRange(evAt(c, "bootstrapIntervals.relative"), 100) + "%"
		}
		err := studyPairPage.ExecuteTemplate(&b, "metric", evidenceObject{
			"Search": studyEscape(strings.ToLower(label + " " + path + " " + id)), "Count": len(warnings),
			"Label": studyEscape(label), "Path": studyEscape(path), "Unit": studyEscape(unit), "ID": studyEscape(id),
			"Observed": c["observedPairs"], "Planned": c["plannedPairs"], "Baseline": studyNumber(evAt(c, "point.baselineMedian"), 1),
			"Candidate": studyNumber(evAt(c, "point.candidateMedian"), 1), "Relative": rel, "RelativeCI": ci,
			"Absolute": studyNumber(evAt(c, "point.absoluteMedian"), 1), "AbsoluteCI": studyRange(evAt(c, "bootstrapIntervals.absolute"), 1),
			"Budget": studyEscape(c["budgetRelation"]), "Warnings": studyList(warnings), "Pairs": pairs.String(),
		})
		if err != nil {
			return "", err
		}
	}
	return b.String(), nil
}
func studyArmRows(rows []json.RawMessage, quality bool) (string, string, int, error) {
	var arms, metrics strings.Builder
	ok := 0
	for _, item := range rows {
		r := evDecode(item)
		if r["status"] == "ok" {
			ok++
		}
		w := evView(item)
		fields := evidenceObject{"Block": studyEscape(r["blockId"]), "Arm": studyEscape(r["arm"]), "ID": studyEscape(r["runId"]), "Mode": "", "Status": studyEscape(r["status"]), "Issues": studyList(asList(r["issues"])), "Raw": studyPass(r["rawVerified"]), "Runtime": studyPass(r["runtimeArtifactsConsistent"]), "Driver": studyPass(r["driverVerified"]), "Resources": studyPass(r["resourcesVerified"]), "Coverage": studyEscape(r["resourceCoverage"])}
		if strings.TrimSpace(asText(r["expectedMode"])) != "" {
			fields["Mode"] = "<br>计划模式：<code>" + studyEscape(r["expectedMode"]) + "</code>"
		}
		fields["Missing"] = studyPre(evRecord("samples observed missing", w["resourceSamples"], w["resourceObserved"], w["resourceMissingMetrics"]))
		timing := evidenceObject{"phaseClocks": w["phaseClocks"], "collectorClock": w["collectorClock"], "jvm": w["jvmObservation"]}
		if w["goProcessAssociations"] != nil {
			timing["goProcessAssociations"] = w["goProcessAssociations"]
		}
		fields["Timing"] = "<details><summary>测量时间戳与 JVM 观测</summary>" + studyPre(orderedObjectJSON(timing, "phaseClocks goProcessAssociations collectorClock jvm")) + "</details>"
		if err := studyPairPage.ExecuteTemplate(&arms, "arm", fields); err != nil {
			return "", "", 0, err
		}
		if !quality {
			continue
		}
		for _, v := range asList(evAt(r, "metricQuality.metrics")) {
			m := asObject(v)
			fields["Case"], fields["Load"], fields["Path"] = studyEscape(m["caseId"]), studyEscape(m["loadId"]), studyEscape(m["valuePath"])
			fields["Value"], fields["Observations"], fields["Minimum"] = studyNumber(m["value"], 1), studyNumber(m["observations"], 1), studyNumber(m["minimumObservations"], 1)
			fields["Status"], fields["Issues"] = studyEscape(m["status"]), studyList(asList(m["issues"]))
			if err := studyPairPage.ExecuteTemplate(&metrics, "quality", fields); err != nil {
				return "", "", 0, err
			}
		}
	}
	return arms.String(), metrics.String(), ok, nil
}

func (r *comparisonResult) html() ([]byte, error) {
	var out bytes.Buffer
	if r.single {
		singleEscape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;")
		err := studyPairPage.ExecuteTemplate(&out, "single", evidenceObject{"Valid": r.valid, "Analysis": singleEscape.Replace(prettyReportJSON(r.Analysis)), "Verification": singleEscape.Replace(prettyReportJSON(r.Verification))})
		return out.Bytes(), err
	}
	c, a, v := evDecode(r.Context), evDecode(viewDefault(r.display, r.Analysis)), evView(r.Verification)
	v2 := c["comparisonSchemaVersion"] == 2.0
	metrics, err := studyMetricRows(asList(a["cells"]), asList(c["metricBindings"]))
	if err != nil {
		return nil, err
	}
	rows, err := v.list("rows")
	if err != nil {
		return nil, err
	}
	arms, qualityRows, ok, err := studyArmRows(rows, v2)
	if err != nil {
		return nil, err
	}
	heading := "按题目和负载查看"
	direction := "正值表示退化；延迟和吞吐按各自方向统一符号。"
	var quality strings.Builder
	if v2 {
		heading += "延迟推断"
		direction = "正值表示延迟退化；统计族仅含预声明的 inference 指标。"
		gate := evRecord("metricRoles gate", evView(r.Context)["metricRoles"], v.child("gates")["metricQuality"])
		if err = studyPairPage.ExecuteTemplate(&quality, "section", evidenceObject{"Gate": studyPre(gate), "Rows": qualityRows}); err != nil {
			return nil, err
		}
	}
	experiment := "<p>实验用途：<code>" + studyEscape(c["purpose"]) + "</code> · 比较类型：<code>" + studyEscape(c["comparison"]) + "</code></p>"
	modes := "<p>预定模式：基线 A = <code>" + studyEscape(evAt(c, "modes.A")) + "</code> · 候选 B = <code>" + studyEscape(evAt(c, "modes.B")) + "</code></p>"
	suite := ""
	if info := asObject(c["suite"]); len(info) > 0 {
		suite = "<details><summary>题集"
		for _, field := range []string{"suiteId", "version"} {
			if strings.TrimSpace(asText(info[field])) != "" {
				suite += " · " + studyEscape(info[field])
			}
		}
		suite += "</summary>" + studyPre(evView(r.Context)["suite"]) + "</details>"
	}
	eligible := "未满足"
	if r.eligible {
		eligible = "满足"
	}
	var issues []any
	if err := json.Unmarshal(v["globalIssues"], &issues); err != nil {
		return nil, err
	}
	err = studyPairPage.ExecuteTemplate(&out, "page", evidenceObject{
		"Experiment": experiment, "Modes": modes, "Suite": suite, "Valid": studyPass(r.valid), "Eligible": eligible, "OK": ok, "Total": len(rows),
		"Plan": escapedReportValue(v["planDigest"], "—"), "Lock": escapedReportValue(v["executionLockSha256"], "—"),
		"Issues": studyList(issues), "Direction": direction, "Confidence": studyNumber(a["nominalFamilyConfidence"], 100),
		"Statements": a["familyStatements"], "Gates": studyPre(v["gates"]), "Heading": heading, "Metrics": metrics, "Quality": quality.String(), "Arms": arms,
	})
	return out.Bytes(), err
}
