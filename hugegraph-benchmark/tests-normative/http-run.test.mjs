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
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import http from "node:http";
import { mkdtemp, rm, readFile, writeFile, stat, appendFile, realpath } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { registerHttpGo } from "../dist/http-go.js";
import { analyzeStage } from "../components/http/analyzer.mjs";
import { runHttpProfile, httpRunSummary } from "../dist/http-run.js";
import { cancelTask, waitTask, taskRequestId, freezeTaskPlan } from "../dist/tasks.js";
import { ownedControllerTask } from "../dist/native-task-plan.js";
import { hash } from "../dist/io.js";
const exec = promisify(execFile);
async function fixture(t) {
    const directory = await mkdtemp(join(tmpdir(), "hgbench-http-run-"));
    t.after(() => rm(directory, { recursive: true, force: true }));
    let requests = 0;
    const server = http.createServer((req, res) => {
        requests++;
        req.resume();
        res.end(JSON.stringify({ result: { data: [42] } }));
    });
    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    t.after(
        () =>
            new Promise((r) => {
                server.closeAllConnections();
                server.close(r);
            }),
    );
    const profile = {
        schemaVersion: 1,
        kind: "http-benchmark-profile",
        name: "one-command",
        endpoint: `http://127.0.0.1:${server.address().port}/gremlin`,
        target: {
            label: "Protocol fixture",
            build: "development",
            mode: "fixture",
            environment: "No graph performance result",
        },
        cases: [{ id: "one", body: { gremlin: "17+25" }, checks: [{ pointer: "/result/data", equals: [42] }] }],
        loads: [{ id: "open-10", model: "open", ratePerSecond: 10, maxInFlight: 2, maxStartDelayMs: 1000 }],
        repeats: 1,
        warmupMs: 0,
        durationMs: 200,
        requestTimeoutMs: 1000,
        drainMs: 1000,
        maxRequestsPerPhase: 1000,
        maxResponseBytes: 4096,
        maxTraceBytes: 1048576,
    };
    const file = join(directory, "profile.json");
    await writeFile(file, JSON.stringify(profile));
    return { directory, file, profile, requests: () => requests };
}
test("one-command CLI performs a real HTTP run and exposes the existing report; repeated output cannot redispatch", async (t) => {
    const f = await fixture(t),
        out = join(f.directory, "run"),
        root = join(f.directory, "state");
    const args = [resolve("dist/cli.js"), "--root", root, "http", "run", f.file, "--out", out, "--request-id", "one"];
    const r = JSON.parse((await exec(process.execPath, args, { timeout: 30000 })).stdout);
    assert.equal(r.ok, true);
    assert.equal(r.data.task.state, "completed");
    assert.equal(r.data.summary.reportAvailable, true);
    assert.equal(r.data.summary.runs[0].correct, 2);
    assert.equal(r.data.summary.performanceAccepted, false);
    assert.equal(f.requests(), 2);
    const saved = JSON.parse(await readFile(join(out, "run.json"))),
        report = JSON.parse(await readFile(saved.reportJson));
    assert.equal(report.runs[0].correct, 2);
    assert.equal(report.performanceAccepted, false);
    assert.match(await readFile(saved.reportHtml, "utf8"), /html/i);
    assert.equal(saved.taskId, r.data.taskId);
    assert.equal(saved.rawDirectory, join(out, "evidence"));
    for (const removed of ["intent.json", "plan", "evidence/task.json", "evidence/task.source.json", "evidence/output"])
        await assert.rejects(stat(join(out, removed)), { code: "ENOENT" });
    await assert.rejects(
        exec(process.execPath, args, { timeout: 10000 }),
        (e) => JSON.parse(e.stdout).error.code === "HTTP_RUN_EXISTS",
    );
    assert.equal(f.requests(), 2);
});
test("a custom Node adapter can still prepare HTTP plans and runs", async (t) => {
    if (process.platform === "win32") return t.skip("Unix task process groups");
    const f = await fixture(t);
    const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    const root = join(f.directory, "state"),
        out = join(f.directory, "output");
    const shim = join(f.directory, "http-component");
    await writeFile(
        shim,
        `#!/bin/sh
[ "$1" = "$COMPONENT" ] || exit 92
printf '%s\\n' "$2" >> "$CALLS"
exec "$REAL_NODE" "$@"
`,
        { mode: 0o700 },
    );
    const env = {
        ...process.env,
        HGBENCH_NODE: shim,
        REAL_NODE: process.execPath,
        COMPONENT: join(await realpath("dist"), "http-run.js"),
        CALLS: join(f.directory, "calls"),
    };
    const planDir = join(f.directory, "plan");
    const exported = JSON.parse((await exec(binary, ["http", "plan", f.file, "--out", planDir], { env })).stdout);
    assert.equal(exported.command, "http.plan");
    assert.equal(exported.data.executed, false);
    assert.deepEqual(exported.nextActions, [
        { kind: "execute", argv: ["hgbench", "task", "run", "--plan", join(planDir, "task.json"), "--detach"] },
    ]);
    assert.equal(JSON.parse(await readFile(exported.data.taskPlan)).digest, exported.data.planDigest);
    assert.equal(f.requests(), 0);
    const args = ["--root", root, "http", "run", f.file, "--out", out, "--request-id", "native-http"];
    const reply = JSON.parse((await exec(binary, args, { env })).stdout);
    assert.equal(reply.data.task.state, "completed");
    assert.equal(reply.data.summary.runs[0].correct, 2);
    assert.equal(reply.data.summary.performanceAccepted, false);
    assert.equal(f.requests(), 2);
    assert.deepEqual((await readFile(env.CALLS, "utf8")).trim().split("\n"), ["--plan", "--freeze"]);
    await assert.rejects(exec(binary, args, { env }), (e) => JSON.parse(e.stdout).error.code === "HTTP_RUN_EXISTS");
    assert.equal(f.requests(), 2);
});
test("Go schedules both HTTP engines without the Node planning or workflow adapters", async (t) => {
    if (process.platform === "win32") return t.skip("Unix task process groups");
    const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    const f = await fixture(t);
    const guard = join(f.directory, "observe.cjs"),
        calls = join(f.directory, "calls");
    await writeFile(
        guard,
        `if (process.argv[1]?.endsWith("/dist/http-run.js") || process.argv[1]?.endsWith("/components/http/workflow.mjs")) {
        require("node:fs").appendFileSync(process.env.CALLS, process.argv[2] + "\\n");
        process.exit(92);
    }`,
    );
    const env = {
        ...process.env,
        HGBENCH_NODE: process.execPath,
        NODE_OPTIONS: "--require=" + JSON.stringify(guard),
        CALLS: calls,
    };
    const profiles = [f.file];
    if (process.env.HGBENCH_GO_BINARY) {
        const file = join(f.directory, "go.json");
        await registerHttpGo(f.file, process.env.HGBENCH_GO_BINARY, file, {
            gomaxprocs: 2,
            cpuQuotaCores: 2,
            maxRssBytes: 1 << 30,
        });
        profiles.push(file);
    }
    for (const [i, file] of profiles.entries()) {
        const planDir = join(f.directory, "plan-" + i),
            before = f.requests();
        const { stdout } = await exec(binary, ["http", "plan", file, "--out", planDir], { env });
        const plan = JSON.parse(stdout).data;
        const frozen = JSON.parse(await readFile(plan.taskPlan));
        assert.equal(plan.planDigest, frozen.digest);
        assert.equal(frozen.plan.command[1], "__http-workflow");
        assert.equal(f.requests(), before);
        const out = join(f.directory, "out-" + i),
            root = join(f.directory, "registry-" + i);
        const args = ["--root", root, "http", "run", file, "--out", out, "--request-id", "single"];
        const run = JSON.parse((await exec(binary, args, { env, timeout: 30000 })).stdout).data;
        assert.equal(run.task.state, "completed");
        assert.equal(run.summary.runs[0].correct, 2);
        assert.equal(f.requests() - before, 2);
        await assert.rejects(exec(binary, args, { env }), (e) => JSON.parse(e.stdout).error.code === "HTTP_RUN_EXISTS");
        assert.equal(f.requests() - before, 2);
    }
    await assert.rejects(stat(calls), { code: "ENOENT" });
});

