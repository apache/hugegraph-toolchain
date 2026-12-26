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
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type routeArgument struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Default  any    `json:"default,omitempty"`
}

type optionIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type IntegerOptionRule struct {
	Bounds      []int64      `json:"bounds"`
	DecimalOnly bool         `json:"decimalOnly"`
	Invalid     *optionIssue `json:"invalid"`
}

type routeOption struct {
	Flags     string   `json:"flags"`
	Value     bool     `json:"value"`
	Mandatory bool     `json:"mandatory"`
	Choices   []string `json:"choices,omitempty"`
	Key       string   `json:"key"`
	Negate    bool     `json:"negate"`
	Parser    string   `json:"parser"`
	*IntegerOptionRule
}

type route struct {
	Arguments       []routeArgument        `json:"arguments"`
	RequiredOptions []string               `json:"requiredOptions"`
	Defaults        [][2]any               `json:"defaults"`
	Options         map[string]routeOption `json:"options"`
}
type componentCall struct {
	Help    bool     `json:"-"`
	Path    string   `json:"path"`
	Root    string   `json:"root"`
	Format  string   `json:"format"`
	Args    []string `json:"args"`
	Options [][2]any `json:"options"`
}

// A negative positional number is accepted even though it starts with a dash.
var negativeOperand = regexp.MustCompile(`^-[0-9]*\.?[0-9]+(e[+-]?[0-9]+)?$`)

// A group has no local options. Once an unknown flag appears, Commander
// passes the whole remaining suffix (including a separator) on to the child.
func groupHelpRequested(words []string) bool {
	for i, w := range words {
		if w == "--" {
			break
		}
		if len(w) > 1 && w[0] == '-' {
			return slices.ContainsFunc(words[i:], helpFlag)
		}
	}
	return false
}

