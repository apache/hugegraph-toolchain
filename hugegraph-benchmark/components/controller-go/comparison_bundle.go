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
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type comparisonView struct {
	Title    string
	Baseline json.RawMessage
	Reporter struct{ Version, BuildID, State string }
	Groups   []chartGroup
	Cells    []chartCell
	Inputs   []json.RawMessage
}

//go:embed comparison-contract.json
var reportContractJSON []byte
var reportContract = func() (c struct {
	MaxCells, MaxRuns, MaxWindows, MaxCharts, MaxBytes int
	Metrics                                            []chartMetric
	Colors                                             []string
	Definitions                                        json.RawMessage
}) {
	if err := json.Unmarshal(reportContractJSON, &c); err != nil {
		panic(err)
	}
	if len(c.Metrics) != metricCount {
		panic("invalid comparison metric catalog")
	}
	return
}()

type comparisonFiles struct {
	charts  [][2]string
	indices map[string]int
}

func (files *comparisonFiles) figure(b *strings.Builder, id, svg, attributes string) {
	name := "charts/" + id + ".svg"
	if index, ok := files.indices[name]; ok {
		files.charts[index][1] = svg
	} else {
		files.indices[name] = len(files.charts)
		files.charts = append(files.charts, [2]string{name, svg})
	}
	safe := svgEscape.Replace(id) + ".svg"
	fmt.Fprintf(b, `<figure %s><div class="export"><a href="charts/%s" download="%s" data-export="%s">导出此图 SVG</a></div>%s</figure>`, attributes, safe, safe, safe, svg)
}

type reportFault struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

func (v comparisonView) limits() *reportFault {
	bars := len(reportContract.Metrics)
	if len(v.Groups) > 1 {
		bars *= 1 + len(v.Groups)
	}
	charts := len(v.Cells) * (bars + 1)
	runs, windows := 0, 0
	for _, c := range v.Cells {
		for _, g := range c.Groups {
			runs += len(g.Runs)
			for _, r := range g.Runs {
				charts += len(r.Windows)
				for _, p := range r.Windows {
					windows += len(p.Windows)
				}
			}
		}
	}
	if len(v.Cells) > reportContract.MaxCells || runs > reportContract.MaxRuns || windows > reportContract.MaxWindows || charts > reportContract.MaxCharts {
		return &reportFault{Code: "REPORT_TOO_LARGE", Message: fmt.Sprintf("Report exceeds %d cells, %d runs, %d windows or %d charts; split inputs", reportContract.MaxCells, reportContract.MaxRuns, reportContract.MaxWindows, reportContract.MaxCharts)}
	}
	return nil
}

type alignmentGroup struct {
	ID       string `json:"id"`
	Present  bool   `json:"presentInProfile"`
	Expected int    `json:"expected"`
	Verified int    `json:"verified"`
	Missing  int    `json:"missing"`
}
type alignmentCell struct {
	CaseID      string           `json:"caseId"`
	LoadID      string           `json:"loadId"`
	Fingerprint string           `json:"fingerprint"`
	Status      string           `json:"status"`
	Groups      []alignmentGroup `json:"groups"`
}
type comparisonHeader struct {
	PerformanceAccepted bool            `json:"performanceAccepted"`
	ChangedFactors      json.RawMessage `json:"changedFactors,omitempty"`
	Environment         json.RawMessage `json:"environment,omitempty"`
	Inputs              json.RawMessage `json:"inputs,omitempty"`
	Events              json.RawMessage `json:"events,omitempty"`
}

func renderComparison(viewRaw json.RawMessage, curves []chartCurveGroup) ([][2]string, *reportFault, error) {
	var v comparisonView
	if err := json.Unmarshal(viewRaw, &v); err != nil {
		return nil, nil, err
	}
	if fault := v.limits(); fault != nil {
		return nil, fault, nil
	}
	if curves == nil {
		var err error
		curves, err = comparisonCurves(v.Cells)
		if err != nil {
			return nil, nil, err
		}
	}
	alignment := make([]alignmentCell, len(v.Cells))
	for i, c := range v.Cells {
		if len(c.Groups) != len(v.Groups) {
			return nil, nil, fmt.Errorf("chart group count differs")
		}
		gs := make([]alignmentGroup, len(c.Groups))
		for j, g := range c.Groups {
			if g.ID != v.Groups[j].ID {
				return nil, nil, fmt.Errorf("chart group order differs")
			}
			gs[j] = alignmentGroup{g.ID, g.Present, g.Expected, len(g.Runs), g.Missing}
		}
		alignment[i] = alignmentCell{c.CaseID, c.LoadID, c.Fingerprint, c.Alignment, gs}
	}
	for _, curve := range curves {
		if len(curve.Cells) == 0 {
			return nil, nil, fmt.Errorf("empty comparison curve")
		}
		for _, i := range curve.Cells {
			if i < 0 || i >= len(v.Cells) {
				return nil, nil, fmt.Errorf("invalid curve cell index")
			}
		}
	}
	// Keep original field order and string escapes for embedded evidence.
	var header struct {
		comparisonHeader
		Groups json.RawMessage
	}
	if err := json.Unmarshal(viewRaw, &header); err != nil {
		return nil, nil, err
	}
	header.PerformanceAccepted = false
	meta, err := jsJSON(header.comparisonHeader)
	if err != nil {
		return nil, nil, err
	}
	inputIndex, err := jsJSON(struct {
		Version   int             `json:"schemaVersion"`
		Groups    json.RawMessage `json:"groups"`
		Inputs    json.RawMessage `json:"inputs"`
		Alignment []alignmentCell `json:"alignment"`
	}{1, header.Groups, header.Inputs, alignment})
	if err != nil {
		return nil, nil, err
	}
	files := comparisonFiles{indices: make(map[string]int)}
	html, err := v.html(&files, reportContract.Metrics, curves, meta)
	if err != nil {
		return nil, nil, err
	}
	summary, runs := comparisonCSV(v.Cells, reportContract.Metrics)
	return append([][2]string{{"report.html", html}, {"summary.csv", summary}, {"runs.csv", runs}, {"inputs.json", prettyReportJSON(inputIndex) + "\n"}}, files.charts...), nil, nil
}
func comparisonBundle(r io.Reader, w io.Writer) error {
	var req struct {
		View   json.RawMessage
		Curves []chartCurveGroup
	}
	if err := json.NewDecoder(r).Decode(&req); err != nil {
		return err
	}
	files, fault, err := renderComparison(req.View, req.Curves)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if fault != nil {
		return enc.Encode(map[string]any{"error": fault})
	}
	return enc.Encode(map[string]any{"files": files})
}
