/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import { test } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, mkdir, readFile, rm, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { setTimeout as delay } from "node:timers/promises";
import { withThroughputProgress } from "../dist/native-schedule.js";
import { controllerPath } from "../dist/native-controller.js";

test(
    "calibration ownership preserves graph input, flushes on release or disconnect and reaps a stalled provider",
    {
        skip: process.platform === "win32",
        timeout: 20000,
    },
    async (t) => {
        const root = await mkdtemp(join(tmpdir(), "hgbench-provider-owner-"));
        t.after(() => rm(root, { recursive: true, force: true }));
        const fixture = `
        import {writeFileSync} from "node:fs";
        import {basename,dirname,join} from "node:path";
        const dir=dirname(process.argv[2]), mode=basename(dir);
        if(mode==="failure"){process.stderr.write("missing fixture input");process.exit(3)}
        process.once("SIGTERM",()=>{if(mode==="stalled")return;
            setTimeout(()=>{writeFileSync(join(dir,"flushed"),"complete");process.exit(0)},100)});
        writeFileSync(join(dir,"pid"),String(process.pid));
        if(mode!=="timeout")console.log(JSON.stringify({endpoint:"http://127.0.0.1:1234",parent:process.ppid,wall:process.argv[3]}));
        setInterval(()=>{},1000);
    `;
        for (const f of ["light-provider.mjs", "graph-provider.mjs"]) await writeFile(join(root, f), fixture);
        for (const mode of ["release", "disconnected", "group", "stalled", "timeout", "failure", "collision"])
            await t.test(mode, async () => {
                const directory = join(root, mode);
                await mkdir(directory);
                const graphInput = { cases: [{ id: "neighbors", answer: "图🌐" }] };
                const inputPath = join(directory, "provider-input.json");
                if (mode === "collision") await writeFile(inputPath, "previous");
                const owner = spawn(controllerPath, ["__calibration-provider"], {
                    detached: true,
                    stdio: ["pipe", "pipe", "pipe"],
                });
                const closed = once(owner, "close");
                const lines = createInterface({ input: owner.stdout });
                const it = lines[Symbol.asyncIterator]();
                const frame = async () => JSON.parse((await it.next()).value);
                const send = (msg) => owner.stdin.write(JSON.stringify(msg) + "\n");
                const graph = mode === "release" || mode === "collision";
                owner.stderr.resume();
                try {
                    send({
                        node: process.execPath,
                        components: root,
                        directory,
                        track: graph ? "graph" : "http",
                        graphInput: graph ? graphInput : undefined,
                    });
                    if (mode === "collision") {
                        const fault = await frame();
                        assert.equal(fault.action, "file-error");
                        assert.equal(fault.fault.code, "EEXIST");
                        assert.equal(await readFile(inputPath, "utf8"), "previous");
                        await assert.rejects(stat(join(directory, "pid")), { code: "ENOENT" });
                        return;
                    }
                    assert.equal((await frame()).action, "provider-launch");
                    if (graph) assert.equal(await readFile(inputPath, "utf8"), JSON.stringify(graphInput));
                    send({ wallMs: 5000, startupMs: mode === "timeout" ? 600 : 3000 });
                    if (mode === "failure" || mode === "timeout") {
                        const error = await frame();
                        assert.equal(error.action, "provider-error");
                        assert.equal(
                            error.message,
                            mode === "timeout"
                                ? "Calibration provider startup deadline"
                                : "Calibration provider exited: missing fixture input",
                        );
                    } else {
                        const ready = await frame();
                        assert.equal(ready.action, "provider-ready");
                        const id = JSON.parse(ready.line);
                        assert.equal(id.parent, owner.pid);
                        assert.equal(id.wall, "5000");
                        if (mode === "group") {
                            process.kill(-owner.pid, "SIGTERM");
                            await delay(30); // The adapter also releases after receiving its group signal.
                        }
                        if (mode === "disconnected" || mode === "group") owner.stdin.end();
                        else send({});
                    }
                    const [code, signal] = await closed;
                    assert.equal(signal, null);
                    assert.equal(code, 0);
                    if (mode !== "failure") {
                        const pid = Number(await readFile(join(directory, "pid"), "utf8"));
                        assert.throws(() => process.kill(pid, 0), { code: "ESRCH" });
                        if (mode !== "stalled")
                            assert.equal(await readFile(join(directory, "flushed"), "utf8"), "complete");
                    }
                } finally {
                    owner.stdin.destroy();
                    lines.close();
                    await closed;
                }
            });
    },
);

test(
    "the throughput attempt owns the provider socket and flushes samples on release or adapter loss",
    { skip: process.platform === "win32" },
    async (t) => {
        const root = await mkdtemp(join(tmpdir(), "hgbench-attempt-provider-"));
        t.after(() => rm(root, { recursive: true, force: true }));
        const cases = ["first", "second", "unused"].map((id) => ({
            id,
            requestPool: [{ method: "GET", expectedStatus: 200, rule: { kind: "vertex", id, label: "person" } }],
        }));
        for (const track of ["http", "graph"]) {
            const directory = join(root, track),
                provider = join(directory, "calibration-provider/provider");
            let endpoint, pid;
            const disconnected = new Error("adapter disconnected");
            const pending = withThroughputProgress(
                {
                    directory,
                    profile: { cases },
                    suiteSize: cases.length,
                    taskRoot: root,
                    inputSha256: "b".repeat(64),
                    startedAtMs: Date.now(),
                    preview: { track, cases: ["first"], budgetMs: 60000, cleanupReserveMs: 5000 },
                },
                async (update, _prepare, control) => {
                    endpoint = await control.startProvider(["second", "first"]);
                    await assert.rejects(control.startProvider(["second", "first"]), /already started/);
                    if (track === "graph") {
                        assert.equal(
                            await readFile(join(directory, "provider-input.json"), "utf8"),
                            JSON.stringify({ cases: [cases[1], cases[0]] }),
                        );
                        const response = await fetch(endpoint + "/first/0");
                        assert.equal(response.status, 200);
                        assert.equal((await response.json()).id, "first");
                        throw disconnected;
                    }
                    pid = JSON.parse(await readFile(join(provider, "ready.json"))).pid;
                    await control.stopProvider();
                    await update("finished", { elapsedMs: 1 });
                },
            );
            if (track === "graph") await assert.rejects(pending, (e) => e === disconnected);
            else await pending;
            const summary = JSON.parse(await readFile(join(provider, "summary.json")));
            assert.equal(summary.status, "completed");
            if (track === "graph") assert.equal(summary.requests, 1);
            if (pid) assert.throws(() => process.kill(pid, 0), { code: "ESRCH" });
            await assert.rejects(fetch(endpoint, { signal: AbortSignal.timeout(2000) }));
        }
    },
);
