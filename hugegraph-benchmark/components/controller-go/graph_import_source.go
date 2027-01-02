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
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

const graphPreparedFile = "prepared/prepare-manifest.json"
const graphReferenceFile = "reference.json"

var referenceParameterID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
var referencePointer = regexp.MustCompile(`^(?:/(?:[^~]|~[01])*)?$`)

func referenceText(v any, min, max int) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
		if n > max {
			return false
		}
	}
	return n >= min
}

func referenceRule(value any) bool {
	rule, _ := value.(map[string]any)
	switch rule["kind"] {
	case "vertex":
		_, ok := loaderFields(value, "kind id label absent", "")
		_, flag := rule["absent"].(bool)
		return ok && flag && nonemptyString(rule["id"]) && nonemptyString(rule["label"])
	case "id-set":
		_, ok := loaderFields(value, "kind pointer allowed count", "")
		allowed, arr := rule["allowed"].([]any)
		if !ok || !arr || len(allowed) > 100000 || !withinInt(rule["count"], 0, 100000) {
			return false
		}
		for _, v := range allowed {
			if !nonemptyString(v) {
				return false
			}
		}
	case "shortest-path":
		_, ok := loaderFields(value, "kind pointer source target distance edges", "")
		edges, arr := rule["edges"].([]any)
		if !ok || !arr || len(edges) > 100000 || !nonemptyString(rule["source"]) || !nonemptyString(rule["target"]) || !withinInt(rule["distance"], -1, 3) {
			return false
		}
		for _, v := range edges {
			pair, ok := v.([]any)
			if !ok || len(pair) != 2 || !nonemptyString(pair[0]) || !nonemptyString(pair[1]) {
				return false
			}
		}
	default:
		return false
	}
	return referenceText(rule["pointer"], 0, 256) && matchesString(referencePointer, rule["pointer"])
}

func referenceDataset(raw json.RawMessage) (map[string]any, bool) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	return validateReferenceDataset(v)
}

func validateReferenceDataset(v any) (map[string]any, bool) {
	r, ok := loaderFields(v, "schemaVersion kind dataset origin provenance pools", "")
	d, ds := loaderFields(r["dataset"], "id scaleFactor manifestSha256 vertices edges", "")
	_, provenance := r["provenance"].(map[string]any)
	pools, ps := loaderFields(r["pools"], "point neighbors common shortest gremlin-neighbors", "")
	if !ok || !ds || !provenance || !ps || r["kind"] != "graph-query-reference" || r["schemaVersion"] != 1.0 || r["origin"] != "independent-csv" ||
		!referenceText(d["id"], 1, 256) || !matchesString(digestPattern, d["manifestSha256"]) || !graphScale(d["scaleFactor"]) ||
		!withinInt(d["vertices"], 1, maxJSSafeInteger) || !withinInt(d["edges"], 1, maxJSSafeInteger) {
		return nil, false
	}
	for _, v := range pools {
		params, ok := v.([]any)
		if !ok || len(params) == 0 || len(params) > 100000 {
			return nil, false
		}
		for _, v := range params {
			p, ok := loaderFields(v, "id stratum source rule", "target")
			if !ok || !matchesString(referenceParameterID, p["id"]) || !matchesString(referenceParameterID, p["stratum"]) ||
				!referenceText(p["source"], 1, 1024) || !referenceRule(p["rule"]) {
				return nil, false
			}
			if t, present := p["target"]; present && !referenceText(t, 1, 1024) {
				return nil, false
			}
		}
	}
	return d, true
}

func graphScale(v any) bool { return v == 1.0 || v == 10.0 || v == 100.0 }

type graphImportSource struct {
	Scale           int    `json:"scaleFactor"`
	Vertices        int64  `json:"vertices"`
	Edges           int64  `json:"edges"`
	PreparedFile    string `json:"preparedFile"`
	SourceDigest    string `json:"sourceDigest"`
	MappingDigest   string `json:"mappingDigest"`
	InventoryDigest string `json:"inventoryDigest,omitempty"`
}

// Read only the dataset header. Project admission and the importer use the
// same scale and reference rules, before any data shard is opened.
func readGraphDatasetManifest(dir string) (map[string]any, bool) {
	raw, ok := readProtocolMetadata(filepath.Join(dir, "dataset.json"), 8<<20)
	var meta map[string]any
	if !ok || json.Unmarshal(raw, &meta) != nil || meta["schemaVersion"] != 1.0 || meta["kind"] != "graph-dataset" ||
		meta["prepared"] != graphPreparedFile || meta["reference"] != graphReferenceFile || !graphScale(meta["scaleFactor"]) ||
		!withinInt(meta["vertices"], 1, maxJSSafeInteger) || !withinInt(meta["edges"], 1, maxJSSafeInteger) {
		return nil, false
	}
	facts, ok := meta["artifacts"].(map[string]any)
	if !ok {
		return nil, false
	}
	for name, f := range facts {
		if name == "__proto__" || !matchesString(digestPattern, f) {
			return nil, false
		}
	}
	return meta, true
}

