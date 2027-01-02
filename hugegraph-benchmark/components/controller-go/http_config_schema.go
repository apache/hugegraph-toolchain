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
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const ecmaWhitespace = " \t\r\n\v\f\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

// The packaged command catalog contains the same schemas used for discovery.
// Apply defaults and emit object fields in declaration order, including when
// an older profile presents its fields in a different order.
type configRule struct {
	Type, Format, Pattern                                   string
	Schema                                                  string `json:"$schema"`
	PropertyNames                                           json.RawMessage
	Ref                                                     string                 `json:"$ref"`
	Defs                                                    map[string]*configRule `json:"$defs"`
	Const, Default, Properties, Items, AdditionalProperties json.RawMessage
	Required, Enum                                          []string
	AnyOf, OneOf, PrefixItems                               []*configRule
	AllOf                                                   []struct{ Pattern string }
	Minimum, Maximum, ExclusiveMinimum                      *float64
	MinLength, MaxLength, MinItems, MaxItems                *int
	properties                                              []configProperty
	item                                                    *configRule
	dictionary                                              *configRule
	patterns                                                []*regexp.Regexp
}

type configProperty struct {
	name     string
	required bool
	rule     *configRule
}

func readConfigRule(raw json.RawMessage) (*configRule, bool) {
	var rule configRule
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rule) != nil || !rule.prepare() {
		return nil, false
	}
	return &rule, true
}

func (r *configRule) prepare() bool {
	if r.Format != "" && r.Format != "uri" || r.Ref != "" && !strings.HasPrefix(r.Ref, "#/$defs/") {
		return false
	}
	if r.PropertyNames != nil {
		var keys map[string]string
		if json.Unmarshal(r.PropertyNames, &keys) != nil || len(keys) != 1 || keys["type"] != "string" {
			return false
		}
	}
	exprs := []string{}
	if r.Pattern != "" {
		exprs = append(exprs, r.Pattern)
	}
	for _, part := range r.AllOf {
		if r.Type != "string" || part.Pattern == "" {
			return false
		}
		exprs = append(exprs, part.Pattern)
	}
	for _, expr := range exprs {
		re, err := regexp.Compile(expr)
		if err != nil {
			return false
		}
		r.patterns = append(r.patterns, re)
	}
	if r.Properties != nil {
		obj, err := readGraphState(r.Properties)
		if err != nil {
			return false
		}
		for _, f := range obj.fields {
			var name string
			if json.Unmarshal(f.key, &name) != nil {
				return false
			}
			child, ok := readConfigRule(f.value)
			if !ok {
				return false
			}
			r.properties = append(r.properties, configProperty{name, slices.Contains(r.Required, name), child})
		}
	}
	if len(r.Items) > 0 && r.Items[0] == '{' {
		child, ok := readConfigRule(r.Items)
		if !ok {
			return false
		}
		r.item = child
	}
	if len(r.AdditionalProperties) > 0 && r.AdditionalProperties[0] == '{' {
		child, ok := readConfigRule(r.AdditionalProperties)
		if !ok {
			return false
		}
		r.dictionary = child
	}
	for _, list := range [][]*configRule{r.AnyOf, r.OneOf, r.PrefixItems} {
		for _, v := range list {
			if v == nil || !v.prepare() {
				return false
			}
		}
	}
	for _, v := range r.Defs {
		if v == nil || !v.prepare() {
			return false
		}
	}
	return true
}

func configLength(n int, low, high *int) bool {
	return (low == nil || n >= *low) && (high == nil || n <= *high)
}