test(
    "a registered CLI workload and its exported task run probes, measure and publish reports without Node",
    { skip: !process.env.HGBENCH_GO_BINARY || process.platform === "win32", timeout: 30000 },
    async (t) => {
        const f = await fixture(t);
        f.profile.serviceChecks = true;
        await writeFile(f.file, JSON.stringify(f.profile));
        const profile = join(f.directory, "registered.json");
        await registerHttpGo(f.file, process.env.HGBENCH_GO_BINARY, profile, {
            gomaxprocs: 2,
            cpuQuotaCores: 2,
            maxRssBytes: 1 << 30,
        });
        const root = join(f.directory, "tasks");
        const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
        const invoke = async (...args) => {
            const { stdout } = await exec(binary, ["--root", root, ...args], {
                env: { ...process.env, HGBENCH_NODE: join(root, "missing-node"), PATH: f.directory },
                timeout: 15000,
            });
            return JSON.parse(stdout).data;
        };
        const planned = await invoke("http", "plan", profile, "--out", join(f.directory, "planned"));
        const frozen = JSON.parse(await readFile(planned.taskPlan));
        assert.equal(frozen.plan.command[1], "__http-workflow");
        assert.equal(f.requests(), 0);
        const task = await invoke("task", "run", "--plan", planned.taskPlan);
        assert.equal(task.state, "completed");
        const direct = await invoke("http", "run", profile, "--out", join(f.directory, "direct"));
        assert.equal(direct.task.state, "completed");
        assert.equal(f.requests(), 8);
        for (const dir of [planned.outputDirectory, direct.rawDirectory]) {
            const implementation = JSON.parse(await readFile(join(dir, "implementation.json")));
            assert.match(implementation.controller.sha256, /^[0-9a-f]{64}$/);
            assert.equal(implementation.node, undefined);
            const report = JSON.parse(await readFile(join(dir, "analysis/report.json")));
            assert.equal(report.runs[0].correct, 2);
            assert.deepEqual(
                report.serviceChecks.map((probe) => probe.passed),
                [true, true],
            );
            assert.equal(report.performanceAccepted, false);
            assert.match(await readFile(join(dir, "analysis/report.html"), "utf8"), /<svg/);
        }
    },
);