// The source, reference, and conversion receipts must describe the very same
// graph. This checks bounded metadata only and never opens a data shard.
func inspectGraphImportSource(dir string) (graphImportSource, error) {
	var source graphImportSource
	meta, ok := readGraphDatasetManifest(dir)
	if !ok {
		return source, errProtocolCompatibility
	}
	source.Scale = int(meta["scaleFactor"].(float64))
	source.Vertices = int64(meta["vertices"].(float64))
	source.Edges = int64(meta["edges"].(float64))
	source.PreparedFile = filepath.Join(dir, graphPreparedFile)
	prepared, ok := loaderMetadata(source.PreparedFile)
	if !ok {
		return source, errProtocolCompatibility
	}
	inv, ok := parsePreparedManifest(prepared)
	if !ok {
		return source, errProtocolCompatibility
	}
	reference, ok := readProtocolMetadata(filepath.Join(dir, graphReferenceFile), 3<<20)
	if !ok {
		return source, errProtocolCompatibility
	}
	dataset, ok := referenceDataset(reference)
	if !ok {
		return source, errProtocolCompatibility
	}
	facts := meta["artifacts"].(map[string]any)
	source.SourceDigest = fmt.Sprintf("%x", sha256.Sum256(prepared))
	if source.SourceDigest != facts[graphPreparedFile] || fmt.Sprintf("%x", sha256.Sum256(reference)) != facts[graphReferenceFile] ||
		strconv.Itoa(source.Scale) != inv.Scale || dataset["manifestSha256"] != source.SourceDigest ||
		dataset["scaleFactor"] != meta["scaleFactor"] || dataset["vertices"] != meta["vertices"] || dataset["edges"] != meta["edges"] {
		return source, planFault("GRAPH_DATASET", "Prepared manifest/reference identity, scale or counts differ")
	}
	// Nonnegative counts exceeding the entire expected category can be
	// rejected without constructing arbitrarily large integers from JSON.
	counts := map[string]int64{"vertices": source.Vertices, "edges": source.Edges}
	for _, s := range inv.Shards {
		remaining := counts[s.Category]
		n, err := strconv.ParseInt(s.Records, 10, 64)
		if err != nil || n > remaining {
			return source, planFault("GRAPH_DATASET", "Source shard counts differ from the dataset totals")
		}
		counts[s.Category] = remaining - n
	}
	if counts["vertices"] != 0 || counts["edges"] != 0 {
		return source, planFault("GRAPH_DATASET", "Source shard counts differ from the dataset totals")
	}
	source.MappingDigest = inv.MappingDigest
	source.InventoryDigest = inv.Files[graphInventory].SHA256
	return source, nil
}

func graphImportSourceCommand(dir string) int {
	path, err := filepath.Abs(dir)
	if err != nil {
		return loaderContextCompatibility
	}
	source, err := inspectGraphImportSource(path)
	if err != nil {
		return loaderPlanError(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(source); err != nil {
		return loaderPlanError(err)
	}
	return 0
}

// The preview exposes the caller's URL verbatim. Keep the WHATWG parser for
// alternate host spellings, escapes, and URLs that require normalization.
var graphPreviewPath = regexp.MustCompile(`^/(?:graphspaces/[a-zA-Z][a-zA-Z0-9_-]*/)?graphs/[a-zA-Z][a-zA-Z0-9_-]*/?$`)
var graphPreviewDNS = regexp.MustCompile(`^(?:[A-Za-z0-9-]+\.)*[A-Za-z][A-Za-z0-9-]*$`)

func standardGraphURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || !graphPreviewPath.MatchString(u.EscapedPath()) ||
		strings.ContainsAny(s, "?#%\\") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if u.Port() != "" {
		if _, err := strconv.ParseUint(u.Port(), 10, 16); err != nil {
			return false
		}
	}
	host := u.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Is6() == strings.HasPrefix(u.Host, "[")
	}
	// Punycode and digit-ending domains have additional WHATWG validity rules.
	return !strings.HasPrefix(u.Host, "[") && graphPreviewDNS.MatchString(host) && !strings.Contains(strings.ToLower(host), "xn--")
}

