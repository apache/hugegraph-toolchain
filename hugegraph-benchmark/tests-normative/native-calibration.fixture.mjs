/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { promisify } from "node:util";
import { controllerPath } from "../dist/native-controller.js";

// Use the independent reader as an oracle. Leave the public CLI with no
// Node interpreter, including when a canonical path differs from its alias.
export async function verifyGateController(route, opts, expected) {
    if (process.platform === "win32") return;
    const out = opts.outputDirectory + "-native";
    const invoke = async (timeout, dir) =>
        promisify(execFile)(
            controllerPath,
            [
                "http",
                "calibration",
                route,
                opts.inputFile,
                "--out",
                dir,
                "--timeout-ms",
                String(timeout),
                "--max-bytes",
                String(opts.maxBytes),
            ],
            { env: { ...process.env, PATH: out, HGBENCH_NODE: join(out, "missing-node") } },
        );
    const { stdout } = await invoke(opts.timeoutMs, out);
    const data = JSON.parse(stdout).data;
    assert.equal(data.status, expected.status);
    for (const name of ["input.json", "report.json", "report.lock.json"]) {
        const actual = await readFile(join(out, name)),
            reference = await readFile(join(expected.directory, name));
        assert(actual.equals(reference), route + " differs: " + name);
    }
    if (route === "known-regression") {
        await assert.rejects(invoke(1000, out + "-deadline"), (e) => e.code === 6);
        const partial = JSON.parse(await readFile(join(out + "-deadline", "partial.json")));
        assert.equal(partial.status, "unknown");
        assert.equal(partial.arms.length, 16);
        assert.deepEqual(partial.verification.issues, ["KNOWN_DEADLINE"]);
    }
}
