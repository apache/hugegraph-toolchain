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

import { createInterface } from "node:readline";
import { hostname, arch, platform, release, cpus, totalmem } from "node:os";
import { join } from "node:path";
import { put } from "./common.mjs";
import { run } from "./runner.mjs";

// Compatibility engine only. Go owns the case order, budgets, receipts and decisions.
const processors = cpus();
console.log(
    JSON.stringify({
        node: process.version,
        hostname: hostname(),
        platform: platform(),
        arch: arch(),
        release: release(),
        cpus: processors.length,
        cpuModel: processors[0]?.model,
        hostMemoryBytes: totalmem(),
    }),
);
for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
    const input = JSON.parse(line);
    const { id, probePhase: phase } = input;
    if (!/^p\d{4,}$/.test(id) || !["preflight", "postcheck"].includes(phase)) throw new Error("Invalid probe identity");
    const directory = join(process.argv[2], phase);
    const result = await run(input, join(directory, id + ".ndjson"));
    await put(join(directory, id + ".json"), result);
    console.log(JSON.stringify({ id, phase }));
}