type importPreview struct {
	Scale         int      `json:"scaleFactor"`
	Vertices      int64    `json:"vertices"`
	Edges         int64    `json:"edges"`
	URL           string   `json:"graphUrl"`
	Minimum       float64  `json:"minimumEdgeCoverage"`
	Verification  string   `json:"verification"`
	Full          bool     `json:"fullContentScan"`
	Required      string   `json:"requiredCompleteRelation"`
	Budget        float64  `json:"budgetMs"`
	Out           string   `json:"out"`
	Prerequisites []string `json:"prerequisites"`
}

func graphImportCommand(ctx context.Context, a componentAction, dist string, contract json.RawMessage, pretty bool) (int, bool) {
	opts := a.optionValues()
	if opts["dryRun"] != true && !standaloneGraphImport(opts) {
		return 0, false
	}
	dir, err := filepath.Abs(a.Args[0].(string))
	if err != nil {
		return 0, false
	}
	source, err := inspectGraphImportSource(dir)
	if err != nil {
		code := loaderPlanError(err)
		return code, code != loaderContextCompatibility
	}
	target := opts["graphUrl"].(string)
	if !standardGraphURL(target) {
		return 0, false
	}
	// JSON decimal numbers are the common subset of Go and JS flag syntax.
	// The CLI's compatibility parser handles whitespace, hex, and other forms.
	fraction := opts["minEdgeCoverage"].(string)
	budgetArg := opts["budgetMs"].(string)
	if !json.Valid([]byte(fraction)) || !json.Valid([]byte(budgetArg)) {
		return 0, false
	}
	minimum, err := strconv.ParseFloat(fraction, 64)
	if err != nil {
		return 0, false
	}
	if minimum <= 0 || minimum > 1 {
		return usageError("GRAPH_IMPORT", "minimum-edge-coverage must be greater than zero and at most one"), true
	}
	home, err := filepath.Abs(opts["loaderHome"].(string))
	if err != nil {
		return 0, false
	}
	path := filepath.Join(home, "bin", "hugegraph-loader.sh")
	file, err := os.Lstat(path)
	if err != nil {
		return 0, false
	}
	if !file.Mode().IsRegular() {
		return usageError("GRAPH_LOADER", "Missing bin/hugegraph-loader.sh"), true
	}
	budget, err := strconv.ParseFloat(budgetArg, 64)
	if err != nil {
		return 0, false
	}
	if !withinInt(budget, 1000, 604800000) {
		return usageError("GRAPH_IMPORT_BUDGET", "Import budget must be 1000..604800000 ms"), true
	}
	out, err := filepath.Abs(opts["out"].(string))
	if err != nil {
		return 0, false
	}
	preview := importPreview{
		Scale: source.Scale, Vertices: source.Vertices, Edges: source.Edges, URL: target, Minimum: minimum,
		Verification: "loader-acknowledgements", Required: "person_knows_person", Budget: budget, Out: out,
		Prerequisites: []string{"exclusive benchmark graph", "empty data and user schema on first import", "Loader supporting --retry-times 0"},
	}
	if opts["dryRun"] != true {
		return runGraphImportCommand(ctx, a, dist, contract, source, home, preview, pretty), true
	}
	wire, err := jsJSON(struct {
		importPreview
		Dispatched bool `json:"dispatched"`
		Written    bool `json:"written"`
	}{importPreview: preview})
	if err != nil {
		return loaderPlanError(err), true
	}
	return output("graph.import", json.RawMessage(wire), pretty), true
}

// Project inputs have been normalized by the project configuration reader.
// Only an explicit decline before reserving any workspace allows the caller
// to run the SDK importer. A started import always returns its own outcome.
func graphProjectImport(dist string) int {
	var req struct {
		Dataset, Out, LoaderHome, GraphURL, TraversalSource, AuthorizationEnv string
		MinimumEdgeCoverage, BudgetMs                                         json.Number
		Loader                                                                json.RawMessage
		Resume                                                                bool
	}
	in := json.NewDecoder(os.Stdin)
	if in.Decode(&req) != nil || req.Dataset == "" || len(req.Loader) == 0 {
		return commandError("INTERNAL_ERROR", "Invalid graph project import request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	a := componentAction{Path: "graph import", Args: []any{req.Dataset}, Options: [][2]any{
		{"out", req.Out}, {"loaderHome", req.LoaderHome}, {"graphUrl", req.GraphURL},
		{"traversalSource", req.TraversalSource},
		{"minEdgeCoverage", req.MinimumEdgeCoverage.String()}, {"budgetMs", req.BudgetMs.String()},
		{"loader", req.Loader}, {"resume", req.Resume},
	}}
	if req.AuthorizationEnv != "" {
		a.Options = append(a.Options, [2]any{"authorizationEnv", req.AuthorizationEnv})
	}
	if code, handled := graphImportCommand(ctx, a, dist, nil, false); handled {
		return code
	}
	fmt.Println(`{"handled":false}`)
	return 0
}
