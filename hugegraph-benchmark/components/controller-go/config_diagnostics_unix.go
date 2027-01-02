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

//go:build unix

package main

import (
	"encoding/json"
	"math"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// Use the catalog to explain structural failures. This path is diagnostic
// only. A declined value must never become an executable request.
type configDiagnostics struct {
	issues     []json.RawMessage
	fatal      bool
	incomplete bool
	defs       map[string]*configRule
}

func (d *configDiagnostics) add(issue json.RawMessage, fatal bool) {
	d.issues = append(d.issues, issue)
	d.fatal = d.fatal || fatal
}
func (d *configDiagnostics) literal(values []any, path []any) {
	names := []string{}
	for _, v := range values {
		wire, _ := jsJSON(v)
		names = append(names, string(wire))
	}
	msg := "Invalid option: expected one of " + strings.Join(names, "|")
	if len(names) == 1 {
		msg = "Invalid input: expected " + names[0]
	}
	d.add(evRecord("code values path message", "invalid_value", values, path, msg), true)
}
func (d *configDiagnostics) number(n float64, rule *configRule, path []any) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		name := "NaN"
		if math.IsInf(n, 0) {
			name = "Infinity"
		}
		d.add(evRecord("expected code received path message", "number", "invalid_type", name, path, "Invalid input: expected number, received "+name), true)
		return
	}
	if rule.Type == "integer" {
		if n != math.Trunc(n) {
			d.add(evRecord("expected format code path message", "int", "safeint", "invalid_type", path, "Invalid input: expected int, received number"), true)
			return
		}
		if math.Abs(n) > maxJSSafeInteger {
			key, code, sign, text, max := "maximum", "too_big", "<=", "big", float64(maxJSSafeInteger)
			if n < 0 {
				key, code, sign, text, max = "minimum", "too_small", ">=", "small", -max
			}
			d.add(evRecord("code "+key+" note origin inclusive path message", code, max, "Integers must be within the safe integer range.", "int", true, path, "Too "+text+": expected int to be "+sign+evString(max)), false)
		}
	}
	if rule.ExclusiveMinimum != nil && n <= *rule.ExclusiveMinimum {
		d.add(evRecord("origin code minimum inclusive path message", "number", "too_small", *rule.ExclusiveMinimum, false, path, "Too small: expected number to be >"+evString(*rule.ExclusiveMinimum)), false)
	}
	if rule.Minimum != nil && n < *rule.Minimum {
		d.add(evRecord("origin code minimum inclusive path message", "number", "too_small", *rule.Minimum, true, path, "Too small: expected number to be >="+evString(*rule.Minimum)), false)
	}
	if rule.Maximum != nil && n > *rule.Maximum {
		d.add(evRecord("origin code maximum inclusive path message", "number", "too_big", *rule.Maximum, true, path, "Too big: expected number to be <="+evString(*rule.Maximum)), false)
	}
}
func (d *configDiagnostics) union(rules []*configRule, raw json.RawMessage, path []any) {
	branches := make([][]json.RawMessage, 0, len(rules))
	selected := -1
	for i, rule := range rules {
		sub := configDiagnostics{defs: d.defs}
		if rule.Defs != nil {
			sub.defs = rule.Defs
		}
		sub.check(rule, raw, []any{})
		if sub.incomplete {
			d.incomplete = true
			return
		}
		if len(sub.issues) == 0 {
			return
		}
		if !sub.fatal {
			if selected == -1 {
				selected = i
			} else {
				selected = -2
			}
		}
		branches = append(branches, sub.issues)
	}
	// The contract reports a single structurally matching alternative
	// directly. A fully rejected union retains all relative branch paths.
	if selected >= 0 {
		old := d.defs
		if rules[selected].Defs != nil {
			d.defs = rules[selected].Defs
		}
		d.check(rules[selected], raw, path)
		d.defs = old
		return
	}
	d.add(evRecord("code errors path message", "invalid_union", branches, path, "Invalid input"), true)
}

// A discriminated union only evaluates the branch selected by the
// literal shared by every arm (for example model in the HTTP load).
func (d *configDiagnostics) discriminator(options []*configRule, raw json.RawMessage, obj evidenceObject, path []any) {
	for _, field := range options[0].properties {
		if field.rule.Const == nil {
			continue
		}
		choices := []string{}
		for _, branch := range options {
			for _, property := range branch.properties {
				if property.name != field.name {
					continue
				}
				var text string
				if json.Unmarshal(property.rule.Const, &text) == nil {
					choices = append(choices, text)
				}
				break
			}
		}
		if len(choices) != len(options) {
			continue
		}
		if index := slices.Index(choices, asText(obj[field.name])); index >= 0 {
			d.check(options[index], raw, path)
			return
		}
		path = append(slices.Clone(path), field.name)
		message := "Invalid discriminator value. Expected '" + strings.Join(choices, "' | '") + "'"
		d.add(evRecord("code errors note discriminator options path message", "invalid_union", []any{}, "No matching discriminator", field.name, choices, path, message), true)
		return
	}
	d.incomplete = true
}