test("a windowed child uses the original frozen task digest and cannot start after expiry or a preparation abort", async (t) => {
    if (process.platform === "win32") return t.skip("Unix task process groups");
    const f = await fixture(t),
        root = join(f.directory, "registry");
    const frozen = await freezeTaskPlan({
        schemaVersion: 1,
        kind: "component-task",
        name: "bounded-probe",
        command: [process.execPath, "-p", "42", "\ud800"],
        cwd: f.directory,
        trackedFiles: [f.file],
        effect: "read-only",
        timeoutMs: 15000,
        terminateGraceMs: 1000,
        maxLogBytes: 1048576,
    });
    const submit = (deadlineMs, signal) =>
        ownedControllerTask(["__submit-window", root], { frozen, deadlineMs, budgetMs: 5000 }, signal);
    await assert.rejects(submit(Date.now() - 1), { code: "THROUGHPUT_CANCELLED" });
    const abort = new AbortController();
    abort.abort();
    await assert.rejects(submit(Date.now() + 30000, abort.signal), { name: "AbortError" });
    await assert.rejects(runHttpProfile(f.file, { root, out: join(f.directory, "stopped"), signal: abort.signal }), {
        name: "AbortError",
    });
    // Even when two argv spellings map to the same UTF-8 process argument,
    // retiming the task must verify the original JS identity first.
    const altered = { ...frozen, plan: { ...frozen.plan, command: [...frozen.plan.command.slice(0, -1), "\ufffd"] } };
    await assert.rejects(
        ownedControllerTask(["__submit-window", root], {
            frozen: altered,
            deadlineMs: Date.now() + 30000,
            budgetMs: 5000,
        }),
        { code: "PLAN_DIGEST_MISMATCH" },
    );
    await assert.rejects(stat(root), { code: "ENOENT" });
    await assert.rejects(stat(join(f.directory, "stopped")), { code: "ENOENT" });
    const task = await submit(Date.now() + 30000);
    assert.equal((await waitTask(root, task.taskId, 10000)).state, "completed");
    const { digest, ...expected } = frozen;
    expected.plan = { ...expected.plan, timeoutMs: 5000 };
    assert.deepEqual(JSON.parse(await readFile(join(root, "tasks", task.taskId, "plan.json"))), {
        ...expected,
        digest: hash(expected),
    });
    assert.equal(f.requests(), 0);
});

test("concurrent HTTP submissions reserve one output and point to the original task", async (t) => {
    const f = await fixture(t),
        root = join(f.directory, "registry"),
        out = join(f.directory, "concurrent");
    const options = { root, out, requestId: 'one-<&>"' };
    const attempts = await Promise.allSettled([runHttpProfile(f.file, options), runHttpProfile(f.file, options)]);
    const errors = attempts.filter((a) => a.status === "rejected");
    assert.equal(errors.length, 1);
    assert.equal(errors[0].reason.code, "HTTP_RUN_EXISTS");
    const winner = attempts.find((a) => a.status === "fulfilled").value;
    assert.equal((await waitTask(root, winner.taskId, 10000)).state, "completed");
    assert.equal(f.requests(), 2);
    const saved = JSON.parse(await readFile(join(out, "run.json")));
    assert.equal(saved.taskId, winner.taskId);
    assert.equal(saved.taskId, taskRequestId(options.requestId));
    assert.equal(saved.submissionAcknowledged, true);
    assert.equal(JSON.parse(await readFile(saved.taskPlan)).digest, saved.planDigest);
});