func (r *configRule) normalize(raw json.RawMessage, defs map[string]*configRule, depth int) (json.RawMessage, bool) {
	if len(raw) == 0 || depth > 256 {
		return nil, false
	}
	if r.Ref != "" {
		sub := defs[strings.TrimPrefix(r.Ref, "#/$defs/")]
		if sub == nil {
			return nil, false
		}
		return sub.normalize(raw, defs, depth+1)
	}
	options := r.AnyOf
	if len(options) == 0 {
		options = r.OneOf
	}
	for _, o := range options {
		if v, ok := o.normalize(raw, defs, depth+1); ok {
			return v, true
		}
	}
	if len(options) > 0 {
		return nil, false
	}
	var v any
	switch r.Type {
	case "object":
		return r.object(raw, defs, depth)
	case "array":
		if raw[0] != '[' {
			return nil, false
		}
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil || !configLength(len(items), r.MinItems, r.MaxItems) {
			return nil, false
		}
		for i, b := range items {
			sub := r.item
			if i < len(r.PrefixItems) {
				sub = r.PrefixItems[i]
			}
			if sub == nil {
				return nil, false
			}
			var ok bool
			items[i], ok = sub.normalize(b, defs, depth+1)
			if !ok {
				return nil, false
			}
		}
		return joinConfigArray(items), true
	case "null":
		return raw, bytes.Equal(raw, []byte("null"))
	case "boolean":
		if !bytes.Equal(raw, []byte("true")) && !bytes.Equal(raw, []byte("false")) {
			return nil, false
		}
		v = raw[0] == 't'
	case "string":
		if raw[0] != '"' {
			return nil, false
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, false
		}
		if r.Format == "uri" {
			s = strings.Trim(s, ecmaWhitespace)
			if _, ok := configURL(s); !ok {
				return nil, false
			}
		}
		for _, pattern := range r.patterns {
			if !pattern.MatchString(s) {
				return nil, false
			}
		}
		if len(r.Enum) > 0 && !slices.Contains(r.Enum, s) {
			return nil, false
		}
		if r.MinLength != nil || r.MaxLength != nil {
			size := utf8.RuneCountInString(s)
			if !configLength(size, r.MinLength, r.MaxLength) {
				return nil, false
			}
		}
		v = s
	case "number", "integer":
		n, err := strconv.ParseFloat(string(raw), 64)
		if err != nil || math.IsInf(n, 0) || math.IsNaN(n) || r.Type == "integer" && !withinInt(n, -maxJSSafeInteger, maxJSSafeInteger) {
			return nil, false
		}
		if r.Minimum != nil && n < *r.Minimum || r.Maximum != nil && n > *r.Maximum || r.ExclusiveMinimum != nil && n <= *r.ExclusiveMinimum {
			return nil, false
		}
		// SDK callers can distinguish negative zero even though JSON.stringify cannot.
		if n == 0 && math.Signbit(n) {
			return nil, false
		}
		v = n
	default:
		return nil, false
	}
	wire, err := jsJSON(v)
	if err != nil || r.Const != nil && !bytes.Equal(wire, r.Const) {
		return nil, false
	}
	return wire, true
}

func joinConfigArray(items []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, v := range items {
		if i != 0 {
			b.WriteByte(',')
		}
		b.Write(v)
	}
	b.WriteByte(']')
	return b.Bytes()
}

func configIndex(name string) uint64 {
	const end = 1<<32 - 1
	n, err := strconv.ParseUint(name, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != name {
		return end
	}
	return n
}

func (r *configRule) object(raw json.RawMessage, defs map[string]*configRule, depth int) (json.RawMessage, bool) {
	if raw[0] != '{' {
		return nil, false
	}
	in, err := readGraphState(raw)
	if err != nil || len(in.fields) != len(in.indices) {
		return nil, false
	}
	out := newGraphState()
	if r.dictionary != nil {
		// ECMAScript enumerates array-index keys first. A z.json() record
		// preserves all other key positions and omits the prototype setter.
		names := make([]string, len(in.fields))
		for name, i := range in.indices {
			names[i] = name
		}
		slices.SortStableFunc(names, func(a, b string) int {
			x, y := configIndex(a), configIndex(b)
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
			return 0
		})
		for _, name := range names {
			if name == "__proto__" {
				continue
			}
			v, ok := r.dictionary.normalize(in.get(name), defs, depth+1)
			if !ok {
				return nil, false
			}
			out.set(name, v)
		}
		return out.wire(), true
	}
	seen := 0
	for _, p := range r.properties {
		v := in.get(p.name)
		if v == nil {
			if p.rule.Default != nil {
				out.set(p.name, p.rule.Default)
				continue
			}
			if p.required {
				return nil, false
			}
			continue
		}
		seen++
		v, ok := p.rule.normalize(v, defs, depth+1)
		if !ok {
			return nil, false
		}
		out.set(p.name, v)
	}
	return out.wire(), seen == len(in.indices)
}
