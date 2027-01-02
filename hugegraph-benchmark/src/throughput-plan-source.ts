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

import { cpus, hostname, platform, arch, release, totalmem } from "node:os";
import { fileURLToPath } from "node:url";
import { resolve } from "node:path";
import { hash, nativeFileError, writeComponentResult, type NativeFileFault } from "./io.js";
import type { HttpProfile } from "./http-contracts.js";

// The v1 calibration fingerprint includes the actual driver runtime. Both
// planners use its own OS values, canonical encoding and graph answer writer.
type PlanFact =
    | { action: "driver" }
    | { action: "response-sizes"; value?: HttpProfile["cases"] }
    | { action: "file-error"; fault: NativeFileFault }
    | { action: "decode-text"; bytes: string }
    | { action: "digest"; value: unknown };
export async function throughputPlanFact(step: PlanFact) {
    if (step.action === "digest") return hash(step.value);
    if (step.action === "file-error") throw nativeFileError(step.fault);
    if (step.action === "decode-text") return Buffer.from(step.bytes, "base64").toString();
    if (step.action === "driver")
        return {
            nodeBinary: process.execPath,
            runtime: {
                node: process.version,
                hostname: hostname(),
                platform: platform(),
                arch: arch(),
                release: release(),
                cpus: cpus().map((c) => c.model),
                totalmem: totalmem(),
            },
        };
    if (step.action !== "response-sizes" || !step.value) throw new Error("Unexpected throughput plan action");
    const { graphResponse } = await import(new URL("../components/http/graph-validation.mjs", import.meta.url).href);
    const responseBytes: Record<string, number> = {};
    for (const c of step.value) {
        if (c.id === "point") continue;
        responseBytes[c.id] = c.requestPool!.reduce(
            (max, r) => Math.max(max, Buffer.byteLength(JSON.stringify(graphResponse(r)))),
            0,
        );
    }
    return responseBytes;
}

if (process.argv[2] === "--fact" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await writeComponentResult(async () => {
        const chunks = [];
        for await (const chunk of process.stdin) chunks.push(chunk);
        return throughputPlanFact(JSON.parse(Buffer.concat(chunks).toString()));
    });
}
