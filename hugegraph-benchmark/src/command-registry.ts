#!/usr/bin/env node
/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import { readFileSync } from "node:fs";
import { Command, Option } from "commander";
import { BenchError } from "./io.js";

type IntegerParser = { min: number; max: number; decimalOnly?: boolean; code: string; message: string };
type OptionDefinition = {
    flags: string;
    description?: string;
    required?: boolean;
    choices?: string[];
    default?: unknown;
    repeat?: boolean;
    integer?: IntegerParser;
};
type Definition = {
    path: string;
    description?: string;
    options?: OptionDefinition[];
    arguments?: { flags: string; description?: string; default?: string }[];
    after?: string[];
    action?: boolean;
};
type DefinitionFile = {
    name: string;
    helpOption: { flags: string; description: string };
    commands: Definition[];
};

type Action = (...args: any[]) => void | Promise<void>;
export const actions = new WeakMap<Command, Action>();
class ComponentCommand extends Command {
    override createCommand(name?: string) {
        return new ComponentCommand(name);
    }
    child(name: string): ComponentCommand {
        const child = this.commands.find((cmd) => cmd.name() === name);
        if (!(child instanceof ComponentCommand)) throw new Error(`Unknown registered command: ${name}`);
        return child;
    }
    override action(fn: (this: this, ...args: any[]) => void | Promise<void>): this {
        actions.set(this, fn.bind(this));
        return super.action(fn);
    }
}

// The compatibility adapter binds existing component actions to the definitions
// embedded in the Go command registry.
export function loadProgram(version: string) {
    const definitions: DefinitionFile = JSON.parse(
        readFileSync(new URL("../components/controller-go/commands.json", import.meta.url), "utf8"),
    );
    const program = new ComponentCommand().name(definitions.name);
    program.helpOption(definitions.helpOption.flags, definitions.helpOption.description);
    program.exitOverride();
    program.configureOutput({ writeErr: () => undefined });
    const commands = new Map<string, Command>([["", program]]);
    for (const def of definitions.commands) {
        const cut = def.path.lastIndexOf(" ");
        const cmd = def.path
            ? commands.get(cut < 0 ? "" : def.path.slice(0, cut))!.command(def.path.slice(cut + 1))
            : program;
        commands.set(def.path, cmd);
        if (def.description) cmd.description(def.description);
        for (const arg of def.arguments ?? []) cmd.argument(arg.flags, arg.description, arg.default);
        for (const o of def.options ?? []) {
            if (!def.path && o.flags === "-V, --version") {
                cmd.version(version, o.flags, o.description);
                continue;
            }
            const opt = new Option(o.flags, o.description);
            if (o.required) opt.makeOptionMandatory();
            if (o.choices) opt.choices(o.choices);
            if (o.default !== undefined) opt.default(o.default);
            const rule = o.integer;
            if (o.repeat) opt.argParser((value: string, prior: string[]) => [...prior, value]);
            else if (rule)
                opt.argParser((value) => {
                    const n = Number(value);
                    if (
                        (rule.decimalOnly && !/^[1-9][0-9]*$/.test(value)) ||
                        !Number.isSafeInteger(n) ||
                        n < rule.min ||
                        n > rule.max
                    )
                        throw new BenchError(rule.code, rule.message);
                    return n;
                });
            cmd.addOption(opt);
        }
        if (def.after) cmd.addHelpText("after", def.after.join("\n"));
    }
    return program;
}
