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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type catalog struct {
	Routes        map[string]route
	Descriptions  map[string]json.RawMessage
	Version       string
	Help          map[string]string
	Tree          json.RawMessage
	Contracts     map[string]json.RawMessage
	SchemaErrors  map[string]string
	TopicErrors   map[string]string
	ContractNames []string
	Sf100Planning json.RawMessage
	Topics        map[string]string
	TopicNames    []string
}

type nextCommand struct {
	Kind string   `json:"kind"`
	Argv []string `json:"argv"`
}

type envelope struct {
	SchemaVersion int    `json:"schemaVersion"`
	OK            bool   `json:"ok"`
	Command       string `json:"command"`
	Data          any    `json:"data"`
	Next          []any  `json:"nextActions"`
}

func output(command string, value any, pretty bool) int {
	return outputNext(command, value, pretty, []any{})
}
func outputNext(command string, value any, pretty bool, next []any) int {
	raw, err := jsJSONLine(envelope{1, true, command, value, next}, pretty)
	if err == nil {
		_, err = os.Stdout.Write(raw)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}

func usageError(code, message string) int { return commandError(code, message, 2) }
func commandError(code string, message any, status int) int {
	return writeCommandError(code, message, status, false)
}
func writeCommandError(code string, message any, status int, retryable bool) int {
	return detailedCommandError(code, message, status, retryable, nil)
}
func detailedCommandError(code string, message any, status int, retryable bool, details json.RawMessage) int {
	fault := struct {
		Code      string          `json:"code"`
		Message   any             `json:"message"`
		Retryable bool            `json:"retryable"`
		Details   json.RawMessage `json:"details,omitempty"`
	}{code, message, retryable, details}
	data := struct {
		SchemaVersion int             `json:"schemaVersion"`
		OK            bool            `json:"ok"`
		Error         any             `json:"error"`
		Next          json.RawMessage `json:"nextActions"`
	}{1, false, fault, json.RawMessage(`[{"kind":"read","argv":["hgbench","--help"]}]`)}
	body, err := jsJSON(data)
	if err == nil {
		_, _ = os.Stdout.Write(append(body, '\n'))
	}
	return status
}

// Parse root options before passing command flags and literal operands down.
func globals(args []string) ([]string, string, bool, error) {
	var rest []string
	root, format := ".hgbench", "json"
	for i := 0; i < len(args); i++ {
		arg := args[i]
		// The root version flag exits while parsing, before child options.
		if arg == "--version" || strings.HasPrefix(arg, "-V") {
			return []string{"--version"}, root, format == "text", nil
		}
		if arg == "--" {
			// Parent options stop here. With plain operands on both sides,
			// the separator is already fully consumed by the root parser.
			option := func(w string) bool { return len(w) > 1 && w[0] == '-' }
			if !slices.ContainsFunc(rest, option) && !slices.ContainsFunc(args[i+1:], option) {
				i++
			}
			return append(rest, args[i:]...), root, format == "text", nil
		}
		key, value, assigned := strings.Cut(arg, "=")
		if key != "--root" && key != "--output" {
			rest = append(rest, arg)
			continue
		}
		if !assigned {
			i++
			if i == len(args) {
				flags := "--root <directory>"
				if key == "--output" {
					flags = "--output <format>"
				}
				return nil, "", false, invalidConfig("CLI_USAGE", fmt.Sprintf("error: option '%s' argument missing", flags))
			}
			value = args[i]
		}
		if key == "--root" {
			root = value
			continue
		}
		if value != "text" && value != "json" {
			return nil, "", false, invalidConfig("CLI_USAGE", fmt.Sprintf("error: option '--output <format>' argument '%s' is invalid. Allowed choices are json, text.", value))
		}
		format = value
	}
	return rest, root, format == "text", nil
}

func commandSchema(tree json.RawMessage, path string) json.RawMessage {
	for _, part := range strings.Split(path, ".") {
		var info struct{ Commands []json.RawMessage }
		if json.Unmarshal(tree, &info) != nil {
			return nil
		}
		tree = nil
		for _, raw := range info.Commands {
			var cmd struct{ Name string }
			if json.Unmarshal(raw, &cmd) == nil && cmd.Name == part {
				tree = raw
				break
			}
		}
		if tree == nil {
			return nil
		}
	}
	return tree
}

func schemaCommand(args []string, c catalog, dist string, pretty bool, fallback func() int) int {
	if len(args) == 0 || args[0] == "" {
		data := struct {
			Contracts []string `json:"contracts"`
			Commands  string   `json:"commands"`
		}{c.ContractNames, "schema commands"}
		return output("schema", data, pretty)
	}
	name := args[0]
	switch name {
	case "ldbc-answer-scorecard":
		return specificationCommand(dist, "schema", "", "schema", false, pretty)
	case "commands":
		return output("schema", c.Tree, pretty)

	}
	if key, ok := strings.CutPrefix(name, "command:"); ok {
		if meta := commandSchema(c.Tree, key); meta != nil {
			return output("schema", meta, pretty)
		}
		return usageError("UNKNOWN_COMMAND", "Unknown command schema; use a dot-separated public command path, such as command:http.calibration.acceptance")
	}
	if meta, ok := c.Contracts[name]; ok {
		return output("schema", meta, pretty)
	}
	if message, ok := c.SchemaErrors[name]; ok {
		return commandError("INTERNAL_ERROR", message, 6)
	}
	if c.SchemaErrors == nil {
		return fallback()
	}
	return usageError("UNKNOWN_SCHEMA", "Available contracts: "+strings.Join(c.ContractNames, ", "))
}

// Commander provides an implicit help command on groups without an action.
func implicitHelp(words []string, c catalog) (string, bool) {
	path := ""
	for i, word := range words {
		if _, action := c.Routes[path]; action {
			return "", false
		}
		if word == "" || strings.ContainsAny(word, " \t\r\n") || strings.HasPrefix(word, "-") {
			return "", false
		}
		if word == "help" {
			if len(words)-i > 2 {
				return "", false
			}
			if i+1 < len(words) {
				next := words[i+1]
				if next == "" || strings.ContainsAny(next, " \t\r\n") || strings.HasPrefix(next, "-") {
					return "", false
				}
				path = strings.TrimSpace(path + " " + next)
			}
			return c.Help[path], true
		}
		path = strings.TrimSpace(path + " " + word)
		if _, present := c.Help[path]; !present {
			return "", false
		}
	}
	_, action := c.Routes[path]
	return "", !action
}

// Polling and cancellation take the short path on ordinary invocations.
// A fully parsed command can use the same task owner after a literal boundary.
func controlCommand(words []string, root, dist string, pretty bool) (int, bool) {
	if code, handled := experimentControl(words, root, pretty, false); handled {
		return code, true
	}
	if len(words) < 2 || words[0] != "task" || words[1] == "plan" {
		return 0, false
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return 0, false
	}
	if words[1] == "run" {
		return runTaskCommand(words[2:], absolute, dist, pretty)
	}
	return readTaskCommand(words, absolute, pretty)
}

// Route from the installed catalog. Compatibility handlers are reserved for
// older wire formats, custom adapters and runtime-specific diagnostics.
func command(args []string, dist string) int {
	fallback := func() int { return legacy(filepath.Join(dist, "legacy-cli.js"), args) }
	words, root, pretty, parseErr := globals(args)
	if parseErr != nil {
		var problem *configProblem
		if errors.As(parseErr, &problem) {
			return usageError(problem.Code, problem.Message)
		}
		return fallback()
	}
	if len(words) == 0 {
		return usageError("CLI_USAGE", "(outputHelp)")
	}
	delimited := slices.Contains(words, "--")
	if !delimited {
		if code, handled := controlCommand(words, root, dist, pretty); handled {
			return code
		}
	}
	if len(words) == 1 && words[0] == "version" {
		id, err := identifyBuild(filepath.Dir(dist))
		if err != nil {
			return fallback()
		}
		return output("version", id, pretty)
	}
	if len(words) == 2 && words[0] == "benchmark" && words[1] == "list" {
		return benchmarkCatalogCommand(filepath.Dir(dist), nil, pretty)
	}
	if len(words) == 3 && words[0] == "benchmark" && words[1] == "show" && !strings.HasPrefix(words[2], "-") {
		return benchmarkCatalogCommand(filepath.Dir(dist), &words[2], pretty)
	}
	// Status polling doesn't need the command catalog for an ordinary directory.
	if len(words) == 3 && words[0] == "graph" && words[1] == "status" && !strings.HasPrefix(words[2], "-") {
		return graphStatusCommand(dist, words[2], pretty, false)
	}
	last := words[len(words)-1]
	help := last == "-h" || last == "--help"
	version := len(words) == 1 && (last == "--version" || last == "-V")
	raw, err := os.ReadFile(filepath.Join(dist, "command-catalog.json"))
	var c catalog
	if err != nil || json.Unmarshal(raw, &c) != nil {
		fmt.Fprintln(os.Stderr, "Cannot read HG-Bench command catalog")
		return 6
	}
	if help {
		path := strings.Join(words[:len(words)-1], " ")
		cleanPath := true
		for _, word := range words[:len(words)-1] {
			if word == "" || strings.ContainsAny(word, " \t\r\n") {
				cleanPath = false
				break
			}
		}
		if text, found := c.Help[path]; cleanPath && found {
			fmt.Print(text)
			return 0
		}
	}
	if text, ok := implicitHelp(words, c); ok {
		if text == "" {
			return usageError("CLI_USAGE", "(outputHelp)")
		}
		fmt.Print(text)
		return 0
	}
	if version {
		fmt.Println(c.Version)
		return 0
	}
	call, diagnostic := resolveRoute(c, words, root, pretty)
	if diagnostic != nil {
		return usageError(diagnostic.Code, diagnostic.Message)
	}
	if call != nil {
		if call.Help {
			fmt.Print(c.Help[call.Path])
			return 0
		}
		if len(call.Args) == 0 {
			// The catalog has validated every occurrence. Bind the last value
			// for each flag, including literal values beginning with a dash.
			w := strings.Fields(call.Path)
			positions := make(map[string]int)
			reparse := delimited
			for _, opt := range call.Options {
				key := opt[0].(string)
				word := key
				if opt[1] != nil {
					word += "=" + fmt.Sprint(opt[1])
				}
				if pos, seen := positions[key]; seen {
					w[pos] = word
					reparse = true
				} else {
					positions[key] = len(w)
					w = append(w, word)
				}
			}
			if reparse {
				if code, handled := controlCommand(w, root, dist, pretty); handled {
					return code
				}
			}
		}
		if data, ok := c.Descriptions[call.Path]; ok && len(call.Options) == 0 {
			return output(strings.ReplaceAll(call.Path, " ", "."), data, pretty)
		}
		switch call.Path {
		case "schema":
			return schemaCommand(call.Args, c, dist, pretty, fallback)
		case "docs list":
			return output("docs.list", c.TopicNames, pretty)
		case "docs read":
			topic := call.Args[0]
			path, ok := c.Topics[topic]
			if !ok {
				if message, known := c.TopicErrors[topic]; known {
					return commandError("INTERNAL_ERROR", message, 6)
				}
				return usageError("UNKNOWN_TOPIC", "Available topics: "+strings.Join(c.TopicNames, ", "))
			}
			content, err := os.ReadFile(filepath.Join(filepath.Dir(dist), path))
			if err != nil {
				return fallback()
			}
			data := struct {
				Topic   string `json:"topic"`
				Content string `json:"content"`
			}{topic, graphUTF8(string(content))}
			return output("docs.read", data, pretty)
		case "benchmark list":
			return benchmarkCatalogCommand(filepath.Dir(dist), nil, pretty)
		case "benchmark show":
			return benchmarkCatalogCommand(filepath.Dir(dist), &call.Args[0], pretty)
		}
		if code, handled := experimentPlanCommand(call, dist, c.Version, pretty); handled {
			return code
		}
		if code, handled := experimentResultCommand(call, pretty); handled {
			return code
		}
		if code, handled := experimentSubmitCommand(call, dist, c.Version, pretty); handled {
			return code
		}
		// Keep below the per-argument limit when using an external workflow adapter.
		if a, ok := call.action(c.Routes[call.Path]); ok {
			if code, handled := taskLookupFailure(a); handled {
				return code
			}
			if a.Path == "task plan" {
				opts := a.optionValues()
				out, _ := opts["out"].(string)
				if code, handled := taskPlanCommand(a.Args[0].(string), out, opts["dryRun"] == true, pretty, c.Contracts); handled {
					return code
				}
			}
			if a.Path == "graph status" {
				return graphStatusCommand(dist, a.Args[0].(string), pretty, false)
			}
			if a.Path == "graph prepare" {
				opts := a.optionValues()
				var options graphPrepareOptions
				if raw, err := jsJSON(opts); err == nil && json.Unmarshal(raw, &options) == nil {
					req := graphPrepareRequest{Reference: a.Args[0].(string), Profile: opts["profile"].(string), Options: options}
					data, err := prepareGraphConfig(dist, c.Contracts, req)
					if code, handled := configCommandResult("graph.prepare", data, []any{}, err, pretty, false); handled {
						return code
					}
				}
			}
			if a.Path == "http validate" || a.Path == "http generate" || a.Path == "http engine inspect" {
				opts := a.optionValues()
				args := []string{a.Args[0].(string)}
				action := "inspect"
				if a.Path == "http engine inspect" {
					action = "engine"
				}
				if a.Path == "http generate" {
					action = "generate"
					args = append(args, opts["out"].(string))
				}
				if code, handled := configCommand(dist, c.Contracts, action, args, opts["dryRun"] == true, pretty, false); handled {
					return code
				}
			}
			if a.Path == "http engine build" || a.Path == "http engine clock-probe" {
				if code, handled := engineToolCommand(a, dist, pretty); handled {
					return code
				}
			}
			if a.Path == "http engine clock-verify" || a.Path == "http engine process-verify" {
				return clockEvidenceCommand(a, dist, pretty)
			}
			if a.Path == "http suite" {
				opts := a.optionValues()
				id, _ := opts["id"].(string)
				if code, handled := httpSuiteCommand(dist, id, opts["requireRelease"] == true, pretty, false); handled {
					return code
				}
			}
			if a.Path == "benchmark plan" || a.Path == "benchmark validate" {
				return sf100PlanCommand(a, dist, &c, pretty)
			}
			if a.Path == "benchmark spec" {
				return specificationCommand(dist, "verify", "", "benchmark.spec", a.optionValues()["requireRelease"] == true, pretty)
			}
			if a.Path == "benchmark questions" {
				id, _ := a.optionValues()["id"].(string)
				return specificationCommand(dist, "questions", id, "benchmark.questions", false, pretty)
			}
			if a.Path == "benchmark loader-plan" {
				if code := loaderJobsCommand(a, pretty); code != loaderContextCompatibility {
					return code
				}
			}
			if code, handled := loaderRunCommand(a, pretty); handled {
				return code
			}
			if code, handled := protocolCommand(a, pretty); handled {
				return code
			}
			if a.Path == "benchmark recover" {
				return recoveryCommand(a, dist, pretty)
			}
			if code, handled := httpExecutionCommand(a, dist, c.Contracts, pretty); handled {
				return code
			}
			if code, handled := httpPresetCommand(a, dist, c.Contracts, pretty); handled {
				return code
			}
			if code, handled := comparisonCommand(a, dist, pretty); handled {
				return code
			}
			if code, handled := groupedHTTPCommand(a, dist, c.Contracts, pretty); handled {
				return code
			}
			if code, handled := httpEnvironmentCommand(a, dist, c.Contracts, pretty); handled {
				return code
			}
			if code, handled := httpRuntimeCommand(a, dist, c.Contracts, pretty); handled {
				return code
			}
			if code, handled := offlineReportCommand(a, dist, pretty); handled {
				return code
			}
			if a.Path == "graph import" {
				if code, handled := graphImportCommand(context.Background(), a, dist, c.Contracts["graph-project"], pretty); handled {
					return code
				}
			}
			var project *graphProjectInputs
			if a.Path == "graph benchmark" {
				var code int
				var done bool
				project, code, done = graphProjectCommandInputs(a, dist, c.Contracts, pretty)
				if done {
					return code
				}
			}
			if code, handled := workflowCommand(a, dist, pretty, project); handled {
				return code
			}
			if code, handled := graphDataCommand(a, c.Routes[call.Path], dist, pretty); handled {
				return code
			}
			if payload, err := json.Marshal(a); err == nil && len(payload) <= 65536 {
				return legacy(filepath.Join(dist, "legacy-cli.js"), []string{"__action", string(payload)})
			}
		}
	}
	return fallback()
}
