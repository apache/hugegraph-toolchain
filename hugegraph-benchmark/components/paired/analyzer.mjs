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

import { execFile, spawnSync } from "node:child_process";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { promisify } from "node:util";
import { controllerPath } from "../../dist/native-controller.js";
import { ALGORITHM } from "./core.mjs";

export function html(result) {
    const rendered = spawnSync(controllerPath, ["__paired-html"], {
        input: JSON.stringify(result),
        encoding: "utf8",
        maxBuffer: 64 * 1024 ** 2,
    });
    if (rendered.error) throw rendered.error;
    if (rendered.status !== 0) throw new Error(rendered.stderr.trim() || "Paired rendering failed");
    return rendered.stdout;
}

export async function runAnalysis(inputFile, output) {
    const result = await promisify(execFile)(controllerPath, ["__paired-bundle", resolve(inputFile), resolve(output)], {
        maxBuffer: 65536,
    });
    return JSON.parse(result.stdout);
}

async function main() {
    if (process.argv.includes("--help")) {
        process.stdout.write(
            "Usage: node components/paired/analyzer.mjs --input NORMALIZED.json --output NEW_DIRECTORY\nReads at most 8 MiB; no database/network requests. Produces frozen JSON and interactive offline HTML.\nUses predeclared independent block pairs, percentile bootstrap and Bonferroni allocations for relative AND absolute effects.\nFails on invalid policy, duplicated run references, resource exhaustion or an existing output directory.\nAll results remain uncalibrated; raw evidence adapters and real A/A/known-regression calibration are required.\nUse --describe for the component contract. Input format: docs/paired-analysis.md.\n",
        );
        return;
    }
    if (process.argv.includes("--describe")) {
        process.stdout.write(
            JSON.stringify({
                protocolVersion: 1,
                id: "paired-analyzer",
                version: "0.1.0",
                kind: "analyzer",
                scopes: ["normalized-paired-blocks"],
                algorithm: ALGORITHM,
                inputKind: "normalized-paired-observations",
                effect: "file",
                performanceAcceptance: false,
                documentation: "docs/paired-analysis.md",
            }) + "\n",
        );
        return;
    }
    const args = process.argv.slice(2),
        options = {};
    for (let i = 0; i < args.length; i += 2) {
        if (!["--input", "--output"].includes(args[i]) || !args[i + 1] || options[args[i]])
            throw new Error("Expected unique --input and --output");
        options[args[i]] = args[i + 1];
    }
    if (!options["--input"] || !options["--output"]) throw new Error("--input and --output are required");
    const result = await runAnalysis(options["--input"], options["--output"]);
    process.stdout.write(JSON.stringify({ ok: true, kind: "paired-analysis-result", ...result }) + "\n");
}
if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href)
    main().catch((error) => {
        process.stderr.write(
            JSON.stringify({ ok: false, kind: "paired-analysis-error", message: String(error) }) + "\n",
        );
        process.exitCode = 6;
    });
