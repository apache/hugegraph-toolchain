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
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"text/template"
)

//go:embed comparison_page.html.tmpl
var comparisonPageSource string
var comparisonPage = template.Must(template.New("comparison").Parse(comparisonPageSource))

type reportPhaseDetails struct {
	Name                             string
	StatusCounts, Outcomes, Examples json.RawMessage
	Failed, Sent, Dropped, Scheduled json.RawMessage
	Scheduling                       struct{ PhaseBoundary, MaxStartDelay, Unresolved json.RawMessage }
	ResourceSignals                  struct{ AverageCpuCores, CpuFractionOfDeclaredQuota, ThrottledUsec, MaxRssKiB *float64 }
}
type runDetails struct{ Phases []reportPhaseDetails }

// Use only the measurement window. Dropped arrivals have no HTTP response and
// are never part of the denominator. A missing status map cannot prove zero 503s.
type deliveryStats struct {
	counts map[string]int64
	rate   *float64
}

func (d runDetails) delivery(sent float64) deliveryStats {
	for _, phase := range d.Phases {
		if phase.Name != "measurement" {
			continue
		}
		return deliveryFromCounts(phase.StatusCounts, sent)
	}
	return deliveryStats{}
}

func deliveryFromCounts(raw json.RawMessage, sent float64) deliveryStats {
	var counts map[string]int64
	if json.Unmarshal(raw, &counts) != nil || counts == nil {
		return deliveryStats{}
	}
	remaining := sent
	for code, n := range counts {
		v, err := strconv.Atoi(code)
		if err != nil || len(code) != 3 || v < 100 || v > 599 || n < 0 || float64(n) > remaining {
			return deliveryStats{}
		}
		remaining -= float64(n)
	}
	return deliveryStats{counts, percentage(float64(counts["503"]), sent)}
}

func (d deliveryStats) statuses() string {
	keys := make([]string, 0, len(d.counts))
	for code, n := range d.counts {
		keys = append(keys, code+" × "+strconv.FormatInt(n, 10))
	}
	sort.Strings(keys)
	return strings.Join(keys, " · ")
}

func (d deliveryStats) percent() string {
	if d.rate == nil {
		return "—"
	}
	return chartNum(*d.rate) + "%"
}

type reportPageData struct {
	Title, Version, Build, State, Cards, Legend, Metadata, Cases, Loads, Metrics, Baselines, Body, BaselineJSON string
}

func prettyReportJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "—"
	}
	var b bytes.Buffer
	_ = json.Indent(&b, raw, "", "  ")
	return b.String()
}
func nullableMetric(x *float64) string {
	if x == nil {
		return "—"
	}
	return chartNum(*x)
}
func escapedCount(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "undefined"
	}
	return svgEscape.Replace(string(raw))
}
func rawLabel(raw json.RawMessage, fallback string) string {
	if len(raw) == 0 || string(raw) == "null" {
		return fallback
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	return string(raw)
}
func optionSelect(id string, items [][2]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<select id="%s">`, id)
	for _, item := range items {
		fmt.Fprintf(&b, `<option value="%s">%s</option>`, svgEscape.Replace(item[0]), svgEscape.Replace(item[1]))
	}
	b.WriteString("</select>")
	return b.String()
}

type viewCounts struct{ sent, correct, failed, dropped, late float64 }

func (c *viewCounts) add(r chartRun) {
	c.sent += r.Sent
	c.correct += r.Correct
	c.failed += r.Failed
	c.dropped += r.Dropped
	c.late += r.Late
}
func detailRow(b *strings.Builder, label string, r chartRun) {
	esc := svgEscape.Replace
	p99 := ""
	if r.CorrectResponseMs.Count < 1000 {
		p99 = " ⚠ P99样本不足"
	}
	reasons := strings.Join(r.Issues, ", ")
	if reasons == "" {
		reasons = "无原质量标记"
	}
	d := r.Diagnostics.delivery(r.Sent)
	fmt.Fprintf(b, `<tr><td>%s<br>%s<br>%s</td><td>%s / %s / %s</td><td>%s / %s / %s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s / %s / %s%s</td><td>%s / %s</td><td>%s`, esc(label), esc(rawLabel(r.Round, "独立轮次未声明")), esc(r.InputID+"/"+r.ID), svgNumber(r.Scheduled), svgNumber(r.Sent), svgNumber(r.Correct), svgNumber(r.Failed), svgNumber(r.Dropped), svgNumber(r.Late), nullableMetric(r.CorrectCompletedInWindowPerSecond), nullableMetric(r.AdmittedPerSecond), d.percent(), esc(d.statuses()), nullableMetric(r.CorrectResponseMs.P50), nullableMetric(r.CorrectResponseMs.P95), nullableMetric(r.CorrectResponseMs.P99), p99, nullableMetric(r.WireBodyBytes.P50), nullableMetric(r.DecodedBodyBytes.P50), esc(reasons))
	for _, e := range r.Events {
		kind := "备注"
		if e.Kind != nil {
			kind = *e.Kind
		}
		fmt.Fprintf(b, `<p class="warning">%s: %s<br><small>%s</small></p>`, esc(kind), esc(e.Message), esc(e.Association))
	}
	b.WriteString("</td></tr>")
}
func detailPhase(b *strings.Builder, p reportPhaseDetails) {
	esc := svgEscape.Replace
	show := func(raw json.RawMessage) string {
		if len(raw) == 0 {
			return "—"
		}
		return esc(string(raw))
	}
	quota := "—"
	if p.ResourceSignals.CpuFractionOfDeclaredQuota != nil {
		quota = chartNum(*p.ResourceSignals.CpuFractionOfDeclaredQuota * 100)
	}
	fmt.Fprintf(b, `<p><b>%s</b>：HTTP %s；outcome %s；错误 %s/%s；未发送 %s/%s。阶段边界漏发 %s，超过启动延迟 %s，原因未定 %s（原因可重叠）。</p><p>驱动平均 %s 核；配额占比 %s%%；节流 %s μs；RSS %s KiB。单次迟到不直接表述为持续过载。</p><pre>%s</pre>`,
		esc(p.Name), show(p.StatusCounts), show(p.Outcomes), escapedCount(p.Failed), escapedCount(p.Sent), escapedCount(p.Dropped), escapedCount(p.Scheduled), escapedCount(p.Scheduling.PhaseBoundary), escapedCount(p.Scheduling.MaxStartDelay), escapedCount(p.Scheduling.Unresolved), nullableMetric(p.ResourceSignals.AverageCpuCores), quota, nullableMetric(p.ResourceSignals.ThrottledUsec), nullableMetric(p.ResourceSignals.MaxRssKiB), esc(prettyReportJSON(p.Examples)))
}
func (v comparisonView) cellHTML(body *strings.Builder, files *comparisonFiles, c chartCell, metrics []chartMetric, total *viewCounts) {
	esc := svgEscape.Replace
	warning := c.Alignment != "matched-workload"
	for _, g := range c.Groups {
		if g.Missing != 0 || len(g.Runs) == 0 || chartWarning(g) {
			warning = true
		}
	}
	class, note := "muted", "已记录指标；性能资格待校准。"
	if warning {
		class, note = "warning", "⚠ 含质量问题、事件或缺项；原值全部保留。"
	}
	extra := ""
	if c.Alignment == "different-settings" {
		extra = "同名单元的设置不同，已拆开呈现。"
	}
	fmt.Fprintf(body, `<section class="cell" data-case="%s" data-load="%s"><h2>%s <small>%s · %s</small></h2><p class="%s">%s %s</p>`, esc(c.CaseID), esc(c.LoadID), esc(c.CaseID), esc(c.LoadID), esc(c.Fingerprint[:min(8, len(c.Fingerprint))]), class, note, extra)
	for j, g := range c.Groups {
		for _, r := range g.Runs {
			d := r.Diagnostics.delivery(r.Sent)
			if d.counts["503"] > 0 {
				fmt.Fprintf(body, `<p class="warning"><b>过载信号 · HTTP 503</b>　%s · %s　正确 %s/s · 发送 %s/s · 拒绝 %d/%s (%s) · %s</p>`,
					esc(v.Groups[j].Label), esc(r.InputID+"/"+r.ID), nullableMetric(r.CorrectCompletedInWindowPerSecond), nullableMetric(r.AdmittedPerSecond), d.counts["503"], svgNumber(r.Sent), d.percent(), esc(d.statuses()))
			}
		}
	}
	body.WriteString(`<div class="plots">`)
	for _, m := range metrics {
		key := c.ID + "-" + m.ID
		attr := `data-metric="` + esc(m.ID) + `"`
		files.figure(body, key, barChart(v.Groups, c, m, nil), attr)
		if len(v.Groups) > 1 {
			for _, g := range v.Groups {
				files.figure(body, key+"-vs-"+g.ID, barChart(v.Groups, c, m, &g.ID), attr+` data-baseline="`+esc(g.ID)+`"`)
			}
		}
	}
	body.WriteString(`</div><p class="quality">`)
	for j, g := range c.Groups {
		if j > 0 {
			body.WriteString("　|　")
		}
		var count viewCounts
		for _, r := range g.Runs {
			count.add(r)
			total.add(r)
		}
		fmt.Fprintf(body, "%s：正确 %s/%s · 错误 %s · 未发 %s · 迟到 %s", esc(v.Groups[j].Label), svgNumber(count.correct), svgNumber(count.sent), svgNumber(count.failed), svgNumber(count.dropped), svgNumber(count.late))
	}
	body.WriteString(`</p><details><summary>逐次指标、计数、原因与事件</summary><div class="table"><table><thead><tr><th>组 / 轮次 / 运行</th><th>计划 / 发送 / 正确</th><th>失败 / 未发 / 迟到</th><th>正确/s</th><th>发送/s</th><th>503 / 发送</th><th>HTTP 状态</th><th>正确响应 P50 / P95 / P99 ms</th><th>wire / decoded P50 B</th><th>质量 / 事件</th></tr></thead><tbody>`)
	for j, g := range c.Groups {
		label := v.Groups[j].Label
		if len(g.Runs) == 0 {
			fmt.Fprintf(body, `<tr><td>%s</td><td colspan="9">缺失，无填充值</td></tr>`, esc(label))
		}
		for _, r := range g.Runs {
			detailRow(body, label, r)
		}
	}
	body.WriteString("</tbody></table></div>")
	for _, g := range c.Groups {
		for _, r := range g.Runs {
			fmt.Fprintf(body, `<details><summary>%s · 状态码 / 调度 / 资源原因</summary>`, esc(r.InputID+"/"+r.ID))
			for _, p := range r.Diagnostics.Phases {
				detailPhase(body, p)
			}
			for _, p := range r.Windows {
				files.figure(body, c.ID+"-"+r.InputID+"-"+r.ID+"-"+p.Name, windowChart(c, r, p), "")
			}
			body.WriteString("</details>")
		}
	}
	fmt.Fprintf(body, `<details><summary>对齐设置</summary><pre>%s</pre></details></details></section>`, esc(prettyReportJSON(c.Config.raw)))
}

func (v comparisonView) html(files *comparisonFiles, metrics []chartMetric, curves []chartCurveGroup, metadata json.RawMessage) (string, error) {
	esc := svgEscape.Replace
	var body, cards, legend strings.Builder
	cases, loads := [][2]string{{"", "全部"}}, [][2]string{{"", "全部"}}
	seenCase, seenLoad := map[string]bool{}, map[string]bool{}
	var total viewCounts
	for _, c := range v.Cells {
		v.cellHTML(&body, files, c, metrics, &total)
		if !seenCase[c.CaseID] {
			cases = append(cases, [2]string{c.CaseID, c.CaseID})
			seenCase[c.CaseID] = true
		}
		if !seenLoad[c.LoadID] {
			loads = append(loads, [2]string{c.LoadID, c.LoadID})
			seenLoad[c.LoadID] = true
		}
	}
	for _, curve := range curves {
		c := v.Cells[curve.Cells[0]]
		fmt.Fprintf(&body, `<section class="curve" data-case="%s"><h2>%s · 负载观察</h2>`, esc(c.CaseID), esc(c.CaseID))
		files.figure(&body, "curve-"+curve.ID, loadCurve(v.Groups, v.Cells, curve.Cells), "")
		body.WriteString("</section>")
	}
	for _, card := range [][2]string{{"输入", strconv.Itoa(len(v.Inputs))}, {"对齐单元", strconv.Itoa(len(v.Cells))}, {"正确测量", svgNumber(total.correct)}, {"失败", svgNumber(total.failed)}, {"未发送", svgNumber(total.dropped)}} {
		fmt.Fprintf(&cards, `<div class="card">%s<b>%s</b></div>`, card[0], card[1])
	}
	var metricOpts, baseOpts [][2]string
	for _, m := range metrics {
		metricOpts = append(metricOpts, [2]string{m.ID, m.Label})
	}
	for _, g := range v.Groups {
		fmt.Fprintf(&legend, `<span style="color:%s">● %s</span>`, esc(g.Color), esc(g.Label))
		baseOpts = append(baseOpts, [2]string{g.ID, g.Label})
	}
	data := reportPageData{Title: esc(v.Title), Version: esc(v.Reporter.Version), Build: esc(v.Reporter.BuildID[:min(len(v.Reporter.BuildID), 23)]), State: esc(v.Reporter.State), Cards: cards.String(), Legend: legend.String(), Metadata: esc(prettyReportJSON(metadata)),
		Cases: optionSelect("case", cases), Loads: optionSelect("load", loads), Metrics: optionSelect("metric", metricOpts), Baselines: optionSelect("baseline", baseOpts), Body: body.String(), BaselineJSON: strings.ReplaceAll(string(v.Baseline), "<", `\u003c`)}
	var out strings.Builder
	err := comparisonPage.Execute(&out, data)
	return out.String(), err
}
