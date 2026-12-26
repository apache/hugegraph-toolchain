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
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

func cliUsage(message string) *configProblem {
	return &configProblem{Code: "CLI_USAGE", Message: message, ExitCode: 2}
}

const maxSafeCLIInteger = 1<<53 - 1

var cliDecimal = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?$`)
var cliPositiveInteger = regexp.MustCompile(`^[1-9][0-9]*$`)

// Number(value) accepts whitespace, decimal exponents and unsigned radix
// prefixes. Calibration options additionally require positive decimal digits.
func cliInteger(value string, decimalOnly bool, minimum, maximum int64) (int64, bool) {
	if decimalOnly && !cliPositiveInteger.MatchString(value) {
		return 0, false
	}
	n := cliNumber(value)
	if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < float64(minimum) || n > float64(maximum) {
		return 0, false
	}
	return int64(n), true
}

func cliNumber(value string) float64 {
	s := strings.TrimFunc(value, func(r rune) bool {
		return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\u2028\u2029\ufeff", r)
	})
	switch s {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(s) >= 2 && s[0] == '0' {
		var base int
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			// SetString accepts a sign after a prefix. ECMAScript permits only digits.
			digits := s[2:]
			if digits == "" || digits[0] == '-' || digits[0] == '+' {
				return math.NaN()
			}
			n, ok := new(big.Int).SetString(digits, base)
			if !ok {
				return math.NaN()
			}
			v, _ := n.Float64()
			return v
		}
	}
	if !cliDecimal.MatchString(s) {
		return math.NaN()
	}
	n, _ := strconv.ParseFloat(s, 64)
	// JSON.stringify serializes either sign of zero as 0.
	if n == 0 {
		return 0
	}
	return n
}

func helpFlag(s string) bool { return s == "-h" || s == "--help" }

func (c catalog) groupUsage(path, word string) string {
	if strings.HasPrefix(word, "-") && word != "-" {
		return c.unknownOption(path, word)
	}
	return c.unknownCommand(path, word)
}

func (c catalog) unknownCommand(path, word string) string {
	names := []string{"help"}
	prefix := path
	if prefix != "" {
		prefix += " "
	}
	for key := range c.Help {
		name, ok := strings.CutPrefix(key, prefix)
		if ok && name != "" && !strings.Contains(name, " ") && name != "help" {
			names = append(names, name)
		}
	}
	return fmt.Sprintf("error: unknown command '%s'", word) + cliSuggestion(word, names)
}

func (c catalog) unknownOption(path, flag string) string {
	msg := fmt.Sprintf("error: unknown option '%s'", flag)
	if !strings.HasPrefix(flag, "--") {
		return msg
	}
	names := []string{"--help"}
	// The help catalog includes the declarations in the command's ancestry.
	for {
		raw := c.Tree
		if path != "" {
			raw = commandSchema(c.Tree, strings.ReplaceAll(path, " ", "."))
		}
		var cmd struct{ Options []struct{ Flags string } }
		if json.Unmarshal(raw, &cmd) == nil {
			for _, opt := range cmd.Options {
				for _, token := range strings.Fields(opt.Flags) {
					if strings.HasPrefix(token, "--") {
						names = append(names, strings.TrimSuffix(token, ","))
						break
					}
				}
			}
		}
		if path == "" {
			break
		}
		if i := strings.LastIndexByte(path, ' '); i >= 0 {
			path = path[:i]
		} else {
			path = ""
		}
	}
	return msg + cliSuggestion(flag, names)
}

// Match the CLI's edit-distance suggestions, including one transposition.
// Public command/option names are ASCII. JS counts user's text in UTF-16.
func cliSuggestion(word string, names []string) string {
	value := utf16.Encode([]rune(strings.TrimPrefix(word, "--")))
	best := 3
	var matches []string
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		candidate := name
		if strings.HasPrefix(word, "--") {
			candidate = name[min(len(name), 2):]
			name = "--" + candidate
		}
		if len(candidate) < 2 || len(candidate) > len(value)+best || len(value) > len(candidate)+best {
			continue
		}
		d := cliDistance(value, candidate)
		if d > best || float64(max(len(value), len(candidate))-d)/float64(max(len(value), len(candidate))) <= 0.4 {
			continue
		}
		if d < best {
			best = d
			matches = nil
		}
		matches = append(matches, name)
	}
	slices.Sort(matches)
	switch len(matches) {
	case 0:
		return ""
	case 1:
		return "\n(Did you mean " + matches[0] + "?)"
	default:
		return "\n(Did you mean one of " + strings.Join(matches, ", ") + "?)"
	}
}

func cliDistance(a []uint16, b string) int {
	prev, cur, older := make([]int, len(b)+1), make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, ch := range a {
		cur[0] = i + 1
		for j := range b {
			cost := 1
			if ch == uint16(b[j]) {
				cost = 0
			}
			cur[j+1] = min(cur[j]+1, prev[j+1]+1, prev[j]+cost)
			if i > 0 && j > 0 && ch == uint16(b[j-1]) && a[i-1] == uint16(b[j]) {
				cur[j+1] = min(cur[j+1], older[j-1]+1)
			}
		}
		prev, cur, older = cur, older, prev
	}
	return prev[len(b)]
}
