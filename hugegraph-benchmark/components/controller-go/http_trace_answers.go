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
	"strings"
)

type traceRule struct {
	kind, id, label, source, target string
	absent                          bool
	count, distance                 int
	allowed                         map[string]bool
	edges                           map[[2]string]bool
}

func newTraceRule(raw map[string]any) (traceRule, bool) {
	var r traceRule
	if !referenceRule(raw) {
		return r, false
	}
	r.kind = raw["kind"].(string)
	switch r.kind {
	case "vertex":
		r.id, r.label, r.absent = raw["id"].(string), raw["label"].(string), raw["absent"].(bool)
	case "id-set":
		r.count = int(raw["count"].(float64))
		r.allowed = map[string]bool{}
		for _, s := range raw["allowed"].([]any) {
			r.allowed[s.(string)] = true
		}
	case "shortest-path":
		r.distance = int(raw["distance"].(float64))
		r.source, r.target = raw["source"].(string), raw["target"].(string)
		r.edges = map[[2]string]bool{}
		for _, e := range raw["edges"].([]any) {
			pair := e.([]any)
			r.edges[[2]string{pair[0].(string), pair[1].(string)}] = true
		}
	}
	return r, true
}

// This checks the retained answer projection independently of the runner.
func (r traceRule) accepts(v any) bool {
	if r.kind == "vertex" {
		obj, ok := v.(map[string]any)
		if !ok {
			return false
		}
		if !r.absent {
			return obj["id"] == r.id && obj["label"] == r.label
		}
		exception, _ := obj["exception"].(string)
		message, _ := obj["message"].(string)
		return strings.HasSuffix(exception, "NotFoundException") && strings.Contains(strings.ToLower(message), "vertex")
	}
	ids, ok := v.([]any)
	if !ok {
		return false
	}
	if r.kind == "id-set" && len(ids) != r.count {
		return false
	}
	if r.kind == "shortest-path" {
		if r.distance == -1 {
			return len(ids) == 0
		}
		if len(ids) != r.distance+1 || ids[0] != r.source || ids[len(ids)-1] != r.target {
			return false
		}
	}
	seen := make(map[string]bool, len(ids))
	previous := ""
	for i, v := range ids {
		id, ok := v.(string)
		if !ok || id == "" || seen[id] || (r.kind == "id-set" && !r.allowed[id]) || (r.kind == "shortest-path" && i > 0 && !r.edges[[2]string{previous, id}]) {
			return false
		}
		seen[id] = true
		previous = id
	}
	return true
}

func matchingTraceDigests(value any, expected []string) bool {
	checks, ok := value.([]any)
	if !ok || len(checks) != len(expected) {
		return false
	}
	for i, item := range checks {
		d, ok := item.(map[string]any)
		if !ok || len(d) != 2 || d["present"] != true || d["sha256"] != expected[i] {
			return false
		}
	}
	return true
}
