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
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"text/template"
)

//go:embed throughput_page.html.tmpl
var throughputPageSource string

func escapedReportValue(raw json.RawMessage, fallback string) string {
	return svgEscape.Replace(rawLabel(raw, fallback))
}

var throughputPage = template.Must(template.New("throughput").Funcs(template.FuncMap{
	"esc":     svgEscape.Replace,
	"rate":    nullableMetric,
	"display": func(v json.RawMessage) string { return escapedReportValue(v, "—") },
	"unknown": func(v json.RawMessage) string { return escapedReportValue(v, "unknown") },
	"pretty":  func(v json.RawMessage) string { return svgEscape.Replace(prettyReportJSON(v)) },
	"compact": func(v json.RawMessage) string {
		if len(v) == 0 {
			return "—"
		}
		return svgEscape.Replace(string(v))
	},
}).Parse(throughputPageSource))

type throughputAttachment struct {
	Path  string
	Bytes []byte
}
type throughputPageOptions struct {
	IncludeInitialization           bool
	Title                           string
	RequestTimeoutMs, GraphCoverage json.RawMessage
	Imported                        *importCoverage
	Attachments                     []throughputAttachment
}
type importCoverage struct {
	MinimumEdgeCoverage float64
	Snapshot            struct {
		Edges, ExpectedEdges json.Number
		EdgeContentVerified  bool
	}
}

func (c importCoverage) CoveragePercent() (string, error) {
	n, err := c.Snapshot.Edges.Float64()
	if err != nil {
		return "", err
	}
	d, err := c.Snapshot.ExpectedEdges.Float64()
	if err != nil {
		return "", err
	}
	pct := 100 * n / d
	if math.IsNaN(pct) {
		return "NaN", nil
	}
	if math.IsInf(pct, 1) {
		return "Infinity", nil
	}
	return svgFixed(pct, 3), nil
}
func (c importCoverage) RequiredPercent() string { return svgNumber(100 * c.MinimumEdgeCoverage) }

type firstCallRow struct{ CaseID, ParameterIndex, ResponseMs, PhaseElapsedMs json.RawMessage }
type firstCalls struct {
	firstCallRow
	Cases                       []firstCallRow
	Status, ControllerElapsedMs json.RawMessage
	EvidenceVerified            bool
}

func (c firstCalls) Rows() []firstCallRow {
	if c.Cases == nil && c.EvidenceVerified {
		return []firstCallRow{c.firstCallRow}
	}
	return c.Cases
}

type windowDiagnostic struct {
	CaseID, Stage, LoadID, Repeat, Phase, Reason json.RawMessage
	Swap                                         struct{ Status json.RawMessage }
	GC                                           struct{ LoggedPauses, LoggedPauseOverlapMs json.RawMessage }
}

func (d windowDiagnostic) SwapStatus() json.RawMessage {
	if len(d.Swap.Status) > 0 && string(d.Swap.Status) != "null" {
		return d.Swap.Status
	}
	return d.Reason
}

type retestWindow struct {
	observationHealth
	Concurrency, Repeat int
	Goodput             float64
	P99                 *float64
}

type reportChart struct {
	Retests                       []retestWindow
	CaseID, Reason, Filename, SVG string
	Repeats                       int
	Highest                       *float64
	Candidate, Peak, Recommended  *int
	RecommendedRate               *float64
	Risks                         []string
	ConfirmedLoads                int
}

type closedLoopPage struct {
	throughputPageOptions      `json:"-"`
	Version, Preset, Status    string
	Incomplete, Initialization json.RawMessage
	TargetInitialization       struct{ Requests json.RawMessage }
	Initial                    *firstCalls `json:"-"`
	Calibration                struct{ Status json.RawMessage }
	Failure                    struct{ Message string }
	Settings                   struct {
		ConfirmRepeats int
		PlateauGain    float64
	}
	TargetDiagnostics *struct {
		Association, Scope string
		Logs               json.RawMessage
		Rows               []windowDiagnostic
	}
	Cases []struct {
		CaseID    string
		Selection struct {
			Reason    *string
			Candidate *int
			Risks     []string
		}
		PeakConcurrency, RecommendedConcurrency *int
		RecommendedGoodput                      *float64
		Confirmed                               []json.RawMessage
		HighestObservedConfirmedGoodput         *float64
		CalibrationCoverage                     []struct{ PointHealth observationHealth }
		Rows                                    []struct {
			CorrectResponseMs struct{ P99 *float64 }
			curvePoint
			CorrectCompletedInWindowPerSecond float64
		}
	}
	Charts []reportChart `json:"-"`
}

func (p closedLoopPage) ThresholdPercent() string {
	return chartNum(100 * (1 - p.Settings.PlateauGain))
}

func throughputExtras(opts throughputPageOptions, raw json.RawMessage) (string, [][2]string, error) {
	var p closedLoopPage
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", nil, err
	}
	p.throughputPageOptions = opts
	if len(opts.Attachments) == 0 {
		p.TargetDiagnostics = nil
	}
	if opts.IncludeInitialization && len(p.Initialization) > 0 {
		if err := json.Unmarshal(p.Initialization, &p.Initial); err != nil {
			return "", nil, err
		}
	}
	var files [][2]string
	for _, c := range p.Cases {
		if len(c.Rows) == 0 {
			continue
		}
		plot := curveCase{CaseID: c.CaseID, Rows: make([]curvePoint, len(c.Rows))}
		var retests []retestWindow
		for i, r := range c.Rows {
			plot.Rows[i] = r.curvePoint
			if i < len(c.CalibrationCoverage) {
				h := c.CalibrationCoverage[i].PointHealth
				if h.RetestStatus != "" {
					plot.Rows[i].RetestStatus = h.RetestStatus
					retests = append(retests, retestWindow{h, r.Concurrency, r.Repeat + 1, r.CorrectCompletedInWindowPerSecond, r.CorrectResponseMs.P99})
				}
			}
			plot.Rows[i].Goodput = r.CorrectCompletedInWindowPerSecond
		}
		identity, err := jsJSON(c.CaseID)
		if err != nil {
			return "", nil, err
		}
		hash := sha256.Sum256(identity)
		name := fmt.Sprintf("%x-concurrency.svg", hash[:6])
		svg := concurrencySVG(p.Title, p.Preset, plot)
		reason := "not measured"
		if c.Selection.Reason != nil {
			reason = *c.Selection.Reason
		}
		p.Charts = append(p.Charts, reportChart{
			CaseID: c.CaseID, Reason: reason, Filename: name, SVG: svg, Retests: retests,
			Repeats: p.Settings.ConfirmRepeats, Highest: c.HighestObservedConfirmedGoodput,
			Candidate: c.Selection.Candidate, Risks: c.Selection.Risks, Peak: c.PeakConcurrency,
			Recommended: c.RecommendedConcurrency, RecommendedRate: c.RecommendedGoodput, ConfirmedLoads: len(c.Confirmed),
		})
		files = append(files, [2]string{"charts/" + name, svg + "\n"})
	}
	var intro strings.Builder
	err := throughputPage.ExecuteTemplate(&intro, "intro", p)
	return intro.String(), files, err
}
