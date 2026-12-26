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
	"net/url"
	"slices"
	"strings"
	"text/template"
)

//go:embed capacity_report.html.tmpl
var capacityReportSource string
var capacityPageTemplate = template.Must(template.New("capacity").Option("missingkey=error").Parse(capacityReportSource))

func capacityNumber(v any) string { return studyDigits(v, 1, 6) }
func capacityIssues(v any) string {
	if len(asList(v)) == 0 {
		return ""
	}
	return studyList(asList(v))
}
func capacityDots(points []evidenceObject, throughput bool) (string, error) {
	keys := studyPercentiles
	colors := []string{"#075aa5", "#b15a00", "#8a3d9c"}
	label, unit := "延迟", "ms"
	if throughput {
		keys = []string{"correct RPS"}
		label, unit = "正确吞吐", "correct requests/s"
	}
	type dot struct {
		id          string
		rate, value float64
		valid       bool
	}
	x, y := 1.0, 1.0
	series := make([][]dot, len(keys))
	count := 0
	for _, p := range points {
		rate := evidenceNumber(p, "ratePerSecond")
		x = max(x, rate)
		valid := p["measurementValid"] == true
		for i, k := range keys {
			path := "latency." + k + ".value"
			if throughput {
				path = "throughput.median"
				if !valid {
					path = "diagnosticObservedThroughput.median"
				}
			} else if !valid {
				continue
			}
			value := evNumber(p, path)
			if !capacityFinite(value) {
				continue
			}
			y = max(y, value)
			count++
			series[i] = append(series[i], dot{studyEscape(p["id"]), rate, value, valid})
		}
	}
	if count == 0 {
		return "", nil
	}
	y *= 1.1
	var dots, out strings.Builder
	legend := []string{}
	for i, key := range keys {
		legend = append(legend, `<span style="color:`+colors[i]+`">● `+key+`</span>`)
		for _, d := range series[i] {
			fill, stroke := colors[i], colors[i]
			if !d.valid {
				fill, stroke = "white", "#758698"
			}
			if err := capacityPageTemplate.ExecuteTemplate(&dots, "dot", evidenceObject{
				"X": svgNumber(50 + 600*d.rate/x), "Y": svgNumber(220 - 180*d.value/y), "Fill": fill, "Stroke": stroke, "ID": d.id, "Label": key, "Rate": capacityNumber(d.rate), "Value": capacityNumber(d.value),
			}); err != nil {
				return "", err
			}
		}
	}
	err := capacityPageTemplate.ExecuteTemplate(&out, "plot", evidenceObject{"Label": label, "XMax": capacityNumber(x), "YMax": capacityNumber(y), "Unit": unit, "Dots": dots.String(), "Legend": strings.Join(legend, " · ")})
	if err != nil {
		return "", err
	}
	return "<div><h3>" + label + "</h3>" + out.String() + "</div>", nil
}

