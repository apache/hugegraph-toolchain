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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type graphPrepareOptions struct {
	Out, GraphURL, TraversalSource, ImportSnapshot string
	MinEdgeCoverage                                json.RawMessage
	Reuse                                          bool
}
type graphPrepareRequest struct {
	Reference, Profile string
	Options            graphPrepareOptions
}
type queryDataset struct {
	ID             string `json:"id"`
	ScaleFactor    int    `json:"scaleFactor"`
	ManifestSha256 string `json:"manifestSha256"`
	Vertices       int64  `json:"vertices"`
	Edges          int64  `json:"edges"`
}
type queryReference struct {
	Dataset queryDataset
	Pools   map[string][]graphReferenceParameter
	digest  string
}
type graphPoolSummary struct {
	CaseID string   `json:"caseId"`
	Size   int      `json:"size"`
	Strata []string `json:"strata"`
}
type preparedGraphQuery struct {
	Profile    string             `json:"profile"`
	Graph      json.RawMessage    `json:"graph"`
	Pools      []graphPoolSummary `json:"pools"`
	Dispatched bool               `json:"dispatched"`
	Accepted   bool               `json:"performanceAccepted"`
}

// JSON emitted by data generators may spell an astral identifier as a pair of
// escapes. encoding/json preserves that scalar but replaces isolated UTF-16
// halves. Only the latter require the original string reader.
func unpairedJSONSurrogate(raw []byte) bool { return loneSurrogateOffset(raw) >= 0 }

func loneSurrogateOffset(raw []byte) int {
	if !escapedSurrogate.Match(raw) {
		return -1
	}
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' || i+5 > len(raw) {
			continue
		}
		n, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if err != nil || n < 0xd800 || n > 0xdfff {
			continue
		}
		if n >= 0xdc00 || i+7 > len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return i - 5
		}
		low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return i - 5
		}
		i += 6
	}
	return -1
}

// Parse and fingerprint the same bytes. A replaced path cannot associate a new
// source digest with the old reference answers or import counts.
func graphInputBytes(file string, limit int64, code, message string) ([]byte, error) {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		if filesystemCode(err) == "UNKNOWN" {
			return nil, errProtocolCompatibility
		}
		return nil, &os.PathError{Op: "open", Path: file, Err: err}
	}
	f, err := openEvidenceInput(real)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errProtocolCompatibility
	}
	if info.Size() > limit {
		return nil, invalidConfig(code, message)
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errProtocolCompatibility
	}
	if int64(len(raw)) > limit {
		return nil, invalidConfig(code, message)
	}
	if !utf8.Valid(raw) || unpairedJSONSurrogate(raw) {
		return nil, errProtocolCompatibility
	}
	return raw, nil
}

func readQueryReference(reference string) (*queryReference, error) {
	raw, err := graphInputBytes(reference, 3<<20, "GRAPH_REFERENCE_SIZE", "Reference exceeds 3 MiB; reduce the declared pool or split a custom suite")
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	if json.Unmarshal(raw, &decoded) != nil {
		return nil, errProtocolCompatibility
	}
	if _, ok := validateReferenceDataset(decoded); !ok {
		return nil, errProtocolCompatibility
	}
	// Pool identifiers are serialized by JSON.stringify in REST paths and
	// query strings. Normalize equivalent escapes in hand-written source JSON.
	canonical, err := jsJSON(decoded)
	if err != nil {
		return nil, err
	}
	var source queryReference
	if json.Unmarshal(canonical, &source) != nil {
		return nil, errProtocolCompatibility
	}
	dataset := source.Dataset
	if dataset.ScaleFactor == 100 && (dataset.Vertices != 282637871 || dataset.Edges != 1775513741) {
		return nil, invalidConfig("GRAPH_SCALE", "Full SF100 counts must be declared in the independent reference")
	}
	source.digest = fmt.Sprintf("%x", sha256.Sum256(raw))
	return &source, nil
}

