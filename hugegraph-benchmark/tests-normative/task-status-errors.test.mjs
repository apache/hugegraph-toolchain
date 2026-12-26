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

import { test } from "node:test";
import { createHash } from "node:crypto";
import assert from "node:assert/strict";
import { chmod, lstat, mkdir, mkdtemp, readFile, readdir, rm, symlink, writeFile } from "node:fs/promises";
import { hostname, tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { controllerPath } from "../dist/native-controller.js";
import { taskRequestId, taskSnapshot } from "../dist/tasks.js";

const id = "task-" + "a".repeat(32);
async function fixture(t) {
    const base = await mkdtemp(join(tmpdir(), "hgbench-task-status-"));
    t.after(() => rm(base, { recursive: true, force: true }));
    return base;
}
async function record(root, patch = {}) {
    const directory = join(root, "tasks", id);
    await mkdir(directory, { recursive: true });
    await writeFile(
        join(directory, "state.json"),
        JSON.stringify({
            schemaVersion: 1,
            taskId: id,
            planDigest: "b".repeat(64),
            state: "completed",
            phase: "finished",
            createdAt: new Date().toISOString(),
            updatedAt: new Date().toISOString(),
            dispatched: true,
            effect: "unknown",
            processExitCode: 0,
            error: null,
            ...patch,
        }),
    );
    return directory;
}

test("task status: missing root, registry and task stay scoped and never create records", async (t) => {
    const base = await fixture(t);
    for (const element of ["root", "store", "task"]) {
        const root = join(base, element);
        if (element !== "root") await mkdir(root);
        if (element === "task") await mkdir(join(root, "tasks"));
        await assert.rejects(taskSnapshot(root, id), (error) => {
            assert.equal(error.code, "TASK_NOT_FOUND");
            assert.equal(error.exitCode, 3);
            assert.equal(error.retryable, false);
            assert.equal(error.details.host, hostname());
            assert.equal(error.details.root, resolve(root));
            assert.equal(error.details.taskId, id);
            assert.equal(error.details.missingElement, element);
            assert.equal(error.details.componentOutcome, "unknown");
            assert.equal(error.details.automaticReplayAllowed, false);
            return true;
        });
        await assert.rejects(lstat(join(root, "tasks", id)), (error) => error.code === "ENOENT");
        if (element === "root") await assert.rejects(lstat(root), (error) => error.code === "ENOENT");
        else assert.deepEqual(await readdir(root), element === "task" ? ["tasks"] : []);
    }
});

test("task status: public CLI returns a missing-record JSON error for the original request selector", async (t) => {
    const base = await fixture(t);
    const root = join(base, "uncreated-root");
    await assert.rejects(
        promisify(execFile)(process.execPath, [
            "dist/cli.js",
            "--root",
            root,
            "task",
            "status",
            "--request-id",
            "not-submitted",
        ]),
        (error) => {
            assert.equal(error.code, 3);
            assert.equal(error.stderr, "");
            const response = JSON.parse(error.stdout);
            assert.equal(response.schemaVersion, 1);
            assert.equal(response.ok, false);
            assert.equal(response.error.code, "TASK_NOT_FOUND");
            assert.equal(response.error.details.taskId, taskRequestId("not-submitted"));
            assert.equal(response.error.details.automaticReplayAllowed, false);
            assert.equal(response.error.details.componentOutcome, "unknown");
            return true;
        },
    );
    await assert.rejects(lstat(root), (error) => error.code === "ENOENT");
});

test("native controls diagnose absent metadata and invalid selectors without starting a JS process", async (t) => {
    if (process.platform === "win32") return t.skip("Native task owners require Unix");
    const base = await fixture(t);
    const directory = join(base, "tasks", id);
    await mkdir(directory, { recursive: true });
    const run = (args) =>
        promisify(execFile)(controllerPath, ["--root", base, "task", ...args], {
            env: { ...process.env, PATH: base, HGBENCH_NODE: join(base, "absent-node") },
        });
    for (const op of ["status", "wait", "cancel", "events", "logs", "artifacts"]) {
        await assert.rejects(run([op, "--id", id]), (e) => {
            const { error } = JSON.parse(e.stdout);
            assert.equal(e.code, 3);
            assert.equal(error.code, "TASK_METADATA_MISSING");
            assert.equal(error.details.path, join(directory, "state.json"));
            assert.equal(error.details.automaticReplayAllowed, false);
            return true;
        });
    }
    for (const [args, code] of [
        [["status"], "INVALID_SELECTOR"],
        [["status", "--request-id", "two words"], "INVALID_REQUEST_ID"],
        [["events", "--id", "bad", "--limit", "0"], "INVALID_CURSOR"],
        [["cancel", "--id", "bad"], "INVALID_TASK_ID"],
    ]) {
        await assert.rejects(run(args), (e) => e.code === 2 && JSON.parse(e.stdout).error.code === code);
    }
    assert.deepEqual(await readdir(directory), []);
});

test("task status: malformed root, registry and task entries cannot be mistaken for missing records", async (t) => {
    const base = await fixture(t);
    const fileRoot = join(base, "file-root");
    await writeFile(fileRoot, "occupied");
    await assert.rejects(taskSnapshot(fileRoot, id), (error) => error.code === "TASK_STORE_INVALID");
    const brokenRoot = join(base, "broken-root");
    await symlink(join(base, "absent-target"), brokenRoot);
    await assert.rejects(taskSnapshot(brokenRoot, id), (error) => error.code === "TASK_STORE_INVALID");
    const root = join(base, "root");
    await mkdir(root);
    await writeFile(join(root, "tasks"), "occupied");
    await assert.rejects(taskSnapshot(root, id), (error) => error.code === "TASK_STORE_INVALID");
    await rm(join(root, "tasks"));
    const healthy = join(base, "healthy");
    await record(healthy);
    await symlink(join(healthy, "tasks"), join(root, "tasks"));
    await assert.rejects(taskSnapshot(root, id), (error) => error.code === "TASK_STORE_INVALID");
    await rm(join(root, "tasks"));
    await mkdir(join(root, "tasks"));
    await symlink(join(healthy, "tasks", id), join(root, "tasks", id));
    await assert.rejects(taskSnapshot(root, id), (error) => error.code === "TASK_DIRECTORY_INVALID");
    const alias = join(base, "healthy-alias");
    await symlink(healthy, alias);
    assert.equal((await taskSnapshot(alias, id)).state, "completed");
});

test("task status: reserved, corrupt and unreadable metadata remain distinct from absent tasks", async (t) => {
    const root = await fixture(t);
    const directory = join(root, "tasks", id);
    await mkdir(directory, { recursive: true });
    await assert.rejects(taskSnapshot(root, id), (error) => {
        assert.equal(error.code, "TASK_METADATA_MISSING");
        assert.equal(error.details.automaticReplayAllowed, false);
        return true;
    });
    await writeFile(join(directory, "state.json"), "not-json");
    await assert.rejects(taskSnapshot(root, id), (error) => error.code === "TASK_METADATA_INVALID");
    await rm(join(directory, "state.json"));
    const healthy = join(root, "healthy");
    await record(healthy);
    await symlink(join(healthy, "tasks", id, "state.json"), join(directory, "state.json"));
    await assert.rejects(taskSnapshot(root, id), (error) => error.code === "TASK_METADATA_UNREADABLE");
    await rm(join(directory, "state.json"));
    await record(root, { state: "running", phase: "execute", processExitCode: null });
    assert.equal((await taskSnapshot(root, id)).ownerStatus, "missing");
    await symlink(join(healthy, "tasks", id, "state.json"), join(directory, "owner.json"));
    await assert.rejects(taskSnapshot(root, id), (error) => error.code === "TASK_METADATA_UNREADABLE");
});

test("task status: real permission failures are unreadable, never missing records", async (t) => {
    if (process.getuid?.() === 0) return t.skip("root bypasses POSIX mode permissions");
    const root = await fixture(t);
    const directory = await record(root);
    const state = join(directory, "state.json");
    await chmod(state, 0);
    try {
        await assert.rejects(taskSnapshot(root, id), (error) => {
            assert.equal(error.code, "TASK_METADATA_UNREADABLE");
            assert.equal(error.details.cause, "EACCES");
            return true;
        });
    } finally {
        await chmod(state, 0o600);
    }
    await chmod(join(root, "tasks"), 0);
    try {
        await assert.rejects(taskSnapshot(root, id), (error) => {
            assert.equal(error.code, "TASK_STORE_UNREADABLE");
            assert.equal(error.details.cause, "EACCES");
            assert.equal(error.details.automaticReplayAllowed, false);
            return true;
        });
    } finally {
        await chmod(join(root, "tasks"), 0o700);
    }
});

test("native task reads classify damaged state and owners without changing the store", async (t) => {
    if (process.platform === "win32") return t.skip("Native task owners require Unix");
    const root = await fixture(t);
    const directory = await record(root, { state: "running", phase: "execute" });
    const stateFile = join(directory, "state.json");
    const original = JSON.parse(await readFile(stateFile, "utf8"));
    const run = async (...args) =>
        JSON.parse(
            (
                await promisify(execFile)(controllerPath, ["--root", root, "task", ...args], {
                    env: { ...process.env, HGBENCH_NODE: join(root, "absent-node") },
                })
            ).stdout,
        );
    for (const [command, flags, code] of [
        ["logs", ["--stream", "side", "--stream", "stdout"], "CLI_USAGE"],
        ["events", ["--limit", "bad", "--limit", "1"], "CLI_USAGE"],
        ["wait", ["--timeout-ms", "bad", "--timeout-ms", "0"], "INVALID_TIMEOUT"],
    ]) {
        await assert.rejects(
            run(command, "--id", id, ...flags),
            (e) => e.code === 2 && JSON.parse(e.stdout).error.code === code,
        );
    }
    assert.equal(
        (await run("logs", "--id", id, "--stream", "stdout", "--stream", "stderr")).data.path,
        join(directory, "stderr.log"),
    );
    const fail = (code) => (e) => e.code === 2 && JSON.parse(e.stdout).error.code === code;
    for (const [patch, code] of [
        [{ taskId: "renamed" }, "TASK_IDENTITY_INVALID"],
        [{ taskId: "renamed", phase: "invalid" }, "TASK_METADATA_INVALID"],
        [{ updatedAt: "2000-01-01T1:02:03Z" }, "TASK_METADATA_INVALID"],
        [{ createdAt: "2000-01-01T01:02:03,456Z" }, "TASK_METADATA_INVALID"],
    ]) {
        await writeFile(stateFile, JSON.stringify({ ...original, ...patch }));
        await assert.rejects(run("status", "--id", id), fail(code));
    }
    await writeFile(stateFile, JSON.stringify({ ...original, updatedAt: "2024-02-29T01:02:03.123456789123Z" }));
    const ownerFile = join(directory, "owner.json");
    const owner = {
        host: hostname() + "-other",
        pid: Number.MAX_SAFE_INTEGER,
        start: "unknown",
        token: "00000000-0000-4000-8000-000000000000",
    };
    await writeFile(ownerFile, JSON.stringify(owner));
    assert.equal((await run("status", "--id", id)).data.ownerStatus, "different-host");
    await writeFile(ownerFile, JSON.stringify({ ...owner, token: "12345678-1234-0000-0000-123456789abc" }));
    await assert.rejects(run("cancel", "--id", id), fail("TASK_METADATA_INVALID"));
    assert.deepEqual((await readdir(directory)).sort(), ["owner.json", "state.json"]);
    const missing = "task-" + "b".repeat(32);
    await mkdir(join(root, "tasks", missing));
    const page = await run("list");
    assert.deepEqual(
        page.data.items.map((row) => row.error.code),
        ["TASK_METADATA_INVALID", "TASK_METADATA_MISSING"],
    );
    assert.equal(page.data.entryErrors, 2);
    assert.deepEqual(page.nextActions, []);
});

test("native task evidence replays event payloads, partial UTF-8 and sealed nested files", async (t) => {
    if (process.platform === "win32") return t.skip("Native task owners require Unix");
    const root = await fixture(t);
    const dir = await record(root);
    const run = async (command, ...args) =>
        JSON.parse(
            (
                await promisify(execFile)(controllerPath, ["--root", root, "task", command, "--id", id, ...args], {
                    env: { ...process.env, HGBENCH_NODE: join(root, "absent-node") },
                })
            ).stdout,
        ).data;
    const events =
        '{"type":"started","at":"2024-01-01T00:00:00Z","data":{"z":-0,"a":1.0},' +
        '"sequence":1.0,"taskId":"' +
        id +
        '","schemaVersion":1}\n{"partial"';
    await writeFile(join(dir, "events.ndjson"), events);
    const page = await run("events");
    assert.deepEqual(Object.keys(page), ["events", "nextCursor", "hasMore"]);
    assert.equal(JSON.stringify(page.events[0].data), '{"z":0,"a":1}');
    assert.equal(page.nextCursor, 1);
    await assert.rejects(
        run("events", "--after-cursor", "9"),
        (e) => e.code === 2 && JSON.parse(e.stdout).error.code === "INVALID_CURSOR",
    );
    await writeFile(join(dir, "stdout.log"), Buffer.from([65, 0xe2, 0x82]));
    assert.equal((await run("logs")).text, "A\uFFFD");
    await mkdir(join(dir, "nested"));
    const files = [];
    for (const name of [
        "plan.json",
        "controller.json",
        "submission.json",
        "events.ndjson",
        "outcome.json",
        "nested/trace\\part",
    ]) {
        const data = Buffer.from(name === "events.ndjson" ? events : name);
        await writeFile(join(dir, name), data);
        files.push({ path: name, bytes: data.length, sha256: createHash("sha256").update(data).digest("hex") });
    }
    const save = async (files) =>
        writeFile(join(dir, "evidence.json"), JSON.stringify({ schemaVersion: 1, taskId: id, files }));
    await save(files);
    assert.deepEqual((await run("artifacts")).files, files);
    await save(files.slice(1));
    await assert.rejects(
        run("artifacts"),
        (e) => e.code === 6 && JSON.parse(e.stdout).error.code === "TASK_EVIDENCE_INCOMPLETE",
    );
    await save([...files, files[0]]);
    await assert.rejects(
        run("artifacts"),
        (e) => e.code === 2 && JSON.parse(e.stdout).error.code === "SF100_PROTOCOL_INVALID",
    );
});
