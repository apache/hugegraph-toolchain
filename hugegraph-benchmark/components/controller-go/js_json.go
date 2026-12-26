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
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

func jsJSON(value any) ([]byte, error) {
	line, err := jsJSONLine(value, false)
	return bytes.TrimSuffix(line, []byte{'\n'}), err
}

func jsJSONLine(value any, pretty bool) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if pretty {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	src := buf.Bytes()
	if !bytes.Contains(src, []byte(`\u2028`)) && !bytes.Contains(src, []byte(`\u2029`)) {
		return src, nil
	}
	// ECMAScript emits actual line/paragraph separators. Only convert an
	// escape token, never the literal six-character string backslash-u2028.
	dst := src[:0]
	for i := 0; i < len(src); i++ {
		if src[i] == '\\' && i+1 < len(src) {
			if bytes.HasPrefix(src[i:], []byte(`\u2028`)) {
				dst = append(dst, "\u2028"...)
				i += 5
				continue
			}
			if bytes.HasPrefix(src[i:], []byte(`\u2029`)) {
				dst = append(dst, "\u2029"...)
				i += 5
				continue
			}
			dst = append(dst, src[i], src[i+1])
			i++
			continue
		}
		dst = append(dst, src[i])
	}
	return dst, nil
}

func valueDigest(v any) (string, error) {
	body, err := jsJSON(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

func workflowValueDigest(in *json.Decoder, out *json.Encoder, raw json.RawMessage) (string, error) {
	return sourceValueDigest(raw, func(step planSourceStep, value any) error {
		if err := out.Encode(step); err != nil {
			return err
		}
		return in.Decode(value)
	})
}

func sourceValueDigest(raw json.RawMessage, source planSource) (string, error) {
	var obj any
	if len(raw) > 0 && !escapedSurrogate.Match(raw) && json.Unmarshal(raw, &obj) == nil {
		if wire, ok := protocolJSON(obj); ok {
			return valueDigest(wire)
		}
	}
	// Historical, user-defined keys may require the v1 ICU collation.
	var sum string
	if err := source(planSourceStep{Action: "digest", Value: raw}, &sum); err != nil {
		return "", err
	}
	if !digestPattern.MatchString(sum) {
		return "", errors.New("Invalid workflow identity digest")
	}
	return sum, nil
}

// The job writer and the independent context reader must bind identical
// bytes, even for user-defined mapping properties.
func protocolJSON(value any) (json.RawMessage, bool) {
	if plainConfig(value) {
		wire, err := jsJSON(value)
		return wire, err == nil
	}
	return orderedConfig(value)
}

// Compare the ASCII identifiers used by component protocols in the same
// order as localeCompare, including e.g. goarch before goVersion. Numeric
// property names are enumerated first by JSON.stringify, regardless of sort.
var protocolKey = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func compareProtocolNames(a, b string) int {
	if ai, bi := configIndex(a), configIndex(b); ai != bi {
		if ai < bi {
			return -1
		}
		return 1
	}
	// ICU primary order for this alphabet is underscore, dash, dot, digits,
	// then letters. Lowercase sorts before uppercase at the tertiary level.
	key := func(s string) string { return strings.ReplaceAll(strings.ToLower(s), "_", "!") }
	if n := strings.Compare(key(a), key(b)); n != 0 {
		return n
	}
	return strings.Compare(b, a)
}

func orderedConfig(value any) (json.RawMessage, bool) {
	return orderedConfigValue(value, false)
}

// v1 Loader extensions can include operator-defined field names. A single
// member has no ordering ambiguity. For a frozen job the common Han/ASCII
// extension order is usable only when it reproduces the original digest.
// Never choose this order when signing a new, locale-dependent document.
var hanLoaderKey = regexp.MustCompile(`^[\x{4E00}-\x{9FFF}][\x{4E00}-\x{9FFF}A-Za-z0-9_.-]*$`)

func orderedConfigValue(value any, frozenLoader bool) (json.RawMessage, bool) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			if k == "__proto__" || len(v) > 1 && !protocolKey.MatchString(k) && !(frozenLoader && hanLoaderKey.MatchString(k)) {
				return nil, false
			}
			keys = append(keys, k)
		}
		slices.SortFunc(keys, compareProtocolNames)
		object := newGraphState()
		for _, key := range keys {
			child, ok := orderedConfigValue(v[key], frozenLoader)
			if !ok {
				return nil, false
			}
			object.set(key, child)
		}
		return object.wire(), true
	case []any:
		items := make([]json.RawMessage, len(v))
		for i, element := range v {
			data, ok := orderedConfigValue(element, frozenLoader)
			if !ok {
				return nil, false
			}
			items[i] = data
		}
		return joinConfigArray(items), true
	case float64:
		if v == 0 {
			return json.RawMessage("0"), true
		}
	}
	wire, err := jsJSON(value)
	return wire, err == nil
}

