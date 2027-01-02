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
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
)

//go:embed paired_page.html.tmpl
var pairedPageSource string
var pairedPage = template.Must(template.New("paired").Parse(pairedPageSource))

type pairedOutput struct {
	*pairedAnalysis
	SHA    string `json:"inputSha256"`
	Origin string `json:"dataOrigin"`
}

// Match Number.toPrecision, including trailing zeroes, powers of ten and
// exact halfway cases. Decimal formatters normally break ties to even.
func jsPrecision(value float64, digits int) string {
	if math.IsInf(value, 1) {
		return "Infinity"
	}
	if math.IsInf(value, -1) {
		return "-Infinity"
	}
	if math.IsNaN(value) {
		return "NaN"
	}
	sign := ""
	if value < 0 {
		sign = "-"
		value = -value
	}
	_, exp, _ := strings.Cut(strconv.FormatFloat(value, 'e', -1, 64), "e")
	power, _ := strconv.Atoi(exp)
	shift := digits - 1 - power
	scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(shift, -shift))), nil))
	exact := new(big.Rat).SetFloat64(value)
	if shift < 0 {
		exact.Quo(exact, scale)
	} else {
		exact.Mul(exact, scale)
	}
	s := exact.FloatString(0)
	if len(s) > digits {
		s = s[:digits]
		power++
	}
	s = strings.Repeat("0", digits-len(s)) + s
	if power < -6 || power >= digits {
		if digits > 1 {
			s = s[:1] + "." + s[1:]
		}
		return sign + s + fmt.Sprintf("e%+d", power)
	}
	if power < 0 {
		return sign + "0." + strings.Repeat("0", -power-1) + s
	}
	if power+1 == digits {
		return sign + s
	}
	return sign + s[:power+1] + "." + s[power+1:]
}
func pairedHTML(result *pairedOutput) ([]byte, error) {
	if result.pairedAnalysis == nil {
		return nil, errors.New("Missing paired analysis")
	}
	origin := result.Origin
	if origin == "simulated-distribution-not-a-database-benchmark" {
		origin = "数学模拟数据（未访问数据库）"
	}
	interval := func(v pairInterval, scale float64) string {
		return "[" + jsPrecision(v.Low*scale, 5) + ", " + jsPrecision(v.High*scale, 5) + "]"
	}
	var rows strings.Builder
	esc := svgEscape.Replace
	for _, cell := range result.Cells {
		var m struct{ ID, Unit, Better string }
		if err := json.Unmarshal(cell.Metric, &m); err != nil {
			return nil, err
		}
		label := "越低越好"
		if m.Better != "lower" {
			label = "越高越好"
		}
		a, b, c, d := "—", "—", "—", "—"
		if cell.Point != nil {
			a = jsPrecision(cell.Point.R*100, 5)
			c = jsPrecision(cell.Point.D, 5)
		}
		if cell.Bootstrap != nil {
			b = interval(cell.Bootstrap.Relative, 100)
			d = interval(cell.Bootstrap.Absolute, 1)
		}
		fmt.Fprintf(&rows, `<tr data-name="%s">
<td><strong>%s</strong><br>%s · %s</td>
<td>%d / %d</td><td>%s%%</td>
<td>%s%%</td><td>%s<br>%s</td>
<td>%s</td><td>%d 项问题 / %d 项提示</td></tr>`, esc(strings.ToLower(m.ID)), esc(m.ID), esc(m.Unit), label, cell.Observed, cell.Planned, a, b, c, d, esc(cell.Relation), len(cell.Issues), len(cell.Warnings))
	}
	var out bytes.Buffer
	err := pairedPage.Execute(&out, evidenceObject{"Origin": esc(origin), "Input": esc(result.SHA), "Algorithm": esc(result.Algorithm),
		"Statements": result.Statements, "Confidence": jsPrecision(result.Confidence*100, 5), "Rows": rows.String()})
	return out.Bytes(), err
}
func pairedPageCommand(in io.Reader, w io.Writer) error {
	result := pairedOutput{pairedAnalysis: &pairedAnalysis{}}
	if err := json.NewDecoder(io.LimitReader(in, 64<<20)).Decode(&result); err != nil {
		return err
	}
	data, err := pairedHTML(&result)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func pairedSource(path string) ([]byte, error) {
	const limit = 8 << 20
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > limit {
		return nil, errors.New("Input must be a regular JSON file of at most 8 MiB")
	}
	file, err := openEvidenceInput(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, errors.New("Input grew beyond 8 MiB")
	}
	after, err := file.Stat()
	if err != nil || !sameAckFile(before, after) || int64(len(raw)) != before.Size() {
		return nil, errors.New("Paired input changed while reading")
	}
	return raw, nil
}

func pairedBundleCommand(path, out string, w io.Writer) error {
	ctx := context.Background()
	raw, err := pairedSource(path)
	if err != nil {
		return err
	}
	a, err := analyzePaired(ctx, raw)
	if err != nil {
		return err
	}
	var input struct{ Origin any }
	if err = json.Unmarshal(raw, &input); err != nil {
		return err
	}
	origin, ok := input.Origin.(string)
	if !ok {
		origin = "not-declared; external evidence unverified"
	}
	result := pairedOutput{a, evidenceSHA(raw), origin}
	analysis, err := jsJSONLine(result, true)
	if err != nil {
		return err
	}
	page, err := pairedHTML(&result)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	hash, _, err := fileDigest(exe)
	if err != nil {
		return err
	}
	implementation, err := jsJSONLine(evidenceObject{"algorithm": pairedAlgorithm, "sources": map[string]string{"hgbench": hash}}, true)
	if err != nil {
		return err
	}
	if len(raw)+len(analysis)+len(page)+len(implementation) > 64<<20 {
		return errors.New("Analysis evidence exceeds 64 MiB")
	}
	if err = os.Mkdir(out, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("EEXIST: file already exists, mkdir '%s'", out)
		}
		return err
	}
	var files []httpAttachment
	for _, entry := range []throughputAttachment{{"input.json", raw}, {"analysis.json", analysis}, {"report.html", page}, {"implementation.json", implementation}} {
		if err = publishWorkflowBytes(ctx, filepath.Join(out, entry.Path), entry.Bytes); err != nil {
			return err
		}
		files = append(files, httpAttachment{entry.Path, evidenceSHA(entry.Bytes), int64(len(entry.Bytes))})
	}
	lock := orderedObjectJSON(evidenceObject{"schemaVersion": 1, "kind": "paired-analysis-evidence", "files": files}, "schemaVersion kind files")
	if _, err = publishHTTPReceipt(ctx, filepath.Join(out, "analysis.lock.json"), lock); err != nil {
		return err
	}
	summary := orderedObjectJSON(evidenceObject{"output": out, "verdict": a.Verdict, "metrics": len(a.Cells), "performanceAccepted": false}, "output verdict metrics performanceAccepted")
	_, err = w.Write(append(summary, '\n'))
	return err
}
