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
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

type chartMetric struct{ ID, Label, Unit, Direction string }
type chartGroup struct{ ID, Label, Color string }
type chartWindow struct {
	StartMs, EndMs float64
	P50, P95       *float64
	Samples        int
	Counts         struct{ Errors, Dropped int }
}
type chartPhase struct {
	Name       string
	DurationMs float64
	Policy     struct{ WindowMs, MinimumRequestsPerWindow int }
	Windows    []chartWindow
}
type chartRun struct {
	Diagnostics                     runDetails
	AdmittedPerSecond               *float64
	WireBodyBytes, DecodedBodyBytes comparisonQuantiles
	comparisonRun
	ID, InputID string
	Round       json.RawMessage
	Correct     float64
	Issues      []string
	Events      []reportEvent
	Windows     []chartPhase
}
type chartMeasurements struct {
	Missing  int
	Present  bool `json:"presentInProfile"`
	ID       string
	Expected int
	Metrics  map[string]comparisonStat
	Runs     []chartRun
}
type chartLoad struct {
	Model                      string
	RatePerSecond, Concurrency *float64
}
type chartConfig struct {
	Load chartLoad
	raw  json.RawMessage
}

func (c *chartConfig) UnmarshalJSON(raw []byte) error {
	type wire chartConfig
	if err := json.Unmarshal(raw, (*wire)(c)); err != nil {
		return err
	}
	c.raw = append(c.raw[:0], raw...)
	return nil
}

type chartCell struct {
	ID, CaseID, LoadID, Fingerprint, Alignment string
	Config                                     chartConfig
	Groups                                     []chartMeasurements
}
type chartCurveGroup struct {
	ID    string `json:"id"`
	Cells []int  `json:"cells"`
}

func chartNum(x float64) string {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return "—"
	}
	return strings.TrimSuffix(strings.TrimRight(svgFixed(x, 3), "0"), ".")
}
func chartShort(s string, maxWidth int) string {
	width := 0
	for index, r := range s {
		width++
		if r > 255 {
			width++
		}
		if width > maxWidth {
			return s[:index] + "…"
		}
	}
	return s
}
func chartText(x, y float64, value string, size int, color, anchor string) string {
	return fmt.Sprintf(`<text x="%s" y="%s" font-size="%d" fill="%s" text-anchor="%s">%s</text>`, svgNumber(x), svgNumber(y), size, color, anchor, svgEscape.Replace(value))
}

const chartInk = "#24394f"
const chartMuted = "#63758b"