func graphSnapshotBinding(contracts map[string]json.RawMessage, options graphPrepareOptions, dataset queryDataset) (any, error) {
	if options.ImportSnapshot == "" {
		if options.MinEdgeCoverage != nil {
			return nil, invalidConfig("GRAPH_IMPORT", "--min-edge-coverage requires --import-snapshot")
		}
		return nil, nil
	}
	file, err := configAbs(options.ImportSnapshot)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	raw, err := graphInputBytes(file, 1<<20, "GRAPH_IMPORT", "Import snapshot exceeds 1 MiB")
	if err != nil {
		return nil, err
	}
	wire, err := normalizeConfig(contracts, "graph-import-snapshot", raw)
	if err != nil {
		return nil, err
	}
	var s struct {
		SourceManifestSha256                             string
		Vertices, Edges, ExpectedVertices, ExpectedEdges int64
		Labels                                           []struct{ Category, Label, Expected, Acknowledged, Missing string }
	}
	if json.Unmarshal(wire, &s) != nil {
		return nil, errProtocolCompatibility
	}
	minimum := 0.95
	if options.MinEdgeCoverage != nil && string(options.MinEdgeCoverage) != "null" {
		var v any
		if json.Unmarshal(options.MinEdgeCoverage, &v) != nil {
			return nil, errProtocolCompatibility
		}
		var ok bool
		minimum, ok = optionNumber(v)
		if !ok {
			return nil, errProtocolCompatibility
		}
	}
	if minimum <= 0 || minimum > 1 || s.SourceManifestSha256 != dataset.ManifestSha256 || s.ExpectedVertices != dataset.Vertices || s.ExpectedEdges != dataset.Edges || s.Vertices != dataset.Vertices || s.Edges > dataset.Edges || float64(s.Edges)/float64(dataset.Edges) < minimum {
		return nil, invalidConfig("GRAPH_IMPORT", "Import snapshot identity, counts or minimum edge coverage differs")
	}
	totals := map[string]*importCount{"vertices": {}, "edges": {}}
	seen := map[[2]string]bool{}
	knows := false
	for _, row := range s.Labels {
		key := [2]string{row.Category, row.Label}
		expected, a := new(big.Int).SetString(row.Expected, 10)
		actual, b := new(big.Int).SetString(row.Acknowledged, 10)
		missing, c := new(big.Int).SetString(row.Missing, 10)
		if !a || !b || !c || totals[row.Category] == nil {
			return nil, errProtocolCompatibility
		}
		if seen[key] || actual.Cmp(expected) > 0 || new(big.Int).Sub(expected, actual).Cmp(missing) != 0 {
			return nil, invalidConfig("GRAPH_IMPORT", "Invalid per-label import counts")
		}
		seen[key] = true
		count := totals[row.Category]
		count.expected.Add(&count.expected, expected)
		count.acknowledged.Add(&count.acknowledged, actual)
		if row.Category == "edges" && row.Label == "person_knows_person" {
			knows = row.Expected == row.Acknowledged
		}
	}
	v, e := totals["vertices"], totals["edges"]
	if v.expected.Cmp(big.NewInt(dataset.Vertices)) != 0 || v.acknowledged.Cmp(big.NewInt(s.Vertices)) != 0 || e.expected.Cmp(big.NewInt(dataset.Edges)) != 0 || e.acknowledged.Cmp(big.NewInt(s.Edges)) != 0 {
		return nil, invalidConfig("GRAPH_IMPORT", "Per-label import totals differ")
	}
	if !knows {
		return nil, invalidConfig("GRAPH_IMPORT", "The frozen query reference requires complete person_knows_person edges")
	}
	return map[string]any{"snapshot": wire, "minimumEdgeCoverage": minimum, "artifactSha256": fmt.Sprintf("%x", sha256.Sum256(raw))}, nil
}

var prepareGraphPath = regexp.MustCompile(`^/(?:[a-zA-Z0-9_.~-]+/)*graphs/[a-zA-Z0-9_.~-]+/?$`)
var graphTraversalAlias = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func prepareGraphConfig(dist string, contracts map[string]json.RawMessage, req graphPrepareRequest) (*preparedGraphQuery, error) {
	o := req.Options
	reference, err := configAbs(req.Reference)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	source, err := readQueryReference(reference)
	if err != nil {
		return nil, err
	}
	imported, err := graphSnapshotBinding(contracts, o, source.Dataset)
	if err != nil {
		return nil, err
	}
	file, err := configAbs(req.Profile)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	input, err := inspectConfig(dist, contracts, file, false)
	if err != nil {
		return nil, err
	}
	if input.config.SchemaVersion != 2 {
		return nil, invalidConfig("GRAPH_EXECUTOR", "Register the current Go executor first")
	}
	address, ok := configURL(o.GraphURL)
	if !ok || !prepareGraphPath.MatchString(address.path) || strings.ContainsAny(o.GraphURL, "?#%\\") || strings.Contains(address.origin, "::ffff:") {
		return nil, errProtocolCompatibility
	}
	if address.scheme != "http" && address.scheme != "https" || address.credentials {
		return nil, invalidConfig("GRAPH_URL", "Use an explicit graph URL without credentials/query/fragment")
	}
	if !graphTraversalAlias.MatchString(o.TraversalSource) {
		return nil, invalidConfig("GRAPH_ALIAS", "Use an explicit traversal-source alias")
	}
	prefix, _, space := strings.Cut(address.path, "/graphspaces/")
	if !space {
		prefix, _, _ = strings.Cut(address.path, "/graphs/")
	}
	endpoint := address.origin + prefix
	root := address.origin + strings.TrimSuffix(address.path, "/") + "/"
	target := graphQueryTarget{Vertices: root + "graph/vertices/", Traversers: root + "traversers/", Gremlin: endpoint + "/gremlin", Alias: o.TraversalSource, Pools: source.Pools}
	cases, err := target.cases()
	if err != nil {
		return nil, err
	}
	profile, err := readGraphState(input.Profile)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	profile.remove("benchmark")
	profile.set("name", "graph-query")
	profile.set("endpoint", endpoint)
	profile.set("cases", cases)
	profile.set("serviceChecks", true)
	if err = bindGraphPaths(profile, file, reference, o.ImportSnapshot); err != nil {
		return nil, err
	}
	binding := map[string]any{"suiteId": "hgbench-graph-query-v0.1", "version": "0.1.0", "bundleSha256": strings.Repeat("0", 64), "dataset": source.Dataset,
		"reference": map[string]string{"origin": "independent-csv", "artifactSha256": source.digest}, "selection": "sequence-modulo-pool-v1"}
	if imported != nil {
		binding["imported"] = imported
	}
	profile.set("graph", binding)
	wire, err := normalizeConfig(contracts, "http-go-profile", profile.wire())
	if err != nil {
		return nil, err
	}
	proof := graphQueryProfile(dist, "bind", graphQueryProfileRequest{Profile: wire})
	if !proof.Handled {
		return nil, errProtocolCompatibility
	}
	if proof.Error != nil {
		return nil, proof.Error
	}
	profile, err = readGraphState(wire)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	graph, err := readGraphState(profile.get("graph"))
	if err != nil {
		return nil, errProtocolCompatibility
	}
	graph.set("bundleSha256", proof.Digest)
	profile.set("graph", graph.wire())
	wire = profile.wire()
	var config httpConfig
	if json.Unmarshal(wire, &config) != nil {
		return nil, errProtocolCompatibility
	}
	if err = config.validateBase(wire, false); err != nil {
		return nil, err
	}
	out, err := configAbs(o.Out)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	result := &preparedGraphQuery{Profile: out, Graph: graph.wire(), Pools: make([]graphPoolSummary, 0, len(cases))}
	for _, c := range cases {
		strata := []string{}
		seen := map[string]bool{}
		for _, p := range c.Pool {
			if !seen[p.Stratum] {
				strata = append(strata, p.Stratum)
				seen[p.Stratum] = true
			}
		}
		result.Pools = append(result.Pools, graphPoolSummary{c.ID, len(c.Pool), strata})
	}
	if err := publishGraphConfig(out, wire, o.Reuse); err != nil {
		return nil, err
	}
	return result, nil
}