func (d *configDiagnostics) check(rule *configRule, raw json.RawMessage, path []any) {
	if len(path) > 64 || len(d.issues) >= 512 || rule == nil || d.incomplete {
		d.incomplete = true
		return
	}
	if rule.Ref != "" {
		ref := d.defs[strings.TrimPrefix(rule.Ref, "#/$defs/")]
		if ref == nil {
			d.incomplete = true
			return
		}
		// In particular, a z.json() body is already a JSON value. Do not
		// recursively enumerate its alternate schemas when it is valid.
		if _, ok := ref.normalize(raw, d.defs, len(path)); ok {
			return
		}
		rule = ref
	}
	if options := rule.AnyOf; len(options) > 0 {
		if len(options) == 2 && options[1].Type == "null" {
			if string(raw) != "null" {
				d.check(options[0], raw, path)
			}
		} else {
			d.union(options, raw, path)
		}
		return
	}
	var value any
	if raw != nil {
		_ = json.Unmarshal(raw, &value)
	}
	if rule.Const != nil {
		var expected any
		_ = json.Unmarshal(rule.Const, &expected)
		if !evSame(expected, value) {
			d.literal([]any{expected}, path)
		}
		return
	}
	if len(rule.Enum) > 0 {
		if !slices.Contains(rule.Enum, asText(value)) {
			items := []any{}
			for _, v := range rule.Enum {
				items = append(items, v)
			}
			d.literal(items, path)
		}
		return
	}
	expected, received := rule.Type, "null"
	if expected == "integer" {
		expected = "number"
	}
	switch value.(type) {
	case []any:
		received = "array"
	case evidenceObject:
		received = "object"
	case float64:
		received = "number"
	case string:
		received = "string"
	case bool:
		received = "boolean"
	}
	if raw == nil {
		received = "undefined"
	}
	if len(rule.OneOf) > 0 {
		if received != "object" {
			d.add(evRecord("code expected path message", "invalid_type", "object", path, "Invalid input: expected object, received "+received), true)
			return
		}
		d.discriminator(rule.OneOf, raw, asObject(value), path)
		return
	}
	if received != expected {
		if rule.dictionary != nil {
			expected = "record"
		}
		d.add(evRecord("expected code path message", expected, "invalid_type", path, "Invalid input: expected "+expected+", received "+received), true)
		return
	}
	switch expected {
	case "number":
		d.number(value.(float64), rule, path)
	case "string":
		// The pinned schema library measures code points, like configRule.normalize.
		length := utf8.RuneCountInString(asText(value))
		if rule.MinLength != nil && length < *rule.MinLength {
			d.add(evRecord("origin code minimum inclusive path message", "string", "too_small", *rule.MinLength, true, path, "Too small: expected string to have >="+evString(*rule.MinLength)+" characters"), false)
		}
		if rule.MaxLength != nil && length > *rule.MaxLength {
			d.add(evRecord("origin code maximum inclusive path message", "string", "too_big", *rule.MaxLength, true, path, "Too big: expected string to have <="+evString(*rule.MaxLength)+" characters"), false)
		}
		if rule.Format == "uri" {
			text := strings.Trim(asText(value), ecmaWhitespace)
			u, err := url.Parse(text)
			if err == nil && u.Scheme == "" || err != nil && !strings.Contains(text, ":") {
				d.add(evRecord("code format path message", "invalid_format", "url", path, "Invalid URL"), false)
			}
		}
		for _, pattern := range rule.patterns {
			if !pattern.MatchString(asText(value)) {
				re := "/" + pattern.String() + "/"
				d.add(evRecord("origin code format pattern path message", "string", "invalid_format", "regex", re, path, "Invalid string: must match pattern "+re), false)
			}
		}
	case "array":
		var rows []json.RawMessage
		if json.Unmarshal(raw, &rows) != nil {
			d.incomplete = true
			return
		}
		if rule.MinItems != nil && len(rows) < *rule.MinItems {
			d.add(evRecord("origin code minimum inclusive path message", "array", "too_small", *rule.MinItems, true, path, "Too small: expected array to have >="+evString(*rule.MinItems)+" items"), false)
		}
		if rule.MaxItems != nil && len(rows) > *rule.MaxItems {
			d.add(evRecord("origin code maximum inclusive path message", "array", "too_big", *rule.MaxItems, true, path, "Too big: expected array to have <="+evString(*rule.MaxItems)+" items"), false)
			return
		}
		for i, v := range rows {
			child := rule.item
			if i < len(rule.PrefixItems) {
				child = rule.PrefixItems[i]
			}
			d.check(child, v, append(slices.Clone(path), i))
			if d.incomplete {
				return
			}
		}
	case "object":
		object, err := readGraphState(raw)
		if err != nil {
			d.incomplete = true
			return
		}
		if rule.dictionary != nil {
			for _, f := range object.fields {
				d.check(rule.dictionary, f.value, append(slices.Clone(path), reportInputString(f.key)))
				if d.incomplete {
					return
				}
			}
			return
		}
		known := map[string]bool{}
		for _, p := range rule.properties {
			known[p.name] = true
			v := object.get(p.name)
			if v != nil || p.required && p.rule.Default == nil {
				d.check(p.rule, v, append(slices.Clone(path), p.name))
			}
		}
		unexpected, quoted := []string{}, []string{}
		for _, field := range object.fields {
			key := reportInputString(field.key)
			if !known[key] {
				unexpected = append(unexpected, key)
				q, _ := jsJSON(key)
				quoted = append(quoted, string(q))
			}
		}
		if len(unexpected) > 0 && string(rule.AdditionalProperties) == "false" {
			label := "Unrecognized keys: "
			if len(unexpected) == 1 {
				label = "Unrecognized key: "
			}
			d.add(evRecord("code keys path message", "unrecognized_keys", unexpected, path, label+strings.Join(quoted, ", ")), true)
		}
	}
}
func (d *configDiagnostics) problem(code, message string) error {
	f := checkpointFault(code, message, 2)
	f.Details = joinConfigArray(d.issues)
	return f
}