// Empty diagnostics leave unusual source-specific spellings to the original
// parser. Never dispatch an action after a parse error.
func resolveRoute(c catalog, words []string, root string, pretty bool) (*componentCall, *configProblem) {
	call := componentCall{Root: root, Format: "json", Args: []string{}, Options: [][2]any{}}
	if pretty {
		call.Format = "text"
	}
	var found route
	var ok bool
	n := 0
	literal := false
	for ; n < len(words); n++ {
		word := words[n]
		if !literal && word == "--" {
			literal = true
			continue
		}
		if word == "" || strings.ContainsAny(word, " \t\r\n") || (call.Path == "" && strings.HasPrefix(word, "__")) || word == "help" {
			return nil, nil
		}
		if !literal && strings.HasPrefix(word, "-") {
			if groupHelpRequested(words[n:]) {
				call.Help = true
				return &call, nil
			}
			return nil, cliUsage(c.groupUsage(call.Path, word))
		}
		path := strings.TrimSpace(call.Path + " " + word)
		if _, known := c.Help[path]; !known {
			if literal {
				return nil, cliUsage(c.unknownCommand(call.Path, word))
			}
			if groupHelpRequested(words[n:]) {
				call.Help = true
				return &call, nil
			}
			return nil, cliUsage(c.groupUsage(call.Path, word))
		}
		call.Path = path
		if found, ok = c.Routes[path]; ok {
			n++
			break
		}
	}
	if !ok || found.RequiredOptions == nil {
		// A separately installed v1 catalog can still use its matching parser.
		return nil, nil
	}
	seen := map[string]bool{}
	unknown := ""
	wantHelp := false
	for i := n; i < len(words); i++ {
		arg := words[i]
		if literal || arg == "--" {
			if !literal {
				i++
			}
			// Commander retains the separator in its unknown-option list
			// when an earlier unrecognized flag still owns the suffix.
			if unknown != "" && slices.ContainsFunc(words[i:], helpFlag) {
				wantHelp = true
			}
			call.Args = append(call.Args, words[i:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" || negativeOperand.MatchString(arg) {
			call.Args = append(call.Args, arg)
			continue
		}
		if helpFlag(arg) {
			wantHelp = true
			continue
		}
		key, value, equals := strings.Cut(arg, "=")
		opt, known := found.Options[key]
		if !known || (!opt.Value && equals) {
			if unknown == "" {
				unknown = arg
			}
			continue
		}
		var v any
		if opt.Value {
			if !equals {
				i++
				if i == len(words) {
					return nil, cliUsage(fmt.Sprintf("error: option '%s' argument missing", opt.Flags))
				}
				value = words[i]
			}
			if len(opt.Choices) > 0 && !slices.Contains(opt.Choices, value) {
				return nil, cliUsage(fmt.Sprintf("error: option '%s' argument '%s' is invalid. Allowed choices are %s.", opt.Flags, value, strings.Join(opt.Choices, ", ")))
			}
			switch opt.Parser {
			case "integer":
				if opt.IntegerOptionRule == nil || opt.Invalid == nil || len(opt.Bounds) != 2 {
					return nil, nil
				}
				n, ok := cliInteger(value, opt.DecimalOnly, opt.Bounds[0], opt.Bounds[1])
				if !ok {
					return nil, &configProblem{Code: opt.Invalid.Code, Message: opt.Invalid.Message, ExitCode: 2}
				}
				v = n
			case "custom":
				return nil, nil
			default:
				v = value
			}
		}
		seen[key] = true
		call.Options = append(call.Options, [2]any{key, v})
	}
	if wantHelp {
		call.Help = true
		return &call, nil
	}
	for _, key := range found.RequiredOptions {
		if !seen[key] {
			return nil, cliUsage(fmt.Sprintf("error: required option '%s' not specified", found.Options[key].Flags))
		}
	}
	if unknown != "" {
		return nil, cliUsage(c.unknownOption(call.Path, unknown))
	}
	for i, a := range found.Arguments {
		if a.Required && i >= len(call.Args) {
			return nil, cliUsage(fmt.Sprintf("error: missing required argument '%s'", a.Name))
		}
	}
	if len(call.Args) > len(found.Arguments) {
		unit := "arguments"
		if len(found.Arguments) == 1 {
			unit = "argument"
		}
		name := strings.Split(call.Path, " ")
		return nil, cliUsage(fmt.Sprintf("error: too many arguments for '%s'. Expected %d %s but got %d.", name[len(name)-1], len(found.Arguments), unit, len(call.Args)))
	}
	return &call, nil
}

// Option order is visible in generated component argv. Defaults retain their
// declaration order and an override replaces the existing entry in place.
type componentAction struct {
	Path    string   `json:"path"`
	Root    string   `json:"root"`
	Format  string   `json:"format"`
	Args    []any    `json:"args"`
	Options [][2]any `json:"options"`
}

func (call *componentCall) action(r route) (componentAction, bool) {
	a := componentAction{call.Path, call.Root, call.Format, make([]any, len(r.Arguments)), append([][2]any{}, r.Defaults...)}
	for i, arg := range r.Arguments {
		if i < len(call.Args) {
			a.Args[i] = call.Args[i]
		} else {
			a.Args[i] = arg.Default
		}
	}
	indices := map[string]int{}
	for i, entry := range a.Options {
		indices[entry[0].(string)] = i
	}
	for _, raw := range call.Options {
		opt := r.Options[raw[0].(string)]
		i, present := indices[opt.Key]
		if !present {
			i = len(a.Options)
			indices[opt.Key] = i
			a.Options = append(a.Options, [2]any{opt.Key, nil})
		}
		var value any = raw[1]
		switch opt.Parser {
		case "value", "integer":
			if value == nil {
				value = !opt.Negate
			}
		case "append":
			list, _ := a.Options[i][1].([]any)
			value = append(list, raw[1])
		default:
			return a, false
		}
		a.Options[i][1] = value
	}
	return a, true
}

func (a componentAction) optionValues() map[string]any {
	m := make(map[string]any, len(a.Options))
	for _, opt := range a.Options {
		m[opt[0].(string)] = opt[1]
	}
	return m
}
