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
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Historical project states have observable JSON.parse / JSON.stringify
// semantics. Preserve insertion order, promote array-index keys, and override
// existing report paths in place. Keep isolated UTF-16 halves with the SDK.
func reusedProjectReport(raw json.RawMessage, dir string) (json.RawMessage, bool) {
	if !utf8.Valid(raw) || unpairedJSONSurrogate(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	body, err := replayJSONValue(decoder, nil, 0)
	if err != nil {
		return nil, false
	}
	state, err := readGraphState(body)
	if err != nil {
		return nil, false
	}
	state.set("reportJson", filepath.Join(dir, "report", "report.json"))
	state.set("reportHtml", filepath.Join(dir, "report", "report.html"))
	state.set("reused", true)
	return state.wire(), true
}

func replayJSONValue(d *json.Decoder, src []byte, depth int) (json.RawMessage, error) {
	return orderedReplayValue(d, src, depth, false)
}

func orderedReplayValue(d *json.Decoder, src []byte, depth int, canonical bool) (json.RawMessage, error) {
	if !canonical && depth > 256 {
		return nil, errProtocolCompatibility
	}
	start := d.InputOffset()
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch value := token.(type) {
	case json.Delim:
		switch value {
		case '[':
			var list []json.RawMessage
			for d.More() {
				item, err := orderedReplayValue(d, src, depth+1, canonical)
				if err != nil {
					return nil, err
				}
				list = append(list, item)
			}
			_, err = d.Token()
			return joinConfigArray(list), err
		case '{':
			values := map[string]json.RawMessage{}
			var keys []string
			var units map[string][]uint16
			if canonical {
				units = make(map[string][]uint16)
			}
			for d.More() {
				keyStart := d.InputOffset()
				key, err := d.Token()
				if err != nil {
					return nil, err
				}
				name, ok := key.(string)
				if !ok {
					return nil, errProtocolCompatibility
				}
				encoded, err := replayString(d, src, keyStart, name)
				if err != nil {
					return nil, err
				}
				k := string(encoded)
				if _, exists := values[k]; !exists {
					keys = append(keys, k)
					if canonical {
						units[k] = comparisonKeyUnits(encoded, name)
					}
				}
				values[k], err = orderedReplayValue(d, src, depth+1, canonical)
				if err != nil {
					return nil, err
				}
			}
			if _, err = d.Token(); err != nil {
				return nil, err
			}
			sort.SliceStable(keys, func(i, j int) bool {
				a, b := keys[i], keys[j]
				ai, bi := configIndex(a[1:len(a)-1]), configIndex(b[1:len(b)-1])
				if ai != bi {
					return ai < bi
				}
				return canonical && slices.Compare(units[a], units[b]) < 0
			})
			obj := newGraphState()
			for _, k := range keys {
				obj.fields = append(obj.fields, graphStateField{json.RawMessage(k), values[k]})
			}
			return obj.wire(), nil
		}
		return nil, errProtocolCompatibility
	case string:
		return replayString(d, src, start, value)
	case json.Number:
		n, err := value.Float64()
		if math.IsInf(n, 0) {
			return json.RawMessage("null"), nil
		}
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return json.RawMessage("0"), nil
		}
		return jsJSON(n)
	default:
		return jsJSON(value)
	}
}

// encoding/json replaces a lone UTF-16 code unit with U+FFFD. Keep its original
// escape on the wire, including in property names; distinct historical keys
// must not collapse. All complete Unicode scalars use the ordinary encoder.
func replayString(d *json.Decoder, src []byte, start int64, value string) (json.RawMessage, error) {
	if src == nil || !strings.ContainsRune(value, utf8.RuneError) {
		return jsJSON(value)
	}
	raw := bytes.TrimLeft(src[start:d.InputOffset()], ",: \t\r\n")
	text := raw[1 : len(raw)-1]
	i := loneSurrogateOffset(text)
	if i < 0 {
		return jsJSON(value)
	}
	var out bytes.Buffer
	out.WriteByte('"')
	for {
		end := i
		if end < 0 {
			end = len(text)
		}
		if end > 0 {
			quoted := append([]byte{'"'}, text[:end]...)
			var part string
			if err := json.Unmarshal(append(quoted, '"'), &part); err != nil {
				return nil, err
			}
			wire, err := jsJSON(part)
			if err != nil {
				return nil, err
			}
			out.Write(wire[1 : len(wire)-1])
		}
		if i < 0 {
			break
		}
		out.Write(bytes.ToLower(text[i : i+6]))
		text = text[i+6:]
		i = loneSurrogateOffset(text)
	}
	out.WriteByte('"')
	return out.Bytes(), nil
}

// JS sorts object keys by UTF-16 code unit. A lone surrogate in a historical
// property name must retain its position and remain distinct from U+FFFD.
func comparisonKeyUnits(quoted []byte, decoded string) []uint16 {
	if !strings.ContainsRune(decoded, utf8.RuneError) || !unpairedJSONSurrogate(quoted) {
		return utf16.Encode([]rune(decoded))
	}
	text := quoted[1 : len(quoted)-1]
	var units []uint16
	for {
		i := loneSurrogateOffset(text)
		end := i
		if end < 0 {
			end = len(text)
		}
		var part string
		_ = json.Unmarshal(append(append([]byte{'"'}, text[:end]...), '"'), &part)
		units = append(units, utf16.Encode([]rune(part))...)
		if i < 0 {
			return units
		}
		n, _ := strconv.ParseUint(string(text[i+2:i+6]), 16, 16)
		units = append(units, uint16(n))
		text = text[i+6:]
	}
}
