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
	"regexp"
	"strings"
)

type helpItem struct{ term, description string }

func helpWidth(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

var helpWords = regexp.MustCompile(`[ \t]*[^ \t]+`)

// Release help uses 80 columns. Preserve explicit line breaks, long words and
// indentation; wrapping only applies when at least 40 columns remain.
func wrapHelp(s string, width int) string {
	if width < 40 {
		return s
	}
	lines := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		var out strings.Builder
		used := 0
		for _, word := range helpWords.FindAllString(line, -1) {
			size := helpWidth(word)
			if used > 0 && used+size > width {
				lines = append(lines, out.String())
				out.Reset()
				used = 0
				word = strings.TrimLeft(word, " \t")
				size = helpWidth(word)
			}
			out.WriteString(word)
			used += size
		}
		lines = append(lines, out.String())
	}
	return strings.Join(lines, "\n")
}

func helpDescription(description string, choices []string, def any) string {
	extra := []string{}
	if len(choices) > 0 {
		quoted := make([]string, len(choices))
		for i, v := range choices {
			raw, _ := jsJSON(v)
			quoted[i] = string(raw)
		}
		extra = append(extra, "choices: "+strings.Join(quoted, ", "))
	}
	if def != nil {
		raw, _ := jsJSON(def)
		extra = append(extra, "default: "+string(raw))
	}
	if len(extra) == 0 {
		return description
	}
	return strings.TrimSpace(description + " (" + strings.Join(extra, ", ") + ")")
}

func renderCommandHelp(program string, help describedOption, def commandDefinition, tree *describedCommand) string {
	var args, options, children []helpItem
	usage := []string{program}
	if def.Path != "" {
		usage = append(usage, def.Path)
	}
	usage = append(usage, "[options]")
	if len(tree.Commands) > 0 {
		usage = append(usage, "[command]")
	}
	showArgs := false
	for i, arg := range def.Arguments {
		usage = append(usage, arg.Flags)
		showArgs = showArgs || arg.Description != ""
		args = append(args, helpItem{tree.Arguments[i].Name, helpDescription(arg.Description, nil, arg.Default)})
	}
	if !showArgs {
		args = nil
	}
	for _, opt := range tree.Options {
		options = append(options, helpItem{opt.Flags, helpDescription(opt.Description, opt.Choices, opt.Default)})
	}
	options = append(options, helpItem{help.Flags, help.Description})
	for _, sub := range tree.Commands {
		term := sub.Name
		if len(sub.Options) > 0 {
			term += " [options]"
		}
		for _, arg := range sub.Arguments {
			if arg.Required {
				term += " <" + arg.Name + ">"
			} else {
				term += " [" + arg.Name + "]"
			}
		}
		children = append(children, helpItem{term, sub.Description})
	}
	if len(children) > 0 {
		children = append(children, helpItem{"help [command]", "display help for command"})
	}
	sections := []string{"Usage: " + strings.Join(usage, " ")}
	if def.Description != "" {
		sections = append(sections, wrapHelp(def.Description, 80))
	}
	groups := []struct {
		title string
		items []helpItem
	}{{"Arguments:", args}, {"Options:", options}, {"Commands:", children}}
	width := 0
	for _, group := range groups {
		for _, item := range group.items {
			width = max(width, helpWidth(item.term))
		}
	}
	for _, group := range groups {
		if len(group.items) == 0 {
			continue
		}
		lines := []string{group.title}
		for _, item := range group.items {
			line := "  " + item.term
			if item.description != "" {
				text := wrapHelp(item.description, 80-4-width)
				line += strings.Repeat(" ", width-helpWidth(item.term)+2) + strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", width+4))
			}
			lines = append(lines, line)
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	result := strings.Join(sections, "\n\n") + "\n"
	if len(def.After) > 0 {
		result += strings.Join(def.After, "\n") + "\n"
	}
	return result
}
