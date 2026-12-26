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
	"math/big"
)

type importShard struct {
	Category, Label, Records string
}
type importCount struct {
	expected, acknowledged big.Int
}

func (c *importCount) record(n *big.Int, acknowledged bool) {
	c.expected.Add(&c.expected, n)
	if acknowledged {
		c.acknowledged.Add(&c.acknowledged, n)
	}
}

type countReport struct {
	Expected     string `json:"expected"`
	Acknowledged string `json:"acknowledged"`
}
type labelReport struct {
	Category string `json:"category"`
	Label    string `json:"label"`
	countReport
	Missing string `json:"missing"`
}

func (c *importCount) report() countReport {
	return countReport{c.expected.String(), c.acknowledged.String()}
}

type coverageInput struct {
	Shards   []importShard
	Prefix   int
	Minimum  json.Number
	Required []string
}
type coverageCounts struct {
	Vertices countReport `json:"vertices"`
	Edges    countReport `json:"edges"`
}
type coverageFacts struct {
	StopAt                 int            `json:"stopAt"`
	Accepted               bool           `json:"accepted"`
	RequiredLabelsComplete bool           `json:"requiredLabelsComplete"`
	FullImport             bool           `json:"fullImport"`
	Counts                 coverageCounts `json:"counts"`
	Labels                 []labelReport  `json:"labels"`
}

func importCoveragePlan(r io.Reader, w io.Writer) error {
	var in coverageInput
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return err
	}
	result, err := calculateImportCoverage(in)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(result)
}

func calculateImportCoverage(in coverageInput) (coverageFacts, error) {
	threshold, ok := new(big.Rat).SetString(in.Minimum.String())
	if !ok || threshold.Sign() <= 0 || threshold.Cmp(big.NewRat(1, 1)) > 0 || in.Prefix < 0 || in.Prefix > len(in.Shards) {
		return coverageFacts{}, fmt.Errorf("invalid import coverage inputs")
	}

	// Preserve source order in the label ledger. Track the last contributing
	// shard for each required edge label, including labels with zero total rows.
	type labelKey struct{ category, label string }
	byLabel := map[labelKey]*importCount{}
	order := []labelKey{}
	vertices, edges := importCount{}, importCount{}
	required := map[string]bool{}
	for _, label := range in.Required {
		required[label] = false
	}
	earliest := 0
	edgeTargets := make([]*big.Int, len(in.Shards))
	for i, s := range in.Shards {
		n, ok := new(big.Int).SetString(s.Records, 10)
		if !ok || n.Sign() < 0 {
			return coverageFacts{}, fmt.Errorf("invalid source record count")
		}
		key := labelKey{s.Category, s.Label}
		row := byLabel[key]
		if row == nil {
			row = new(importCount)
			byLabel[key] = row
			order = append(order, key)
		}
		seen := i < in.Prefix
		row.record(n, seen)
		switch s.Category {
		case "vertices":
			vertices.record(n, seen)
			// Sequential import always writes every vertex shard before edges.
			earliest = i + 1
		case "edges":
			edges.record(n, seen)
			edgeTargets[i] = n
			if _, wanted := required[s.Label]; wanted {
				required[s.Label] = true
				if n.Sign() > 0 {
					earliest = max(earliest, i+1)
				}
			}
		default:
			return coverageFacts{}, fmt.Errorf("invalid shard category")
		}
	}

	labelsComplete, labelsPresent := true, true
	for label, present := range required {
		if !present {
			labelsPresent = false
			labelsComplete = false
			break
		}
		row := byLabel[labelKey{"edges", label}]
		if row.acknowledged.Cmp(&row.expected) != 0 {
			labelsComplete = false
		}
	}
	// Compute ceil(expected * decimal threshold) without a floating-point rounding boundary.
	target, remainder := new(big.Int), new(big.Int)
	target.Mul(&edges.expected, threshold.Num())
	target.QuoRem(target, threshold.Denom(), remainder)
	if remainder.Sign() != 0 {
		target.Add(target, big.NewInt(1))
	}
	completeVertices := vertices.expected.Cmp(&vertices.acknowledged) == 0
	hasData := vertices.expected.Sign() > 0 && edges.expected.Sign() > 0
	accepted := hasData && completeVertices && labelsComplete && edges.acknowledged.Cmp(target) >= 0
	stop := len(in.Shards)
	if hasData && labelsPresent {
		var cumulative big.Int
		cumulative.Set(&edges.acknowledged)
		for i := in.Prefix; i < len(in.Shards); i++ {
			if i >= earliest && cumulative.Cmp(target) >= 0 {
				stop = i
				break
			}
			if n := edgeTargets[i]; n != nil {
				cumulative.Add(&cumulative, n)
			}
		}
	}
	labels := make([]labelReport, 0, len(order))
	for _, key := range order {
		row := byLabel[key]
		missing := new(big.Int).Sub(&row.expected, &row.acknowledged)
		labels = append(labels, labelReport{key.category, key.label, row.report(), missing.String()})
	}
	return coverageFacts{
		StopAt: stop, Accepted: accepted, RequiredLabelsComplete: labelsComplete,
		FullImport: completeVertices && edges.expected.Cmp(&edges.acknowledged) == 0,
		Counts:     coverageCounts{vertices.report(), edges.report()}, Labels: labels,
	}, nil
}
