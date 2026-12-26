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
	"encoding/json"
	"net/url"
	"os"
	"strings"
)

type graphReferenceParameter struct {
	ID, Stratum          string
	Source, Target, Rule json.RawMessage
}

type graphQueryTarget struct {
	Vertices, Traversers, Gremlin, Alias string
	Pools                                map[string][]graphReferenceParameter
}

type graphPoolRequest struct {
	ID      string          `json:"id"`
	Stratum string          `json:"stratum"`
	Method  string          `json:"method"`
	URL     string          `json:"url"`
	Body    any             `json:"body"`
	Status  int             `json:"expectedStatus"`
	Rule    json.RawMessage `json:"rule"`
}

type graphPoolCase struct {
	ID     string             `json:"id"`
	Body   any                `json:"body"`
	Status int                `json:"expectedStatus"`
	Checks json.RawMessage    `json:"checks"`
	Pool   []graphPoolRequest `json:"requestPool"`
}

// The vertex resource uses encodeURIComponent; traverser parameters use
// URLSearchParams form encoding. They differ for spaces and punctuation.
var graphPathEscapes = strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*")
var graphFormEscapes = strings.NewReplacer("~", "%7E", "%2A", "*")

func (t *graphQueryTarget) request(id string, p graphReferenceParameter) (graphPoolRequest, error) {
	var rule struct {
		Kind, Label        string
		ID, Source, Target json.RawMessage
		Absent             bool
		Allowed            []json.RawMessage
		Count              int
	}
	r := graphPoolRequest{ID: p.ID, Stratum: p.Stratum, Method: "GET", Status: 200, Rule: p.Rule}
	if err := json.Unmarshal(p.Rule, &rule); err != nil {
		return r, err
	}
	const query = "?direction=OUT&label=person_knows_person&max_degree=-1"
	form := func(v json.RawMessage) string { return graphFormEscapes.Replace(url.QueryEscape(string(v))) }
	var pointer string
	switch id {
	case "point":
		if rule.Kind != "vertex" || !bytes.Equal(rule.ID, p.Source) || rule.Label != "person" {
			return r, invalidConfig("GRAPH_REFERENCE", "Point reference identity mismatch")
		}
		r.URL = t.Vertices + graphPathEscapes.Replace(url.QueryEscape(string(p.Source)))
		if rule.Absent {
			r.Status = 404
		}
	case "gremlin-neighbors":
		if rule.Kind != "id-set" || rule.Count != min(100, len(rule.Allowed)) {
			return r, invalidConfig("GRAPH_REFERENCE", "Invalid Gremlin neighbor reference")
		}
		r.Method, r.URL, pointer = "POST", t.Gremlin, "/result/data"
		r.Body = struct {
			Gremlin  string                     `json:"gremlin"`
			Language string                     `json:"language"`
			Aliases  map[string]string          `json:"aliases"`
			Bindings map[string]json.RawMessage `json:"bindings"`
		}{"g.V(userId).out('person_knows_person').id().limit(100)", "gremlin-groovy", map[string]string{"g": t.Alias}, map[string]json.RawMessage{"userId": p.Source}}
	case "common":
		if len(p.Target) == 0 || rule.Kind != "id-set" {
			return r, invalidConfig("GRAPH_REFERENCE", "Common-neighbor pair missing")
		}
		r.URL = t.Traversers + "sameneighbors" + query + "&vertex=" + form(p.Source) + "&other=" + form(p.Target) + "&limit=100"
		pointer = "/same_neighbors"
	case "neighbors":
		if rule.Kind != "id-set" {
			return r, invalidConfig("GRAPH_REFERENCE", "Neighbor set missing")
		}
		r.URL = t.Traversers + "kout" + query + "&source=" + form(p.Source) + "&max_depth=1&nearest=true&capacity=-1&limit=100"
		pointer = "/vertices"
	case "shortest":
		if len(p.Target) == 0 || rule.Kind != "shortest-path" || !bytes.Equal(rule.Source, p.Source) || !bytes.Equal(rule.Target, p.Target) {
			return r, invalidConfig("GRAPH_REFERENCE", "Path endpoints differ")
		}
		r.URL = t.Traversers + "shortestpath" + query + "&source=" + form(p.Source) + "&target=" + form(p.Target) + "&max_depth=3&skip_degree=0&capacity=-1&with_vertex=false&with_edge=false"
		pointer = "/path"
	}
	if rule.Kind == "id-set" {
		unique := make(map[string]struct{}, len(rule.Allowed))
		for _, v := range rule.Allowed {
			unique[string(v)] = struct{}{}
		}
		if len(unique) != len(rule.Allowed) || rule.Count != min(100, len(rule.Allowed)) {
			return r, invalidConfig("GRAPH_REFERENCE", "Reference set must be unique and complete before limit 100")
		}
	}
	if pointer != "" {
		fields, err := readGraphState(r.Rule)
		if err != nil {
			return r, err
		}
		fields.set("pointer", pointer)
		r.Rule = fields.wire()
	}
	return r, nil
}

func (t *graphQueryTarget) cases() ([]graphPoolCase, error) {
	out := make([]graphPoolCase, 0, len(graphQueryCases))
	for _, id := range graphQueryCases {
		params := t.Pools[id]
		c := graphPoolCase{ID: id, Status: 200, Checks: json.RawMessage(`[{"pointer":"","equals":null}]`), Pool: make([]graphPoolRequest, 0, len(params))}
		for _, p := range params {
			request, err := t.request(id, p)
			if err != nil {
				return nil, err
			}
			c.Pool = append(c.Pool, request)
		}
		out = append(out, c)
	}
	return out, nil
}

func graphCasesCommand() int {
	var t graphQueryTarget
	if err := json.NewDecoder(os.Stdin).Decode(&t); err != nil {
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	cases, err := t.cases()
	if err != nil {
		if e, ok := err.(*configProblem); ok {
			return commandError(e.Code, e.Message, e.ExitCode)
		}
		return commandError("INTERNAL_ERROR", err.Error(), 6)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if enc.Encode(cases) != nil {
		return 6
	}
	return 0
}