func bindGraphPaths(profile *graphState, file, reference, snapshot string) error {
	deployment, err := readGraphState(profile.get("target"))
	if err != nil {
		return errProtocolCompatibility
	}
	var attachments []string
	if json.Unmarshal(deployment.get("evidenceFiles"), &attachments) != nil {
		return errProtocolCompatibility
	}
	attachments = append(attachments, reference)
	if snapshot != "" {
		path, err := configAbs(snapshot)
		if err != nil {
			return errProtocolCompatibility
		}
		attachments = append(attachments, path)
	}
	unique := make([]string, 0, len(attachments))
	seen := map[string]bool{}
	for _, entry := range attachments {
		path, err := resolveLoaderPath(filepath.Dir(file), entry)
		if err != nil {
			return errProtocolCompatibility
		}
		if !seen[path] {
			unique = append(unique, path)
			seen[path] = true
		}
	}
	deployment.set("evidenceFiles", unique)
	profile.set("target", deployment.wire())
	return bindExecutorPath(profile, file)
}

func bindExecutorPath(profile *graphState, file string) error {
	executor, err := readGraphState(profile.get("executor"))
	if err != nil {
		return errProtocolCompatibility
	}
	binary, err := readGraphState(executor.get("binary"))
	if err != nil {
		return errProtocolCompatibility
	}
	var path string
	if json.Unmarshal(binary.get("path"), &path) != nil {
		return errProtocolCompatibility
	}
	path, err = resolveLoaderPath(filepath.Dir(file), path)
	if err != nil {
		return errProtocolCompatibility
	}
	binary.set("path", path)
	executor.set("binary", binary.wire())
	profile.set("executor", executor.wire())
	return nil
}

func publishGraphConfig(out string, wire json.RawMessage, reuse bool) error {
	if reuse {
		info, err := os.Stat(out)
		if err == nil {
			if !info.Mode().IsRegular() || info.Size() > 8<<20 {
				return errProtocolCompatibility
			}
			old, ok := readProtocolMetadata(out, 8<<20)
			if !ok {
				return errProtocolCompatibility
			}
			var previous, current any
			if json.Unmarshal(old, &previous) != nil || json.Unmarshal(wire, &current) != nil {
				return errProtocolCompatibility
			}
			if !reflect.DeepEqual(previous, current) {
				return invalidConfig("GRAPH_PROFILE_CHANGED", "Existing graph profile differs from the current inputs")
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return errProtocolCompatibility
		}
	}
	if err := os.MkdirAll(filepath.Dir(out), 0777); err != nil {
		return err
	}
	if err := publishNewHTTPConfig(out, wire); err != nil {
		if errors.Is(err, os.ErrExist) {
			return &os.PathError{Op: "open", Path: out, Err: err}
		}
		// Before a destination is published, retain the original exclusive
		// writer and OS diagnostics on filesystems without a hard link.
		return errProtocolCompatibility
	}
	return nil
}