func capacityPointHTML(b *strings.Builder, raw json.RawMessage, p evidenceObject, confirmation bool) error {
	var rows strings.Builder
	arms, err := evView(raw).list("arms")
	if err != nil {
		return err
	}
	ok := 0
	for _, wire := range arms {
		arm := evDecode(wire)
		if arm["measurementValid"] == true {
			ok++
		}
		details := newGraphState()
		evView(wire).copyTo(details, "counts rates driver evidence slo")
		args := evidenceObject{"Run": studyEscape(arm["runId"]), "Block": studyEscape(arm["blockId"]), "Arm": studyEscape(arm["arm"]), "Status": studyEscape(arm["status"]), "Issues": capacityIssues(arm["issues"]),
			"Rate": capacityNumber(arm["correctCompletedInWindowPerSecond"]), "Count": capacityNumber(evAt(arm, "latency.count")), "Details": presetHTMLEscape.Replace(prettyReportJSON(details.wire()))}
		for _, q := range studyPercentiles {
			args[strings.ToUpper(q)] = capacityNumber(evAt(arm, "latency."+q+".value"))
		}
		if err = capacityPageTemplate.ExecuteTemplate(&rows, "arm", args); err != nil {
			return err
		}
	}
	valid, diagnostic, confirm, link := "未满足测量条件", "", "未独立确认", ""
	if p["measurementValid"] == true {
		valid = "完整有效观察"
	} else if value := evAt(p, "diagnosticObservedThroughput.median"); value != nil {
		diagnostic = "<br>诊断观察 " + capacityNumber(value) + "（无资格）"
	}
	if confirmation {
		confirm = studyEscape(p["confirmation"])
	}
	if p["status"] == "reverified" {
		id := asText(p["evidencePointId"])
		if id == "" {
			id = asText(p["id"])
		}
		link = `<br><a href="points/` + url.PathEscape(id) + `.json">独立重建 JSON</a>`
	}
	args := evidenceObject{"Rate": capacityNumber(p["ratePerSecond"]), "Status": studyEscape(p["status"]), "Valid": valid, "Issues": capacityIssues(p["issues"]), "Median": capacityNumber(evAt(p, "throughput.median")), "Low": capacityNumber(evAt(p, "throughput.minimum")), "High": capacityNumber(evAt(p, "throughput.maximum")),
		"Diagnostic": diagnostic, "Slo": studyEscape(p["slo"]), "Confirmation": confirm, "ValidArms": ok, "Count": p["expectedArms"], "Link": link, "Detail": "arms-" + studyEscape(p["id"]), "ID": studyEscape(p["id"]), "Arms": rows.String()}
	for _, q := range studyPercentiles {
		args[strings.ToUpper(q)] = capacityNumber(evAt(p, "latency."+q+".value"))
	}
	return capacityPageTemplate.ExecuteTemplate(b, "point", args)
}
func capacityHTML(report *graphState) ([]byte, error) {
	confirmation := reportInputString(report.get("phase")) == "confirmation"
	single := reportInputString(report.get("algorithm")) == "capacity-curves-v2-single-run"
	name := "points"
	if confirmation {
		name = "modePoints"
	}
	var visible, curves []json.RawMessage
	if err := json.Unmarshal(report.get(name), &visible); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(report.get("curves"), &curves); err != nil {
		return nil, err
	}
	ids := make([]string, len(visible))
	for i, v := range visible {
		ids[i] = reportInputString(evView(v)["id"])
	}
	var body strings.Builder
	for _, raw := range curves {
		curve := evDecode(raw)
		var rows strings.Builder
		points := []evidenceObject{}
		for i, id := range ids {
			if !slices.Contains(asList(curve["pointIds"]), any(id)) {
				continue
			}
			p := evDecode(visible[i])
			points = append(points, p)
			if err := capacityPointHTML(&rows, visible[i], p, confirmation); err != nil {
				return nil, err
			}
		}
		charts := ""
		for _, rate := range []bool{true, false} {
			chart, err := capacityDots(points, rate)
			if err != nil {
				return nil, err
			}
			charts += chart
		}
		plots := `<p class="muted">尚无可绘制数值，全部计划点与缺项保留在下表。</p>`
		if charts != "" {
			plots = `<div class="plots">` + charts + "</div>"
		}
		rateHeader, latencyHeader := "正确RPS 中位数 / 范围", "臂分位数的中位数 P50/P95/P99 ms"
		if single {
			rateHeader, latencyHeader = "单次观察正确RPS", "单次观察 P50/P95/P99 ms"
		}
		limits, selection := "独立确认结果与容量资格均未建立。", ""
		if confirmation {
			limits = "只使用新确认臂的模式内中位数；工程资格和SLO容量均未建立。"
			selection = "<details><summary>探索选点来源与全部邻点</summary>" + studyPre(evView(raw)["selection"]) + "</details>"
		}
		args := evidenceObject{"Search": studyEscape(strings.ToLower(asText(curve["caseId"]) + " " + asText(curve["mode"]))), "Case": studyEscape(curve["caseId"]), "Mode": studyEscape(curve["mode"]), "Rate": capacityNumber(evAt(curve, "highestObserved.correctRequestsPerSecond")), "Status": studyEscape(evAt(curve, "highestObserved.status")), "Limits": limits, "Selection": selection, "Plots": plots, "RateHeader": rateHeader, "LatencyHeader": latencyHeader, "Rows": rows.String()}
		if err := capacityPageTemplate.ExecuteTemplate(&body, "curve", args); err != nil {
			return nil, err
		}
	}
	title, header := "容量探索曲线", "容量探索：正确吞吐—延迟曲线"
	criteria, limits := "任务完成不能代替证据有效性，探索最高点保持 unconfirmed。", "driver 余量、warmup 稳定性、观测成本和独立确认均未验收；没有 study-wide 统计认证或 SLO 容量结论。"
	if confirmation {
		title, header = "容量独立确认", "容量独立确认：逐模式正确吞吐与延迟"
		criteria, limits = "任务完成不能代替独立证据。A/A使用全部8臂，A/B按实际模式各4臂，来源未知或缺臂不能确认。", "仅描述新的独立复测观察值，失败不回填探索值；driver余量、warmup稳定性、观测成本、工程资格、统计认证及SLO容量仍未验收。"
	}
	var out bytes.Buffer
	err := capacityPageTemplate.ExecuteTemplate(&out, "page", evidenceObject{"Title": title, "Heading": header, "Valid": string(report.get("validPoints")), "Count": string(report.get("plannedPoints")), "Arms": string(report.get("expectedArms")), "Criteria": criteria, "Limits": limits, "Plan": escapedReportValue(report.get("planDigest"), "—"), "Curves": body.String()})
	return out.Bytes(), err
}