func chartFrame(title, subtitle, body string, height int, footer string) string {
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 960 %d" width="960" height="%d" role="img"><title>%s</title><desc>%s</desc><rect width="960" height="%d" fill="white"/><g font-family="system-ui,-apple-system,'PingFang SC','Noto Sans CJK SC',sans-serif">%s%s%s%s</g></svg>`,
		height, height, svgEscape.Replace(title), svgEscape.Replace(subtitle+"; "+footer), height,
		chartText(26, 36, chartShort(title, 78), 23, chartInk, "start"), chartText(26, 64, chartShort(subtitle, 125), 14, chartMuted, "start"), body, chartText(26, float64(height-18), chartShort(footer, 132), 13, chartMuted, "start"))
}
func chartValue(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}
func chartWarning(g chartMeasurements) bool {
	for _, r := range g.Runs {
		if len(r.Issues) > 0 || len(r.Events) > 0 {
			return true
		}
	}
	return false
}
func barChart(groups []chartGroup, c chartCell, m chartMetric, baseline *string) string {
	delta := baseline != nil
	var base comparisonStat
	var baseExpected int
	var baseLabel string
	if delta {
		for i, g := range c.Groups {
			if g.ID == *baseline {
				base = g.Metrics[m.ID]
				baseExpected = g.Expected
				baseLabel = groups[i].Label
				break
			}
		}
	}
	values := make([]*float64, len(c.Groups))
	bound := 1.0
	offered := c.Config.Load.RatePerSecond
	if delta || m.ID != "throughput" || c.Config.Load.Model != "open" {
		offered = nil
	}
	for i, g := range c.Groups {
		s := g.Metrics[m.ID]
		if delta {
			if chartValue(base.Median) > 0 && s.Median != nil && base.Count == max(base.Total, baseExpected) && s.Count >= max(s.Total, g.Expected) {
				diff := (*s.Median / *base.Median - 1) * 100
				values[i] = &diff
				bound = math.Max(bound, math.Abs(diff))
			}
		} else {
			values[i] = s.Median
			bound = math.Max(bound, math.Abs(chartValue(s.Max)))
		}
	}
	bound = math.Max(bound, chartValue(offered)) * 1.08
	scale := func(v float64) float64 {
		if delta {
			return 490 + float64(v/bound*260)
		}
		return 230 + float64(v/bound*520)
	}
	height := 148 + len(groups)*64
	var body strings.Builder
	for i := 0; i <= 4; i++ {
		v := float64(i) * bound / 4
		if delta {
			v = -bound + float64(i)*bound/2
		}
		x := scale(v)
		fmt.Fprintf(&body, `<line x1="%s" x2="%s" y1="90" y2="%d" stroke="#e2e9f1"/>`, svgNumber(x), svgNumber(x), height-65)
		body.WriteString(chartText(x, float64(height-43), chartNum(v), 12, chartMuted, "middle"))
	}
	if offered != nil {
		x := scale(*offered)
		fmt.Fprintf(&body, `<line x1="%s" x2="%s" y1="87" y2="%d" stroke="#63758b" stroke-dasharray="4 4"/>`, svgNumber(x), svgNumber(x), height-65)
		body.WriteString(chartText(x, 84, "设定 "+chartNum(*offered), 12, chartMuted, "middle"))
	}
	for i, g := range c.Groups {
		style := groups[i]
		style.Color = svgEscape.Replace(style.Color)
		s := g.Metrics[m.ID]
		val := values[i]
		y := 115 + i*64
		partial := s.Count < max(s.Total, g.Expected)
		bad := chartWarning(g) || partial || len(g.Runs) == 0
		body.WriteString(chartText(214, float64(y+5), chartShort(style.Label, 23), 16, chartInk, "end"))
		label := "N/A"
		if val != nil {
			x := scale(*val)
			start, width := 230.0, x-230
			if delta {
				start, width = math.Min(scale(0), x), math.Abs(x-scale(0))
			}
			warning := ""
			if bad {
				warning = ` stroke="#b76e15" stroke-width="2"`
			}
			fmt.Fprintf(&body, `<rect x="%s" y="%d" width="%s" height="26" fill="%s"%s/>`, svgNumber(start), y-13, svgNumber(width), style.Color, warning)
			if !delta {
				lo, hi := svgNumber(scale(chartValue(s.Min))), svgNumber(scale(chartValue(s.Max)))
				fmt.Fprintf(&body, `<path d="M%s,%dH%sM%s,%dV%dM%s,%dV%d" stroke="#34495d" fill="none"/>`, lo, y, hi, lo, y-7, y+7, hi, y-7, y+7)
				for _, v := range s.Values {
					if v != nil {
						fmt.Fprintf(&body, `<circle cx="%s" cy="%d" r="3" fill="white" stroke="#34495d"/>`, svgNumber(scale(*v)), y)
					}
				}
			}
			label = chartNum(*val)
			if delta {
				if *val > 0 {
					label = "+" + label
				}
				label += "%"
			}
			if bad {
				label += " ⚠"
			}
		}
		body.WriteString(chartText(918, float64(y+5), label, 17, chartInk, "end"))
		expected := strconv.Itoa(g.Expected)
		if g.Expected == 0 {
			expected = "缺失"
		}
		note := fmt.Sprintf("运行 %d/%s · 有值 %d", len(g.Runs), expected, s.Count)
		if partial {
			note += " · 含缺失/样本不足"
		}
		body.WriteString(chartText(230, float64(y+30), note, 12, chartMuted, "start"))
	}
	title := c.CaseID + " / " + c.LoadID + " · " + m.Label
	subtitle := m.Unit + " · " + m.Direction + " · 描述性结果"
	footer := "柱：运行级中位数；细线：最小–最大；点：逐次记录。范围线不是置信区间。"
	if delta {
		title += "变化"
		subtitle = "相对 " + baseLabel + " · (候选/基线−1)×100% · " + m.Direction
		footer = "⚠ 保留质量/事件/缺项标记；数值差异不表示统计显著。"
	}
	return chartFrame(title, subtitle, body.String(), height, footer)
}

func windowChart(c chartCell, r chartRun, p chartPhase) string {
	maximum := 1.0
	for _, w := range p.Windows {
		maximum = math.Max(maximum, math.Max(chartValue(w.P50), chartValue(w.P95)))
	}
	var body strings.Builder
	for i := 0; i < 5; i++ {
		y := 95 + i*35
		fmt.Fprintf(&body, `<line x1="70" x2="900" y1="%d" y2="%d" stroke="#e2e9f1"/>`, y, y)
		body.WriteString(chartText(60, float64(y+5), chartNum(maximum*(1-float64(i)/4)), 12, chartMuted, "end"))
	}
	hasP50 := false
	for i, color := range []string{"#2878c5", "#df8925"} {
		var previous string
		for _, w := range p.Windows {
			value := w.P95
			if i == 0 {
				value = w.P50
				if value != nil {
					hasP50 = true
				}
			}
			if value == nil {
				previous = ""
				continue
			}
			x := svgNumber(70 + float64((w.StartMs+w.EndMs)/2/p.DurationMs*830))
			y := svgNumber(235 - float64(*value/maximum*140))
			if previous != "" {
				fmt.Fprintf(&body, `<path d="M%sL%s,%s" fill="none" stroke="%s" stroke-width="2"/>`, previous, x, y, color)
			}
			fmt.Fprintf(&body, `<circle cx="%s" cy="%s" r="3" fill="%s"><title>%s–%sms / n=%d; 错误=%d, 未发送=%d</title></circle>`, x, y, color, svgNumber(w.StartMs), svgNumber(w.EndMs), w.Samples, w.Counts.Errors, w.Counts.Dropped)
			previous = x + "," + y
		}
	}
	body.WriteString(chartText(70, 261, "0 s", 13, chartMuted, "start") + chartText(900, 261, chartNum(p.DurationMs/1000)+" s", 13, chartMuted, "end"))
	if !hasP50 {
		body.WriteString(chartText(480, 167, "此窗口样本不足，未绘制分位数", 18, "#8a641f", "middle"))
	}
	return chartFrame(c.CaseID+" / "+c.LoadID+" · "+p.Name+" 时间窗", r.InputID+"/"+r.ID+" · P50 蓝 / P95 橙 · 响应 ms", body.String(), 330, fmt.Sprintf("窗宽 %dms，最少 %d 样本；unknown 留空。固定预热不证明稳态。", p.Policy.WindowMs, p.Policy.MinimumRequestsPerWindow))
}

