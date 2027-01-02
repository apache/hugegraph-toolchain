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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
)

// common.mjs valueDigest uses ECMAScript's default sort, unlike the older
// profile identity protocol which uses localeCompare.
func comparisonDigest(raw json.RawMessage) (string, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	canonical, err := orderedReplayValue(d, raw, 0, true)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func comparisonCurves(cells []chartCell) ([]chartCurveGroup, error) {
	type group struct {
		curve     chartCurveGroup
		firstLoad string
		distinct  bool
	}
	groups := []group{}
	indices := make(map[string]int)
	for i, c := range cells {
		config, err := readGraphState(c.Config.raw)
		if err != nil {
			return nil, err
		}
		load, err := readGraphState(config.get("load"))
		if err != nil {
			return nil, err
		}
		load.remove("ratePerSecond")
		load.remove("concurrency")
		config.set("load", load.wire())
		id, _ := jsJSON(c.CaseID)
		key, err := comparisonDigest(joinConfigArray([]json.RawMessage{id, config.wire()}))
		if err != nil {
			return nil, err
		}
		j, ok := indices[key]
		if !ok {
			j = len(groups)
			indices[key] = j
			groups = append(groups, group{curve: chartCurveGroup{ID: key[:16]}, firstLoad: c.LoadID})
		}
		g := &groups[j]
		g.curve.Cells = append(g.curve.Cells, i)
		g.distinct = g.distinct || c.LoadID != g.firstLoad
	}
	curves := []chartCurveGroup{}
	for _, g := range groups {
		if g.distinct {
			curves = append(curves, g.curve)
		}
	}
	return curves, nil
}

func comparisonCurveProtocol(r io.Reader, w io.Writer) error {
	var cells []chartCell
	if err := json.NewDecoder(r).Decode(&cells); err != nil {
		return err
	}
	curves, err := comparisonCurves(cells)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(curves)
}
