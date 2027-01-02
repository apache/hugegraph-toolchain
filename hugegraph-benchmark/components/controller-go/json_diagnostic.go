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
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Reuse encoding/json's first syntax error. Only translate known diagnostics
// for the public JSON.parse contract. No repaired input enters validation.
func jsonDiagnostic(raw []byte) string {
	if !utf8.Valid(raw) {
		return ""
	}
	var value json.RawMessage
	syntax, ok := json.Unmarshal(raw, &value).(*json.SyntaxError)
	if !ok {
		return ""
	}
	eof := syntax.Error() == "unexpected end of JSON input"
	where := int(syntax.Offset) - 1
	if eof {
		// A non-JSON sentinel lets the decoder distinguish a missing property,
		// colon or closing delimiter from a missing value at EOF.
		where = len(raw)
		probe := make([]byte, len(raw)+1)
		copy(probe, raw)
		syntax, ok = json.Unmarshal(probe, &value).(*json.SyntaxError)
		if !ok {
			return ""
		}
	}
	if where < 0 || where > len(raw) {
		return ""
	}
	for where > 0 && where < len(raw) && !utf8.RuneStart(raw[where]) {
		where--
	}
	reason := syntax.Error()
	if strings.Contains(reason, "exceeded max depth") {
		return ""
	}
	var msg string
	switch {
	case strings.Contains(reason, "beginning of object key string"):
		msg = "Expected property name or '}' in JSON"
		if bytes.HasSuffix(bytes.TrimRight(raw[:where], " \t\r\n"), []byte(",")) {
			msg = "Expected double-quoted property name in JSON"
		}
	case strings.HasSuffix(reason, "after object key"):
		msg = "Expected ':' after property name in JSON"
	case strings.HasSuffix(reason, "after object key:value pair"):
		msg = "Expected ',' or '}' after property value in JSON"
	case strings.HasSuffix(reason, "after array element"):
		msg = "Expected ',' or ']' after array element in JSON"
	case strings.Contains(reason, "after top-level value"):
		msg = "Unexpected non-whitespace character after JSON"
	case strings.Contains(reason, "escape") || strings.Contains(reason, "hexadecimal"):
		// The decoder may consume up to all four digits of a Unicode escape.
		// Report the first offending code unit, not the last consumed one.
		mark := bytes.LastIndexByte(raw[:where], '\\')
		if mark < 0 || mark+1 >= len(raw) {
			return ""
		}
		where = mark + 1
		msg = "Bad escaped character in JSON"
		if raw[where] == 'u' {
			msg = "Bad Unicode escape in JSON"
			where++
			for where < len(raw) && where < mark+6 && strings.ContainsRune("0123456789abcdefABCDEF", rune(raw[where])) {
				where++
			}
		}
	case strings.HasSuffix(reason, "in string") || strings.Contains(reason, "in string literal") || strings.Contains(reason, "control character"):
		msg = "Bad control character in string literal in JSON"
		if eof {
			msg = "Unterminated string in JSON"
		}
	case strings.Contains(reason, "numeric literal"):
		msg = "No number after minus sign in JSON"
		if where > 0 && raw[where-1] == '.' {
			msg = "Unterminated fractional number in JSON"
		} else if where > 0 && (raw[where-1] != '-' || where > 1 && (raw[where-2] == 'e' || raw[where-2] == 'E')) {
			msg = "Exponent part is missing a number in JSON"
		}
	case eof:
		return "Unexpected end of JSON input"
	case strings.Contains(reason, "beginning of value") || strings.Contains(reason, "in literal "):
		return unexpectedJSONToken(raw, where)
	default:
		return ""
	}
	offset, line, column := 0, 1, 1
	var prev rune
	for _, ch := range string(raw[:where]) {
		n := utf16.RuneLen(ch)
		offset += n
		switch ch {
		case '\r', '\n':
			if ch != '\n' || prev != '\r' {
				line++
			}
			column = 1
		default:
			column += n
		}
		prev = ch
	}
	return fmt.Sprintf("%s at position %d (line %d column %d)", msg, offset, line, column)
}

// Match the existing bounded excerpt. A window splitting a surrogate pair
// requires the compatibility reader to preserve the original UTF-16 units.
func unexpectedJSONToken(raw []byte, where int) string {
	if where >= len(raw) {
		return ""
	}
	if len(raw) <= 15 {
		switch string(raw) {
		case "undefined", "NaN", "Infinity", "[object Object]":
			return `"` + string(raw) + `" is not valid JSON`
		}
	}
	ch, _ := utf8.DecodeRune(raw[where:])
	if ch > 0xffff {
		return ""
	}
	start, end := 0, len(raw)
	prefix, suffix := "", ""
	if len(raw) > 60 || len(utf16.Encode([]rune(string(raw)))) > 20 {
		// Bound excerpt memory independently of the full document size.
		start, end = where, where
		for left := 10; left > 0 && start > 0; {
			ch, n := utf8.DecodeLastRune(raw[:start])
			left -= utf16.RuneLen(ch)
			if left < 0 {
				return ""
			}
			start -= n
		}
		for right := 10; right > 0 && end < len(raw); {
			ch, n := utf8.DecodeRune(raw[end:])
			right -= utf16.RuneLen(ch)
			if right < 0 {
				return ""
			}
			end += n
		}
		if start > 0 {
			prefix = "..."
		}
		if end < len(raw) {
			suffix = "..."
		}
	}
	text := raw[start:end]
	return fmt.Sprintf("Unexpected token '%c', %s\"%s\"%s is not valid JSON", ch, prefix, text, suffix)
}