var plainConfigKey = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)

// v1 permits arbitrary JSON configuration keys. The original writer sorts
// them with localeCompare, then JSON.stringify enumerates integer keys first.
// Only use the byte-order encoder when the two orders agree. The compatibility
// validator handles other key sets before any execution directory is reserved.
func plainConfig(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k, child := range v {
			if !plainConfigKey.MatchString(k) || !plainConfig(child) {
				return false
			}
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for i := 1; i < len(keys); i++ {
			if strings.ToLower(keys[i-1]) >= strings.ToLower(keys[i]) {
				return false
			}
		}
	case []any:
		for _, child := range v {
			if !plainConfig(child) {
				return false
			}
		}
	case float64:
		if v == 0 && math.Signbit(v) {
			return false
		}
	}
	return true
}

func objectFields(v any, required, optional []string) (map[string]any, bool) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	allowed := map[string]bool{}
	for _, k := range required {
		if _, ok := obj[k]; !ok {
			return nil, false
		}
		allowed[k] = true
	}
	for _, k := range optional {
		allowed[k] = true
	}
	for k := range obj {
		if !allowed[k] {
			return nil, false
		}
	}
	return obj, true
}

func withinInt(v any, low, high float64) bool {
	x, ok := v.(float64)
	return ok && math.Trunc(x) == x && x >= low && x <= high
}

var (
	taskName      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

var decimalHTTPOption = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// Options arrive as CLI strings, decoded JSON numbers or native workflow budgets. Preserve
// Number() for alternate decimal / integer spellings and the normal budget error.
func optionNumber(v any) (float64, bool) {
	n, ok := v.(float64)
	if budget, native := v.(int64); native {
		return float64(budget), true
	}
	if s, text := v.(string); text {
		s = strings.Trim(s, ecmaWhitespace)
		switch {
		case s == "":
			n, ok = 0, true
		case decimalHTTPOption.MatchString(s):
			value, err := strconv.ParseFloat(s, 64)
			n, ok = value, err == nil
		case strings.HasPrefix(s, "0"):
			if len(s) > 2 && strings.ContainsRune("xXbBoO", rune(s[1])) && !strings.Contains(s, "_") {
				value, err := strconv.ParseUint(s, 0, 64)
				n, ok = float64(value), err == nil
			}
		}
	}
	return n, ok
}

// v1 serializes validated config properties in schema order, independently of
// the sorted representation used for identity hashes.
func orderedObjectJSON(obj map[string]any, fields string) json.RawMessage {
	out := []byte{'{'}
	for _, key := range strings.Fields(fields) {
		v, ok := obj[key]
		if !ok {
			continue
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = append(out, '"')
		out = append(out, key...)
		out = append(out, '"', ':')
		b, _ := jsJSON(v)
		out = append(out, b...)
	}
	return append(out, '}')
}

func objectPrototypeName(name string) bool {
	switch name {
	case "__proto__", "constructor", "toString", "valueOf", "hasOwnProperty", "isPrototypeOf", "toLocaleString", "propertyIsEnumerable", "__defineGetter__", "__defineSetter__", "__lookupGetter__", "__lookupSetter__":
		return true
	}
	return false
}

func limitedMessage(text string, limit int) string {
	units := utf16.Encode([]rune(text))
	if len(units) > limit {
		return string(utf16.Decode(units[:limit]))
	}
	return text
}

type evidenceObject = map[string]any

func asObject(v any) evidenceObject { o, _ := v.(evidenceObject); return o }
func asList(v any) []any            { a, _ := v.([]any); return a }
func asText(v any) string           { s, _ := v.(string); return s }

func evidenceSHA(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