test("the compatibility submitter rejects a reused foreground owner PID before dispatch", async (t) => {
    if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX foreground lifetime");
    const f = await fixture(t),
        root = join(f.directory, "compat-registry"),
        marker = join(f.directory, "dispatched");
    const frozen = await freezeTaskPlan({
        schemaVersion: 1,
        kind: "component-task",
        name: "owner-identity",
        command: [process.execPath, "-e", "require('fs').writeFileSync(process.argv[1], 'dispatched')", marker],
        cwd: f.directory,
        trackedFiles: [f.file],
        effect: "read-only",
        timeoutMs: 10000,
        terminateGraceMs: 1000,
        maxLogBytes: 1048576,
    });
    const foreground = { pid: process.pid, start: "historical start of another process" };
    const reply = await new Promise((accept, reject) => {
        const child = execFile(
            process.execPath,
            [resolve("dist/http-run.js"), "--submit-compat"],
            { encoding: "utf8" },
            (err, stdout) => (err ? reject(err) : accept(JSON.parse(stdout))),
        );
        child.stdin.end(JSON.stringify({ root, frozen, foreground }));
    });
    const id = reply.data.task.taskId;
    assert.deepEqual(JSON.parse(await readFile(join(root, "tasks", id, "launch.json"))).foreground, foreground);
    const terminal = await waitTask(root, id, 5000);
    assert.equal(terminal.state, "cancelled");
    assert.equal(terminal.dispatched, false);
    await assert.rejects(stat(marker), { code: "ENOENT" });
});