func loadCurve(groups []chartGroup, cells []chartCell, indices []int) string {
	maxX, maxY := 1.0, 1.0
	type observation struct {
		load, throughput, p50 float64
		name                  string
		warning               bool
	}
	byGroup := make([][]observation, len(groups))
	for _, ci := range indices {
		c := cells[ci]
		load := c.Config.Load.RatePerSecond
		if load == nil {
			load = c.Config.Load.Concurrency
		}
		for j, g := range c.Groups {
			x, y := g.Metrics["throughput"].Median, g.Metrics["p50"].Median
			if x == nil || y == nil {
				continue
			}
			byGroup[j] = append(byGroup[j], observation{chartValue(load), *x, *y, c.LoadID, chartWarning(g)})
			maxX = math.Max(maxX, *x)
			maxY = math.Max(maxY, *y)
		}
	}
	maxX *= 1.1
	maxY *= 1.1
	var body strings.Builder
	for i := 0; i <= 4; i++ {
		x, y := 85+i*200, 295-i*48
		fmt.Fprintf(&body, `<line x1="85" x2="885" y1="%d" y2="%d" stroke="#e2e9f1"/>`, y, y)
		body.WriteString(chartText(float64(x), 320, chartNum(maxX*float64(i)/4), 12, chartMuted, "middle") + chartText(73, float64(y+5), chartNum(maxY*float64(i)/4), 12, chartMuted, "end"))
	}
	for j, rows := range byGroup {
		g := groups[j]
		g.Color = svgEscape.Replace(g.Color)
		sort.SliceStable(rows, func(a, b int) bool { return rows[a].load < rows[b].load })
		previous := ""
		for _, row := range rows {
			x := svgNumber(85 + float64(row.throughput/maxX*800))
			y := svgNumber(295 - float64(row.p50/maxY*192))
			if previous != "" {
				fmt.Fprintf(&body, `<path d="M%sL%s,%s" fill="none" stroke="%s" stroke-width="2"/>`, previous, x, y, g.Color)
			}
			stroke := g.Color
			if row.warning {
				stroke = "#b76e15"
			}
			fmt.Fprintf(&body, `<circle cx="%s" cy="%s" r="5" fill="%s" stroke="%s"><title>%s</title></circle>`, x, y, g.Color, stroke, svgEscape.Replace(g.Label+" / "+row.name+": "+chartNum(row.throughput)+" 次/s, "+chartNum(row.p50)+"ms"))
			previous = x + "," + y
		}
	}
	for i, g := range groups {
		body.WriteString(chartText(float64(85+i%3*280), float64(350+i/3*24), chartShort(g.Label, 35), 14, g.Color, "start"))
	}
	return chartFrame(cells[indices[0]].CaseID+" · 吞吐—延迟观察点", "横轴：正确完成 次/s；纵轴：响应 P50 ms；按设定负载顺序连接", body.String(), 395+((len(groups)+2)/3-1)*24, "仅连接已测负载点；单次观察、轮次中位数和错误均保留，不推断峰值容量或 SLO。")
}
func comparisonBar(r io.Reader, w io.Writer) error {
	var req struct {
		Groups   []chartGroup
		Cell     chartCell
		Metric   chartMetric
		Baseline *string
	}
	if err := json.NewDecoder(r).Decode(&req); err != nil {
		return err
	}
	styles := make(map[string]chartGroup, len(req.Groups))
	for _, g := range req.Groups {
		styles[g.ID] = g
	}
	ordered := make([]chartGroup, len(req.Cell.Groups))
	for i, g := range req.Cell.Groups {
		style, ok := styles[g.ID]
		if !ok {
			return fmt.Errorf("unknown chart group")
		}
		ordered[i] = style
	}
	return json.NewEncoder(w).Encode(barChart(ordered, req.Cell, req.Metric, req.Baseline))
}
