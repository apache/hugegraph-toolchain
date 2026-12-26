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
	"io"
	"sort"
)

type comparisonQuantiles struct {
	Count         int
	P50, P95, P99 *float64
}
type comparisonRun struct {
	CaseID, LoadID                         string
	CorrectCompletedInWindowPerSecond      *float64
	CorrectResponseMs, ValidationMs        comparisonQuantiles
	Sent, Scheduled, Failed, Dropped, Late float64
}

const metricCount = 8

type metricValues [metricCount]*float64

func percentage(n, d float64) *float64 {
	if d == 0 {
		return nil
	}
	p := 100 * n / d
	return &p
}
func (r comparisonRun) values() metricValues {
	var tail *float64
	if r.CorrectResponseMs.Count >= 1000 {
		tail = r.CorrectResponseMs.P99
	}
	return metricValues{r.CorrectCompletedInWindowPerSecond, r.CorrectResponseMs.P50, r.CorrectResponseMs.P95, tail,
		percentage(r.Failed, r.Sent), percentage(r.Dropped, r.Scheduled), percentage(r.Late, r.Scheduled), r.ValidationMs.P50}
}

type comparisonStat struct {
	Count  int        `json:"count"`
	Total  int        `json:"total"`
	Median *float64   `json:"median"`
	Min    *float64   `json:"min"`
	Max    *float64   `json:"max"`
	Values []*float64 `json:"values"`
}

func summarizeMetric(values []*float64) comparisonStat {
	sorted := make([]float64, 0, len(values))
	for _, v := range values {
		if v != nil {
			sorted = append(sorted, *v)
		}
	}
	s := comparisonStat{Count: len(sorted), Total: len(values), Values: values}
	if len(sorted) > 0 {
		sort.Float64s(sorted)
		i := len(sorted) / 2
		med := sorted[i]
		if len(sorted)%2 == 0 {
			med = (sorted[i-1] + sorted[i]) / 2
		}
		s.Min, s.Max, s.Median = &sorted[0], &sorted[len(sorted)-1], &med
	}
	return s
}

type comparisonDefinition struct{ ID, CaseID, LoadID, Fingerprint string }
type comparisonInput struct {
	Group   string
	Repeats int
	Cells   []comparisonDefinition
	Runs    []comparisonRun
}
type comparisonCellGroup struct {
	ID       string                      `json:"id"`
	Runs     [][2]int                    `json:"runs"`
	Expected int                         `json:"expected"`
	Present  bool                        `json:"presentInProfile"`
	Missing  int                         `json:"missing"`
	Metrics  [metricCount]comparisonStat `json:"metrics"`
}
type comparisonCell struct {
	Definition [2]int                `json:"definition"`
	Alignment  string                `json:"alignment"`
	Groups     []comparisonCellGroup `json:"groups"`
}

// The adapter retains the original configuration and raw observations. Index
// pairs identify an input and its original row, including repeated inputs in a
// group. Missing cells get an empty group, never a synthesized measurement.
func comparisonLayout(r io.Reader, w io.Writer) error {
	var inputs []comparisonInput
	if err := json.NewDecoder(r).Decode(&inputs); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(layoutComparison(inputs))
}

func layoutComparison(inputs []comparisonInput) []comparisonCell {
	groupIndex := map[string]int{}
	var groups []string
	for _, in := range inputs {
		if _, ok := groupIndex[in.Group]; !ok {
			groupIndex[in.Group] = len(groups)
			groups = append(groups, in.Group)
		}
	}
	cellIndex := map[string]int{}
	labels := map[[2]string]string{}
	split := map[[2]string]bool{}
	cells := []comparisonCell{}
	for i, in := range inputs {
		rows := map[[2]string][]int{}
		for j, run := range in.Runs {
			k := [2]string{run.CaseID, run.LoadID}
			rows[k] = append(rows[k], j)
		}
		for j, d := range in.Cells {
			k := [2]string{d.CaseID, d.LoadID}
			c, ok := cellIndex[d.ID]
			if !ok {
				c = len(cells)
				cellIndex[d.ID] = c
				cell := comparisonCell{Definition: [2]int{i, j}, Alignment: "matched-workload", Groups: make([]comparisonCellGroup, len(groups))}
				for gi, id := range groups {
					cell.Groups[gi] = comparisonCellGroup{ID: id, Runs: [][2]int{}}
				}
				cells = append(cells, cell)
				if old, seen := labels[k]; seen && old != d.Fingerprint {
					split[k] = true
				}
				labels[k] = d.Fingerprint
			}
			g := &cells[c].Groups[groupIndex[in.Group]]
			g.Expected += in.Repeats
			for _, index := range rows[k] {
				g.Runs = append(g.Runs, [2]int{i, index})
			}
		}
	}
	for i := range cells {
		cell := &cells[i]
		d := inputs[cell.Definition[0]].Cells[cell.Definition[1]]
		if split[[2]string{d.CaseID, d.LoadID}] {
			cell.Alignment = "different-settings"
		}
		for j := range cell.Groups {
			g := &cell.Groups[j]
			g.Present = g.Expected > 0
			g.Missing = max(0, g.Expected-len(g.Runs))
			var columns [metricCount][]*float64
			for k := range columns {
				columns[k] = make([]*float64, 0, len(g.Runs))
			}
			for _, ref := range g.Runs {
				for k, value := range inputs[ref[0]].Runs[ref[1]].values() {
					columns[k] = append(columns[k], value)
				}
			}
			for k, values := range columns {
				g.Metrics[k] = summarizeMetric(values)
			}
		}
	}
	return cells
}
