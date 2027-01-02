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
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

//go:embed commands.json
var commandDefinitions []byte

// Input order is observable in help, schema output and generated component argv.
type describedOption struct {
	Flags       string   `json:"flags"`
	Description string   `json:"description"`
	Required    bool     `json:"required"`
	Default     any      `json:"default,omitempty"`
	Choices     []string `json:"choices,omitempty"`
	TakesValue  bool     `json:"takesValue"`
}

type commandDefinition struct {
	Path        string
	After       []string
	Description string
	Action      bool
	Arguments   []struct {
		Flags       string
		Description string
		Default     any
	}
	Options []struct {
		describedOption
		Repeat  bool
		Integer *struct {
			Min, Max      int64
			DecimalOnly   bool
			Code, Message string
		}
	}
}

type describedArgument struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

type describedCommand struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Arguments   []describedArgument `json:"arguments"`
	Options     []describedOption   `json:"options"`
	Commands    []*describedCommand `json:"commands"`
}

func buildCommandGrammar(w io.Writer) error {
	var defs struct {
		Name       string
		HelpOption describedOption
		Commands   []commandDefinition
	}
	if err := json.Unmarshal(commandDefinitions, &defs); err != nil {
		return err
	}
	nodes := make(map[string]*describedCommand, len(defs.Commands))
	routes := make(map[string]route)
	for _, d := range defs.Commands {
		i := strings.LastIndexByte(d.Path, ' ')
		name := d.Path[i+1:]
		if d.Path == "" {
			name = defs.Name
		}
		tree := &describedCommand{name, d.Description, []describedArgument{}, []describedOption{}, []*describedCommand{}}
		if nodes[d.Path] != nil {
			return fmt.Errorf("duplicate command %q", d.Path)
		}
		if d.Path != "" {
			p := nodes[d.Path[:max(0, i)]]
			if p == nil {
				return fmt.Errorf("unknown parent of %q", d.Path)
			}
			p.Commands = append(p.Commands, tree)
		}
		nodes[d.Path] = tree
		r := route{Arguments: []routeArgument{}, RequiredOptions: []string{}, Defaults: [][2]any{}, Options: make(map[string]routeOption)}
		for _, arg := range d.Arguments {
			flags := arg.Flags
			if len(flags) < 3 || !((flags[0] == '<' && flags[len(flags)-1] == '>') || (flags[0] == '[' && flags[len(flags)-1] == ']')) {
				return fmt.Errorf("invalid argument %q in %q", flags, d.Path)
			}
			name, required := flags[1:len(flags)-1], flags[0] == '<'
			tree.Arguments = append(tree.Arguments, describedArgument{name, required})
			r.Arguments = append(r.Arguments, routeArgument{name, required, arg.Default})
		}
		for _, def := range d.Options {
			long := ""
			for _, part := range strings.Fields(def.Flags) {
				if strings.HasPrefix(part, "--") {
					long = strings.TrimSuffix(part, ",")
					break
				}
			}
			if long == "" {
				return fmt.Errorf("missing long flag in %q", def.Flags)
			}
			key := strings.TrimPrefix(long, "--")
			negate := strings.HasPrefix(key, "no-")
			parts := strings.Split(strings.TrimPrefix(key, "no-"), "-")
			for j, part := range parts {
				if part == "" {
					return fmt.Errorf("invalid flag %q", long)
				}
				if j > 0 {
					parts[j] = strings.ToUpper(part[:1]) + part[1:]
				}
			}
			key = strings.Join(parts, "")
			def.TakesValue = strings.ContainsAny(def.Flags, "<[")
			tree.Options = append(tree.Options, def.describedOption)
			opt := routeOption{Flags: def.Flags, Value: def.TakesValue, Mandatory: def.Required && def.Default == nil, Choices: def.Choices, Key: key, Negate: negate, Parser: "value"}
			if rule := def.Integer; rule != nil {
				opt.Parser = "integer"
				opt.IntegerOptionRule = &IntegerOptionRule{[]int64{rule.Min, rule.Max}, rule.DecimalOnly, &optionIssue{rule.Code, rule.Message}}
			} else if def.Repeat {
				opt.Parser = "append"
			}
			if opt.Mandatory {
				r.RequiredOptions = append(r.RequiredOptions, long)
			}
			if def.Default != nil {
				r.Defaults = append(r.Defaults, [2]any{key, def.Default})
			}
			r.Options[long] = opt
		}
		if d.Action {
			routes[d.Path] = r
		}
	}
	if nodes[""] == nil {
		return fmt.Errorf("command definitions have no root")
	}
	help := make(map[string]string, len(defs.Commands))
	for _, def := range defs.Commands {
		help[def.Path] = renderCommandHelp(defs.Name, defs.HelpOption, def, nodes[def.Path])
	}
	return json.NewEncoder(w).Encode(struct {
		Help   map[string]string `json:"help"`
		Routes map[string]route  `json:"routes"`
		Tree   *describedCommand `json:"tree"`
	}{help, routes, nodes[""]})
}
