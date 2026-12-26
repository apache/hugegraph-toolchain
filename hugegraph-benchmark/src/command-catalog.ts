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

import { join } from "node:path";
import { z } from "zod";
import { TOOL_VERSION, schemas } from "./contracts.js";
import { controllerJson } from "./native-task-plan.js";
import { packageRoot } from "./plans.js";

export const topics: Record<string, string> = {
    "http-benchmark": "docs/http-benchmark.md",
    quickstart: "README.md",
    "sf100-contract": "docs/sf100-contract.md",
    "sf100-protocol": "docs/sf100-protocol.md",
    "sf100-data-pipeline": "docs/sf100-data-pipeline.md",
    "ldbc-adapter": "docs/ldbc-adapter.md",
    stages: "docs/stages.md",
    progress: "docs/phase1-acceptance.md",
};
// These extra facts come from the installed component schemas and documentation.
type CommandInfo = { name: string; commands: CommandInfo[] };
export function commandGrammar() {
    return controllerJson<{ help: Record<string, string>; tree: CommandInfo; routes: Record<string, unknown> }>(
        ["__command-grammar"],
        null,
    );
}

export async function buildCommandCatalog() {
    const { help, tree, routes } = await commandGrammar();
    // Public v1 lookup also sees inherited JS names. Capture the installed
    // schema/path library's error once so the CLI can reproduce it offline.
    const inherited = Object.getOwnPropertyNames(Object.prototype);
    const contracts: Record<string, unknown> = Object.create(null);
    const schemaErrors: Record<string, string> = Object.create(null);
    const topicErrors: Record<string, string> = Object.create(null);
    for (const name of new Set([...Object.keys(schemas), ...inherited])) {
        try {
            contracts[name] = z.toJSONSchema(schemas[name]!);
        } catch (error) {
            schemaErrors[name] = String(error);
        }
    }
    for (const name of inherited) {
        if (Object.hasOwn(topics, name)) continue;
        try {
            join(packageRoot, topics[name]!);
        } catch (error) {
            topicErrors[name] = String(error);
        }
    }
    return {
        help,
        tree,
        routes,
        contracts,
        schemaErrors,
        topicErrors,
        topics,
        topicNames: Object.keys(topics),
        contractNames: [...Object.keys(schemas), "ldbc-answer-scorecard"],
        version: TOOL_VERSION,
    };
}
