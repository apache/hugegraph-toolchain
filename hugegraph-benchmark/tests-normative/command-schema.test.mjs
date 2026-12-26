/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import test from "node:test";
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { mkdtemp, readFile, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

import { controllerPath } from "../dist/native-controller.js";
import { schemas } from "../dist/contracts.js";
import { httpAnyProfileSchema } from "../dist/http-contracts.js";
import { readJson } from "../dist/io.js";

const exec = promisify(execFile);
const cli = (args) => exec(process.execPath, [resolve("dist/cli.js"), ...args], { timeout: 10000 });
const schema = async (selector, extra = []) => JSON.parse((await cli([...extra, "schema", selector])).stdout).data;

test("nested command schema matches the existing public command tree at each depth", async () => {
    const tree = await schema("commands");
    for (const path of ["http", "http.calibration", "http.calibration.acceptance", "http.capacity.confirmation.plan"]) {
        let expected = tree;
        for (const part of path.split(".")) expected = expected.commands.find((c) => c.name === part);
        assert.ok(expected, path);
        assert.deepEqual(await schema("command:" + path), expected);
    }
});

test("querying an execution command does not require its arguments or create a task store", async (t) => {
    const directory = await mkdtemp(join(tmpdir(), "hgbench-command-schema-"));
    t.after(() => rm(directory, { recursive: true, force: true }));
    const result = await schema("command:task.run", ["--root", join(directory, "uncreated")]);
    assert.equal(result.name, "run");
    assert.ok(result.options.some((option) => option.flags === "--plan <file>" && option.required));
    assert.deepEqual(await readdir(directory), []);
});

test("empty, unknown and internal command selectors remain structured usage errors", async () => {
    for (const path of [
        "",
        "http..plan",
        "http.",
        "missing",
        "http.missing",
        "__worker",
        "__task-worker",
        "http.__worker",
    ]) {
        await assert.rejects(cli(["schema", "command:" + path]), (error) => {
            assert.equal(error.code, 2);
            assert.equal(error.stderr, "");
            const response = JSON.parse(error.stdout);
            assert.equal(response.ok, false);
            assert.equal(response.error.code, "UNKNOWN_COMMAND");
            return true;
        });
    }
});

test("native input errors retain command exit codes, paths and the SDK's ordered schema issues", async (t) => {
    if (!["darwin", "linux"].includes(process.platform)) return t.skip("native POSIX tasks");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-native-diagnostic-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = join(dir, "输入.json");
    const options = {
        cwd: dir,
        env: { ...process.env, HGBENCH_NODE: join(dir, "missing-node"), PATH: dir },
        timeout: 10000,
    };
    const check = async (args, contract, raw) => {
        await writeFile(file, raw);
        const expected = await readJson(file, contract).then(
            () => assert.fail("Expected invalid fixture"),
            (e) => e,
        );
        assert.equal(expected.exitCode, 2);
        await assert.rejects(exec(controllerPath, args, options), (e) => {
            assert.equal(e.code, 2, e.stdout + e.stderr);
            assert.equal(e.stderr, "");
            const result = JSON.parse(e.stdout);
            assert.equal(result.ok, false);
            assert.equal(result.error.code, expected.code);
            assert.equal(result.error.message, expected.message);
            assert.equal(JSON.stringify(result.error.details), JSON.stringify(expected.details));
            return true;
        });
    };
    const profile = JSON.parse(await readFile("examples/http-gremlin.json"));
    for (const args of [
        ["http", "validate", file],
        ["http", "run", file, "--out", "new", "--dry-run"],
        ["graph", "run", file, "--out", "new", "--dry-run"],
        ["http", "throughput", "run", file, "--out", "new", "--dry-run"],
    ])
        await check(args, httpAnyProfileSchema, "{}");
    for (const [cmd, contract] of [
        [["graph", "benchmark", file, "--out", "new", "--dry-run"], "graph-project"],
        [["http", "generate", file, "--out", "new", "--dry-run"], "http-suite-settings"],
        [["task", "plan", file, "--out", "new", "--dry-run"], "task-plan"],
        [["benchmark", "validate", file], "sf100-plan"],
        [["plan", file, "--dry-run"], "plan"],
    ])
        await check(cmd, schemas[contract], "{}");
    for (const change of [
        { loads: [{}] },
        { loads: [{ model: "closed", id: "a", concurrency: 0 }] },
        { cases: [{ x: 1 }] },
        { name: "?" },
        { name: "?", target: { ...profile.target, label: "😀".repeat(256) } },
        { endpoint: "invalid" },
        { loads: [] },
    ]) {
        await check(["http", "validate", file], httpAnyProfileSchema, JSON.stringify({ ...profile, ...change }));
    }
    for (const raw of [
        "",
        "{",
        "{bad",
        '{"x":1,}',
        "[1,]",
        '{"输入":"😀",\r\nx:4}',
        '"incomplete',
        '{"x":1e}',
        '{"x":"\\u45"}',
        "not JSON",
        "[] null",
    ])
        await check(["http", "validate", file], httpAnyProfileSchema, raw);
    assert.deepEqual(await readdir(dir), ["输入.json"]);
});