func schemaDiagnostic(file string, raw json.RawMessage, contracts map[string]json.RawMessage, names ...string) error {
	if len(raw) > 1<<20 || !json.Valid(raw) || unpairedJSONSurrogate(raw) {
		return errProtocolCompatibility
	}
	rules := make([]*configRule, 0, len(names))
	for _, name := range names {
		rule, ok := readConfigRule(contracts[name])
		if !ok {
			return errProtocolCompatibility
		}
		rules = append(rules, rule)
	}
	d := configDiagnostics{}
	if len(rules) == 1 {
		d.defs = rules[0].Defs
		d.check(rules[0], raw, []any{})
	} else {
		d.union(rules, raw, []any{})
	}
	if d.incomplete || len(d.issues) == 0 {
		return errProtocolCompatibility
	}
	return &configProblem{"SCHEMA_INVALID", "Schema validation failed: " + file, 2, joinConfigArray(d.issues)}
}

func runtimeSpecProblem(file string, raw, contract json.RawMessage) error {
	rule, ok := readConfigRule(contract)
	if !ok || !json.Valid(raw) {
		return errProtocolCompatibility
	}
	d := configDiagnostics{}
	d.check(rule, raw, []any{})
	if !d.fatal {
		b := asObject(evDecode(raw)["budgets"])
		if 3*evNumber(b, "handshakeMs") > evNumber(b, "wallMs") {
			d.add(evRecord("code message path", "custom", "Three runtime handshakes must fit within wallMs", []string{}), false)
		}
		if evNumber(b, "maxRawBytes") >= evNumber(b, "maxEvidenceBytes") {
			d.add(evRecord("code message path", "custom", "Raw output must leave room for locked runtime and sources", []string{}), false)
		}
	}
	if len(d.issues) == 0 {
		return errProtocolCompatibility
	}
	return d.problem("SCHEMA_INVALID", "Schema validation failed: "+file)
}

const invalidPresetOptions = "Use a new --out and a positive integer --budget-ms (at most seven days)"

func presetOptionProblem(raw, contract json.RawMessage) error {
	rule, ok := readConfigRule(contract)
	if !ok || !json.Valid(raw) {
		return errProtocolCompatibility
	}
	id := evText(evDecode(raw), "preset")
	if id != "" && !slices.Contains(httpPresetIDs, id) {
		f := checkpointFault("HTTP_PRESET_UNKNOWN", "Unknown HTTP preset", 2)
		f.Details = evRecord("requested available suggestion", id, httpPresetIDs, "hgbench http preset list")
		return f
	}
	d := configDiagnostics{}
	d.check(rule, raw, []any{})
	if len(d.issues) == 0 {
		return errProtocolCompatibility
	}
	return d.problem("HTTP_PRESET_OPTIONS_INVALID", invalidPresetOptions)
}
