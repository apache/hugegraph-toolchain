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
	"math"
	"math/big"
	"sort"
	"strings"
)

type curvePoint struct {
	RetestStatus        string `json:"-"`
	Stage               string
	Concurrency, Repeat int
	Goodput             float64
	Issues              []string
}
type curveCase struct {
	CaseID string
	Rows   []curvePoint
}

var svgEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;")

// SVG titles, coordinates and labels are visible in historical offline reports.
// encoding/json uses ECMAScript's shortest decimal/exponent spelling.
func svgNumber(x float64) string {
	if x == 0 {
		return "0"
	}
	b, _ := json.Marshal(x)
	return string(b)
}

// JavaScript toFixed(1) rounds exact half-way values upward for nonnegative
// axis marks. Decimal formatting in Go would round those ties to even.
func svgTenths(x float64) string { return svgFixed(x, 1) }

func svgFixed(x float64, digits int) string {
	if math.Abs(x) >= 1e21 {
		return svgNumber(x)
	}
	scale := int64(1)
	for range digits {
		scale *= 10
	}
	v := new(big.Rat).SetFloat64(math.Abs(x))
	v.Mul(v, big.NewRat(scale, 1))
	v.Add(v, big.NewRat(1, 2))
	rounded := new(big.Int).Quo(v.Num(), v.Denom())
	whole, decimal := new(big.Int), new(big.Int)
	whole.QuoRem(rounded, big.NewInt(scale), decimal)
	sign := ""
	if x < 0 {
		sign = "-"
	}
	return sign + whole.String() + "." + fmt.Sprintf("%0*d", digits, decimal.Int64())
}

func concurrencySVG(title, preset string, c curveCase) string {
	maxX, maxY := 1, 1.0
	for _, row := range c.Rows {
		maxX = max(maxX, row.Concurrency)
		maxY = math.Max(maxY, row.Goodput)
	}
	px := func(x int) string { return svgNumber(70 + 620*float64(x)/float64(maxX)) }
	py := func(y float64) float64 { return 245 - 190*y/maxY }
	var svg strings.Builder
	label := svgEscape.Replace(c.CaseID)
	fmt.Fprintf(&svg, `<svg xmlns="http://www.w3.org/2000/svg" width="760" height="300" viewBox="0 0 760 300"><title>%s %s / %s</title><rect width="760" height="300" fill="white"/><g font-family="sans-serif" font-size="13" fill="#24334b"><text x="30" y="26">%s / correct throughput (req/s)</text><path d="M70 45V245H700" fill="none" stroke="#8995a5"/>`, svgEscape.Replace(title), svgEscape.Replace(preset), label, label)
	for i := 0; i < 5; i++ {
		tick := float64(i) / 4 * maxY
		y := py(tick)
		fmt.Fprintf(&svg, `<text x="8" y="%s">%s</text><path d="M70 %sH700" stroke="#edf0f5"/>`, svgNumber(y+4), svgTenths(tick), svgNumber(y))
	}
	seen := map[int]bool{}
	for _, r := range c.Rows {
		if !seen[r.Concurrency] {
			fmt.Fprintf(&svg, `<text x="%s" y="267">%d</text>`, px(r.Concurrency), r.Concurrency)
			seen[r.Concurrency] = true
		}
	}
	svg.WriteString(`<text x="300" y="289">concurrency</text>`)
	for i, stage := range []string{"exploration", "confirmation"} {
		color, radius := "#2878c5", 3
		if i == 1 {
			color, radius = "#0a9484", 5
		}
		fmt.Fprintf(&svg, `<text x="%d" y="26" fill="%s">%s</text>`, 420+i*150, color, stage)
		var rows []curvePoint
		for _, r := range c.Rows {
			if r.Stage == stage {
				rows = append(rows, r)
			}
		}
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Concurrency < rows[j].Concurrency })
		if i == 0 {
			points := make([]string, len(rows))
			for j, r := range rows {
				points[j] = px(r.Concurrency) + "," + svgNumber(py(r.Goodput))
			}
			fmt.Fprintf(&svg, `<polyline points="%s" fill="none" stroke="%s"/>`, strings.Join(points, " "), color)
		}
		for _, r := range rows {
			fill := color
			if r.RetestStatus == "conditional" {
				fill = "#ba6800"
			} else if r.RetestStatus == "unusable" || len(r.Issues) > 0 {
				fill = "#d64b54"
			}
			fmt.Fprintf(&svg, `<circle cx="%s" cy="%s" r="%d" fill="%s"><title>%s c=%d repeat=%d goodput=%s issues=%s</title></circle>`, px(r.Concurrency), svgNumber(py(r.Goodput)), radius, fill, stage, r.Concurrency, r.Repeat, svgNumber(r.Goodput), svgEscape.Replace(strings.Join(r.Issues, ",")))
		}
	}
	svg.WriteString("</g></svg>")
	return svg.String()
}