test("an invalidated profile, interrupted preparation or expired parent deadline keeps its unacknowledged intent", async (t) => {
    if (process.platform === "win32") return t.skip("Unix task process groups");
    const f = await fixture(t),
        root = join(f.directory, "registry"),
        native = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    const preload = join(f.directory, "before-freeze.cjs");
    await writeFile(
        preload,
        `if (process.execArgv.includes("process.execPath")) {
            if (process.env.FAULT === "drift") require("node:fs").appendFileSync(process.env.PROFILE, " ");
            if (process.env.FAULT === "stop") process.kill(process.ppid, "SIGTERM");
        }`,
    );
    for (const [fault, code] of [
        ["drift", "HTTP_RUN_PROFILE_CHANGED"],
        ["stop", "INTERNAL_ERROR"],
        ["deadline", "HTTP_RUN_DEADLINE"],
    ]) {
        const out = join(f.directory, fault);
        if (fault === "deadline") {
            await assert.rejects(
                runHttpProfile(f.file, { root, out, requestId: fault, executionDeadlineMs: performance.now() - 1 }),
                { code },
            );
        } else {
            const env = {
                ...process.env,
                HGBENCH_NODE: process.execPath,
                NODE_OPTIONS: "--require=" + JSON.stringify(preload),
                PROFILE: f.file,
                FAULT: fault,
            };
            delete env.HGBENCH_LAUNCHER_NODE_VERSION;
            await assert.rejects(
                exec(native, ["--root", root, "http", "run", f.file, "--out", out, "--request-id", fault], { env }),
                (e) => JSON.parse(e.stdout).error.code === code,
            );
        }
        const receipt = JSON.parse(await readFile(join(out, "run.json")));
        assert.equal(receipt.submissionAcknowledged, false);
        assert.equal(receipt.requestId, fault);
        assert.equal(receipt.taskId, taskRequestId(fault));
        await assert.rejects(stat(join(root, "tasks")), { code: "ENOENT" });
        await assert.rejects(runHttpProfile(f.file, { root, out }), { code: "HTTP_RUN_EXISTS" });
    }
    assert.equal(f.requests(), 0);
});
test("losing the parent workflow during HTTP preparation leaves the task undispatched", async (t) => {
    if (process.platform === "win32") return t.skip("Unix task process groups");
    const f = await fixture(t),
        root = join(f.directory, "registry"),
        out = join(f.directory, "output");
    const marker = join(f.directory, "freezing"),
        shim = join(f.directory, "held-adapter");
    await writeFile(
        shim,
        `#!/bin/sh
if [ "$2" = --freeze ]; then
 : > "$MARKER"
 exec sleep 15
fi
exec "$NODE_BIN" "$@"
`,
        { mode: 0o700 },
    );
    const proc = exec(
        resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench"),
        ["__http-profile"],
        { env: { ...process.env, HGBENCH_NODE: shim, MARKER: marker, NODE_BIN: process.execPath }, timeout: 10000 },
    );
    const stopped = proc.catch((e) => e);
    proc.child.stdin.write(JSON.stringify({ file: f.file, options: { root, out, requestId: "lost-workflow" } }) + "\n");
    try {
        const end = Date.now() + 5000;
        while (
            !(await stat(marker).then(
                () => true,
                () => false,
            ))
        ) {
            assert(Date.now() < end, "preparation did not reach the frozen-input stage");
            await new Promise((done) => setTimeout(done, 10));
        }
        proc.child.stdin.destroy();
        const result = await stopped;
        assert.equal(result.code, 6);
        assert.equal(JSON.parse(result.stdout).ok, false);
        assert.equal(JSON.parse(await readFile(join(out, "run.json"))).submissionAcknowledged, false);
        await assert.rejects(stat(join(root, "tasks")), { code: "ENOENT" });
        assert.equal(f.requests(), 0);
    } finally {
        proc.child.stdin.destroy();
        await stopped;
    }
});
test("historical HTTP summaries keep the projection, unavailable reasons and legacy JSON values", async (t) => {
    const dir = await mkdtemp(join(tmpdir(), "hgbench-report-reader-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = join(dir, "report.json");
    const baseline = async () =>
        JSON.parse((await exec(process.execPath, [resolve("dist/http-run.js"), "--summary", file])).stdout).data;
    const compare = async () =>
        assert.deepEqual(JSON.parse(JSON.stringify(await httpRunSummary(file))), await baseline());
    await compare();
    const good = {
        verdict: "partial",
        gates: { sample: "unknown" },
        execution: { planned: 2 },
        runs: [
            {
                caseId: "one",
                loadId: "load",
                repeat: 0,
                scheduled: 1,
                correct: 0,
                failed: 1,
                dropped: 0,
                late: 0,
                correctCompletedInWindowPerSecond: 0,
                issues: ["wrong"],
                extra: 4,
            },
        ],
    };
    const overloaded = structuredClone(good);
    Object.assign(overloaded.runs[0], {
        scheduled: 100,
        sent: 80,
        dropped: 20,
        failed: 4,
        admittedPerSecond: 8,
        diagnostics: {
            phases: [
                { name: "warmup", statusCounts: { 503: 42 } },
                { name: "measurement", statusCounts: { 200: 76, 503: 3, 500: 1 } },
            ],
        },
    });
    await writeFile(file, JSON.stringify(overloaded));
    const summary = (await httpRunSummary(file)).runs[0];
    assert.equal(summary.http503Percent, 3.75);
    assert.equal(summary.overloadSignal, "HTTP_503");
    assert.deepEqual(summary.statusCounts, { 200: 76, 503: 3, 500: 1 });
    for (const text of [
        "[",
        "null",
        JSON.stringify({ ...good, runs: [{}] }),
        JSON.stringify(good),
        JSON.stringify({ ...good, execution: false }),
        JSON.stringify({ ...good, verdict: String.fromCharCode(0xd800) }),
        JSON.stringify(good).replace('"sample":"unknown"', '"sample":1e999,"__proto__":true'),
    ]) {
        await writeFile(file, text);
        await compare();
    }
    await writeFile(file, JSON.stringify(good).replace('"sample":"unknown"', '"sample":1e999'));
    assert.equal((await httpRunSummary(file)).gates.sample, Infinity);
    await writeFile(file, JSON.stringify(good).replace('"repeat":0', '"repeat":-0'));
    assert(Object.is((await httpRunSummary(file)).runs[0].repeat, -0));
    await writeFile(file, " ".repeat(8 * 1024 ** 2 + 1));
    await compare();
});
test("one-command dry-run makes no files or HTTP calls", async (t) => {
    const f = await fixture(t),
        out = join(f.directory, "dry"),
        root = join(f.directory, "state");
    const preview = await runHttpProfile(f.file, { out, root, dryRun: true });
    assert.equal(preview.dispatched, false);
    assert.equal(preview.fixedWindowMs, 200);
    if (process.platform !== "win32") {
        const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
        const args = ["--root", root, "http", "run", f.file, "--out", out, "--dry-run"];
        const env = { ...process.env, HGBENCH_NODE: join(f.directory, "missing-node"), PATH: f.directory };
        const direct = JSON.parse((await exec(binary, args, { env })).stdout);
        assert.deepEqual(direct.data, preview);
        const custom = JSON.parse((await exec(binary, [...args, "--budget-ms", "1e4"], { env })).stdout);
        assert.equal(custom.data.maxExecutionMs, 10000);
        assert.equal(custom.data.cleanupReserveMs, 2500);
    }
    assert.equal(f.requests(), 0);
    await assert.rejects(stat(out), { code: "ENOENT" });
    await assert.rejects(stat(root), { code: "ENOENT" });
});
test("one-command detached run uses the original task cancellation and preserves its run identity", async (t) => {
    const f = await fixture(t),
        out = join(f.directory, "cancel"),
        root = join(f.directory, "state");
    f.profile.durationMs = 30000;
    f.profile.cases.push({ ...f.profile.cases[0], id: "second" });
    await writeFile(f.file, JSON.stringify(f.profile));
    const run = await runHttpProfile(f.file, { out, root, requestId: "cancel" });
    assert(run.taskId);
    const end = Date.now() + 5000;
    try {
        while (!f.requests() && Date.now() < end) await new Promise((r) => setTimeout(r, 10));
        assert(f.requests() > 0, "cancellation exercises an active real HTTP workload");
    } finally {
        await cancelTask(root, run.taskId);
    }
    let state = await waitTask(root, run.taskId, 1000);
    while (!state.terminal) state = await waitTask(root, run.taskId, 1000);
    assert.equal(state.state, "cancelled");
    assert.equal(JSON.parse(await readFile(join(out, "run.json"))).taskId, run.taskId);
    const report = JSON.parse(await readFile(run.reportJson));
    assert.equal(report.verdict, "partial");
    assert.equal(report.execution.plannedRuns, 2);
    assert.equal(report.execution.missingRuns.length, 1);
    assert.equal(report.gates.sampleAccounting, "partial");
    assert.equal(report.performanceAccepted, false);
});
test("one-command entry preserves explicit Go host observation requirements before writes or requests", async (t) => {
    const f = await fixture(t),
        out = join(f.directory, "held");
    Object.assign(f.profile, {
        schemaVersion: 2,
        executor: {
            engine: "go-http-v1",
            hostIdentityGate: true,
            binary: {
                path: "/registered/go",
                sha256: "a".repeat(64),
                sourceSha256: "b".repeat(64),
                goVersion: "go1.27.3",
                goos: "linux",
                goarch: "amd64",
            },
            gomaxprocs: 4,
            cpuQuotaCores: 4,
            maxRssBytes: 3221225472,
            maxPendingBytes: 1048576,
        },
    });
    await writeFile(f.file, JSON.stringify(f.profile));
    await assert.rejects(runHttpProfile(f.file, { out, root: join(f.directory, "state") }), /host identity handshakes/);
    assert.equal(f.requests(), 0);
    await assert.rejects(stat(out), { code: "ENOENT" });
});

test(
    "one-command entry uses the real registered Go executor and preserves raw v3 reporting",
    { skip: !process.env.HGBENCH_GO_BINARY },
    async (t) => {
        const f = await fixture(t),
            go = join(f.directory, "go.json"),
            out = join(f.directory, "go-run");
        await registerHttpGo(f.file, process.env.HGBENCH_GO_BINARY, go, {
            gomaxprocs: 4,
            cpuQuotaCores: 4,
            maxRssBytes: 3221225472,
        });
        const reply = JSON.parse(
            (
                await exec(
                    process.execPath,
                    [resolve("dist/cli.js"), "--root", join(f.directory, "state"), "http", "run", go, "--out", out],
                    { timeout: 30000 },
                )
            ).stdout,
        );
        assert.equal(reply.ok, true);
        assert.equal(reply.data.task.state, "completed");
        assert.equal(reply.data.engine, "go-http-v1");
        const run = JSON.parse(await readFile(join(out, "run.json"))),
            report = JSON.parse(await readFile(run.reportJson));
        assert.equal(report.engine, "go-http-v1");
        assert.equal(report.runs[0].correct, 2);
        assert.equal(f.requests(), 2);
        assert.equal(JSON.parse(await readFile(join(run.rawDirectory, "raw.lock.json"))).schemaVersion, 3);
        assert.equal(report.performanceAccepted, false);
    },
);

test("whole execution deadline retains a partial report and the complete planned denominator", async (t) => {
    const f = await fixture(t);
    f.profile.durationMs = 30000;
    f.profile.cases.push({ ...f.profile.cases[0], id: "second" });
    await writeFile(f.file, JSON.stringify(f.profile));
    const root = join(f.directory, "state");
    const started = Date.now();
    const run = await runHttpProfile(f.file, {
        out: join(f.directory, "budget"),
        root,
        budgetMs: 2000,
        requestId: "budget",
    });
    let state = await waitTask(root, run.taskId, 1000);
    while (!state.terminal) state = await waitTask(root, run.taskId, 1000);
    assert.equal(state.state, "failed");
    assert.equal(state.error.code, "TASK_TIMEOUT");
    assert(Date.now() - started < 6000, "bounded task cleanup exceeded expected local allowance");
    const report = JSON.parse(await readFile(run.reportJson));
    assert.equal(report.verdict, "partial");
    assert.equal(report.execution.plannedRuns, 2);
    // On a slower host the deadline may expire before the first runner starts.
    assert(report.execution.missingRuns.length >= 1 && report.execution.missingRuns.length <= 2);
    assert.equal(report.runs.length + report.execution.missingRuns.length, 2);
});

test("stage-sum rejection and corrupt raw evidence cannot become a successful report", async (t) => {
    const f = await fixture(t),
        root = join(f.directory, "state"),
        out = join(f.directory, "bad-budget");
    await assert.rejects(
        runHttpProfile(f.file, { out, root, budgetMs: 1000, budgetMode: "stage-sum" }),
        (e) => e.code === "HTTP_RUN_BUDGET",
    );
    await assert.rejects(stat(out), { code: "ENOENT" });
    assert.equal(f.requests(), 0);
    const run = await runHttpProfile(f.file, { out: join(f.directory, "normal"), root });
    let state = await waitTask(root, run.taskId, 1000);
    while (!state.terminal) state = await waitTask(root, run.taskId, 1000);
    assert.equal(state.state, "completed");
    await appendFile(join(run.rawDirectory, "traces/r0001.ndjson"), "{}\n");
    await assert.rejects(
        exec(process.execPath, [
            resolve("dist/cli.js"),
            "http",
            "report",
            run.rawDirectory,
            "--out",
            join(f.directory, "corrupt-report"),
        ]),
    );
});

test("failed preflight produces an honest partial report without measurements", async (t) => {
    const f = await fixture(t),
        root = join(f.directory, "state");
    f.profile.serviceChecks = true;
    f.profile.cases[0].checks[0].equals = [99];
    await writeFile(f.file, JSON.stringify(f.profile));
    const run = await runHttpProfile(f.file, { out: join(f.directory, "wrong"), root });
    let state = await waitTask(root, run.taskId, 1000);
    while (!state.terminal) state = await waitTask(root, run.taskId, 1000);
    assert.equal(state.state, "failed");
    const report = JSON.parse(await readFile(run.reportJson));
    assert.equal(report.verdict, "partial");
    assert.equal(report.runs.length, 0);
    assert.equal(report.execution.missingRuns.length, 1);
    assert.notEqual(report.gates.correctness, "passed");
    assert.equal(f.requests(), 1);
});

test(
    "Go execution session keeps native identity enforcement before HTTP",
    { skip: !process.env.HGBENCH_GO_BINARY },
    async (t) => {
        const f = await fixture(t),
            registered = join(f.directory, "go.json");
        await registerHttpGo(f.file, process.env.HGBENCH_GO_BINARY, registered, {
            gomaxprocs: 4,
            cpuQuotaCores: 4,
            maxRssBytes: 3221225472,
        });
        const p = JSON.parse(await readFile(registered));
        const { createGoExecution } = await import("../components/http/go-engine.mjs");
        const execute = await createGoExecution(p);
        const bad = structuredClone(p);
        bad.executor.binary.sha256 = "f".repeat(64);
        const request = join(f.directory, "bad.request.json");
        await writeFile(
            request,
            JSON.stringify({
                schemaVersion: 2,
                id: "r0001",
                profile: bad,
                case: bad.cases[0],
                load: bad.loads[0],
                repeat: 0,
                remainingTraceBytes: bad.maxTraceBytes,
            }),
        );
        await assert.rejects(
            execute([
                "--request",
                request,
                "--trace",
                join(f.directory, "bad.ndjson"),
                "--output",
                join(f.directory, "bad.result.json"),
            ]),
        );
        assert.equal(f.requests(), 0);
    },
);

for (const warmupMs of [0, 30000])
    test(
        `real Go cancellation preserves ${warmupMs ? "unfinished warmup" : "measurement"} and a partial report`,
        { skip: !process.env.HGBENCH_GO_BINARY },
        async (t) => {
            const f = await fixture(t),
                root = join(f.directory, "state"),
                registered = join(f.directory, "go.json");
            f.profile.durationMs = 30000;
            f.profile.warmupMs = warmupMs;
            f.profile.cases.push({ ...f.profile.cases[0], id: "second" });
            await writeFile(f.file, JSON.stringify(f.profile));
            await registerHttpGo(f.file, process.env.HGBENCH_GO_BINARY, registered, {
                gomaxprocs: 4,
                cpuQuotaCores: 4,
                maxRssBytes: 3221225472,
            });
            const run = await runHttpProfile(registered, { out: join(f.directory, "cancel"), root });
            const deadline = Date.now() + 5000;
            try {
                while (!f.requests() && Date.now() < deadline) await new Promise((r) => setTimeout(r, 10));
                assert(f.requests() > 0);
            } finally {
                await cancelTask(root, run.taskId);
            }
            let state = await waitTask(root, run.taskId, 1000);
            while (!state.terminal) state = await waitTask(root, run.taskId, 1000);
            assert.equal(state.state, "cancelled");
            const report = JSON.parse(await readFile(run.reportJson));
            assert.equal(report.verdict, "partial");
            assert.equal(report.execution.plannedRuns, 2);
            assert.equal(report.runs.length, warmupMs ? 0 : 1);
            assert.equal(report.execution.missingRuns.length, warmupMs ? 2 : 1);
            assert.equal(report.execution.unfinishedFiles.length, warmupMs ? 3 : 0);
            const { analysis, traceBytes } = await analyzeStage(run.rawDirectory);
            const manifest = JSON.parse(await readFile(join(run.rawDirectory, "raw.lock.json")));
            const recorded = [...manifest.files, ...manifest.partialFiles].filter((f) => f.path.endsWith(".ndjson"));
            assert.equal(analysis.rawManifestSha256, report.rawManifestSha256);
            assert.equal(
                traceBytes,
                recorded.reduce((n, f) => n + f.bytes, 0),
            );
            assert(traceBytes > 0);
            assert.equal(report.performanceAccepted, false);
        },
    );

test(
    "Go failure wrapper retains root error and unfinished identity without counting its nested measurement",
    { skip: !process.env.HGBENCH_GO_BINARY, timeout: 30000 },
    async (t) => {
        const f = await fixture(t),
            root = join(f.directory, "state"),
            out = join(f.directory, "writer-failure");
        Object.assign(f.profile, {
            maxTraceBytes: 4096,
            durationMs: 500,
            repeats: 2,
            loads: [{ id: "closed-one", model: "closed", concurrency: 1 }],
        });
        await writeFile(f.file, JSON.stringify(f.profile));
        const go = join(f.directory, "go.json");
        await registerHttpGo(f.file, process.env.HGBENCH_GO_BINARY, go, {
            gomaxprocs: 2,
            cpuQuotaCores: 2,
            maxRssBytes: 1073741824,
        });
        const run = await runHttpProfile(go, { out, root });
        let task = await waitTask(root, run.taskId, 1000);
        while (!task.terminal) task = await waitTask(root, run.taskId, 1000);
        assert.equal(task.state, "failed");
        const raw = JSON.parse(await readFile(join(run.rawDirectory, "runs/r0001.json")));
        assert.equal(raw.kind, "http-go-run-failure");
        assert.match(raw.error, /trace persistence: trace byte budget exhausted/);
        assert.equal(raw.result.phases[0].name, "measurement");
        const lock = JSON.parse(await readFile(join(run.rawDirectory, "raw.lock.json")));
        assert.deepEqual(lock.runs, []);
        assert.match(lock.execution.reason, /trace persistence: trace byte budget exhausted/);
        assert.doesNotMatch(lock.execution.reason, /TypeError/);
        assert.deepEqual(lock.execution.unfinished, {
            id: "r0001",
            caseId: "one",
            loadId: "closed-one",
            repeat: 0,
            result: "runs/r0001.json",
        });
        assert.equal(lock.partialFiles.length, 3);
        const report = JSON.parse(await readFile(run.reportJson));
        assert.equal(report.verdict, "partial");
        assert.equal(report.runs.length, 0);
        assert.equal(report.execution.plannedRuns, 2);
        assert.equal(report.execution.missingRuns.length, 2);
        assert.equal(report.performanceAccepted, false);
    },
);
