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
import { createHash } from "node:crypto";
import { inspectHttpInputWithDigest } from "../dist/http.js";
import assert from "node:assert/strict";
import { mkdtemp, mkdir, writeFile, readFile, stat, appendFile, rm, cp } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import http from "node:http";
import { execFile, spawn } from "node:child_process";
import { once } from "node:events";
import { createInterface } from "node:readline";
import { promisify } from "node:util";
import { setTimeout as delay } from "node:timers/promises";
import { controllerPath } from "../dist/native-controller.js";
import { hash } from "../dist/io.js";
import { runNativeSchedule, withThroughputProgress } from "../dist/native-schedule.js";
import { cancelTask, followTask } from "../dist/tasks.js";
import { controllerJson } from "../dist/native-task-plan.js";
import { runHttpThroughput } from "../dist/http-throughput.js";
import { throughputPlanFact } from "../dist/throughput-plan-source.js";
import { generateHttpProfile } from "../dist/http-suite.js";
import { registerHttpGo } from "../dist/http-go.js";
import {
    throughputPresets,
    throughputSettingsSchema,
    selectThroughputPoints,
    httpPointHealth,
} from "../dist/throughput.js";
import { inspect, expectedData } from "../benchmarks/http-serving-v0.1/reference.mjs";
import { reportThroughput } from "../components/http/throughput-report.mjs";

test("shared selector preserves bounds and distinguishes plateau from a growing curve or invalid points", () => {
    const s = throughputPresets.standard;
    assert.throws(() => throughputSettingsSchema.parse({ ...s, concurrency: [4, 1] }));
    assert.deepEqual(selectThroughputPoints([], s).confirmation, []);
    assert.equal(
        selectThroughputPoints(
            [
                { concurrency: 1, goodput: 10, eligible: true },
                { concurrency: 2, goodput: 20, eligible: true },
            ],
            s,
        ).plateauObserved,
        false,
    );
    const r = selectThroughputPoints(
        [
            { concurrency: 1, goodput: 10, eligible: true },
            { concurrency: 2, goodput: 100, eligible: true },
            { concurrency: 4, goodput: 103, eligible: true },
            { concurrency: 8, goodput: 1000, eligible: false },
        ],
        s,
    );
    assert.equal(r.candidate, 4);
    assert.deepEqual(r.confirmation, [4, 2]);
    assert.equal(r.plateauObserved, true);
    assert.equal(
        httpPointHealth({ correct: 9, failed: 0, dropped: 0, issues: ["measurement:request-budget-exhausted"] })
            .eligible,
        false,
    );
    assert.equal(
        httpPointHealth({ correct: 9, failed: 0, dropped: 0, issues: ["measurement:go-resource-isolation-unverified"] })
            .unknown.length,
        1,
    );
});

test("attempt admission preserves the first failure and publishes no rejected stage", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-admit-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const signal = new AbortController();
    const start = {
        profile: { cases: [] },
        inputSha256: "1".repeat(64),
        preview: {
            cases: ["scalar-add"],
            budgetMs: 60000,
            cleanupReserveMs: 5000,
            settings: { minFreeBytes: Number.MAX_SAFE_INTEGER, maxTotalTraceBytes: 8192 },
            targetInitialization: { maxTraceBytes: 4096 },
        },
    };
    for (const mode of ["expired", "disk", "trace"]) {
        const directory = join(root, mode);
        const preview = {
            ...start.preview,
            targetInitialization: { maxTraceBytes: mode === "disk" ? 4096 : 16384 },
        };
        const startedAtMs = Date.now() - (mode === "expired" ? 57000 : 0);
        await withThroughputProgress(
            { ...start, directory, preview, startedAtMs },
            async (update, prepare, { budget }) => {
                const before = await readFile(join(directory, "state.json"));
                const code = mode === "expired" ? "THROUGHPUT_DEADLINE" : "THROUGHPUT_DISK";
                await assert.rejects(prepare({ stage: "exploration" }), { code });
                await assert.rejects(update("init-budget"), {
                    code:
                        mode === "expired"
                            ? "THROUGHPUT_CANCELLED"
                            : mode === "disk"
                              ? "THROUGHPUT_DISK"
                              : "THROUGHPUT_TRACE_BUDGET",
                });
                if (mode === "expired") {
                    await assert.rejects(update("provider-start"), { message: "Stopped before provider startup" });
                    await assert.rejects(budget("init-submit"), {
                        message: "Stopped during initialization preparation",
                    });
                }
                if (mode === "trace") {
                    signal.abort();
                    await assert.rejects(prepare({ stage: "exploration" }), { code: "THROUGHPUT_CANCELLED" });
                    await assert.rejects(update("init-budget"), { message: "Stopped before target initialization" });
                }
                assert.deepEqual(await readFile(join(directory, "state.json")), before);
                await update("finished", { elapsedMs: 1, failure: { code, message: "test" } });
            },
            signal.signal,
        );
    }
});

test("one attempt claims the original validated profile and seals the exact published plan bytes", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-attempt-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const file = join(root, "source.json");
    await generateHttpProfile("examples/http-suite-functional.json", file, false);
    const sha = (bytes) => createHash("sha256").update(bytes).digest("hex");
    const original = await readFile(file);
    const { profile, inputSha256 } = await inspectHttpInputWithDigest(file);
    await writeFile(file, JSON.stringify({ ...profile, name: "replacement" }));
    assert.equal(inputSha256, sha(original));
    assert.notEqual(inputSha256, sha(await readFile(file)));
    const directory = join(root, "nested/attempt");
    const preview = { cases: ["scalar-add"], scope: "line separator \u2028, literal \\u2028, <&>" };
    const open = () => controllerJson(["__throughput-attempt"], { directory, preview, profile, inputSha256 });
    const claims = await Promise.allSettled([open(), open(), open(), open()]);
    const successes = claims.filter((item) => item.status === "fulfilled");
    assert.equal(successes.length, 1);
    assert(
        claims.filter((item) => item.status === "rejected").every((item) => item.reason.code === "THROUGHPUT_EXISTS"),
    );
    const state = successes[0].value.state;
    const wire = await readFile(join(directory, "plan.json"));
    assert.equal(wire.toString(), JSON.stringify({ ...preview, profile }, null, 2) + "\n");
    assert.equal(state.planSha256, sha(wire));
    assert.equal(state.inputSha256, inputSha256);
    assert.deepEqual(state.incomplete, [{ caseId: "scalar-add", stage: "exploration-and-confirmation" }]);
    assert.equal(await readFile(join(directory, "state.json"), "utf8"), JSON.stringify(state) + "\n");
});

test("throughput binds the full HTTP question set and preserves profile-relative evidence and source bytes", async (t) => {
    const dir = await mkdtemp(join(tmpdir(), "hgbench-th-input-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = join(dir, "subset.json");
    const settings = join(dir, "settings.json");
    await writeFile(
        settings,
        JSON.stringify({
            ...JSON.parse(await readFile("examples/http-suite-functional.json")),
            caseIds: ["scalar-add"],
        }),
    );
    const { profile } = await generateHttpProfile(settings, file, false);
    profile.target.evidenceFiles = ["relative", "./relative", "/other"];
    const raw = JSON.stringify(profile, null, 2) + "\n";
    await writeFile(file, raw);
    const plan = (track) =>
        runNativeSchedule(
            "__throughput-plan",
            {
                workload: {
                    file,
                    track,
                    root: dir,
                    options: { preset: "standard", budgetMode: "total", dryRun: true },
                },
            },
            throughputPlanFact,
        );
    const { input: bound } = await plan("http");
    assert.equal(bound.inputSha256, createHash("sha256").update(raw).digest("hex"));
    assert.deepEqual(bound.base.target.evidenceFiles, [join(dir, "relative"), join(dir, "relative"), "/other"]);
    assert.ok(bound.httpSuite.cases.length > bound.base.cases.length);
    assert.equal(bound.httpSuite.cases.length, 11);
    await assert.rejects(plan("graph"), { code: "GRAPH_SUITE" });
});

test("a disconnected attempt retains its last acknowledged child and rejects a second owner", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-active-attempt-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const directory = join(root, "attempt");
    const start = { directory, preview: { cases: ["a"] }, profile: {}, inputSha256: "1".repeat(64) };
    const stateFile = join(directory, "state.json");
    await assert.rejects(
        withThroughputProgress(start, async (update) => {
            await update("stage-planned", { entry: { label: "explore-a", status: "preparing" } });
            await update("stage-started", { label: "explore-a", taskId: "child-a", rawDirectory: "raw-a" });
            const before = await readFile(stateFile);
            await assert.rejects(update("stage-exited", { label: "wrong-child", status: "completed" }), /active stage/);
            assert.deepEqual(await readFile(stateFile), before);
            throw new Error("adapter disconnected");
        }),
        /adapter disconnected/,
    );
    const bytes = await readFile(stateFile);
    const state = JSON.parse(bytes);
    assert.equal(state.status, "running");
    assert.equal(state.activeTask, "child-a");
    assert.equal(state.stages[0].status, "running");
    await assert.rejects(
        withThroughputProgress(start, () => assert.fail("existing attempt was adopted")),
        { code: "THROUGHPUT_EXISTS" },
    );
    assert.deepEqual(await readFile(stateFile), bytes);
});

test("failed initialization keeps its reservation and a failed cache write preserves the previous destination", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-attempt-failures-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const cacheKey = "a".repeat(64),
        cache = join(root, "cache"),
        destination = join(cache, cacheKey + ".json");
    await mkdir(destination, { recursive: true });
    await writeFile(join(destination, "existing"), "untouched");
    const directory = join(root, "attempt");
    const state = await withThroughputProgress(
        { directory, preview: { cases: ["a", "b"], cache, cacheKey }, profile: {}, inputSha256: cacheKey },
        async (update) => {
            await update("cache-miss", { reason: "expired" });
            await assert.rejects(
                update("calibrated", { record: { status: "limited" } }),
                (error) =>
                    error.syscall === "rename" &&
                    error.dest === destination &&
                    ["EISDIR", "ENOTEMPTY", "EEXIST", "EACCES", "EPERM"].includes(error.code),
            );
            assert.equal(
                await update("init-preparing", { traceBytes: 1024, profileSha256: cacheKey, rawDirectory: "init" }),
                1024,
            );
            await update("init-started", { taskId: "child-a" });
            await update("init-finished", { reason: "interrupted", childReleased: false, elapsedMs: 32 });
            assert.equal(JSON.parse(await readFile(join(directory, "state.json"))).activeTask, "child-a");
            await assert.rejects(
                update("init-finished", { verified: { traceBytes: 8 }, childReleased: true, elapsedMs: 33 }),
                /reservation/,
            );
            await update("finished", {
                failure: { code: "THROUGHPUT_CANCELLED", message: "cancelled" },
                elapsedMs: 90,
            });
            await update("report-failed", { reason: "report interrupted" });
        },
    );
    assert.equal(state.usedTraceBytes, 1024);
    assert.equal(state.activeTask, null);
    assert.deepEqual(state.calibration, { status: "limited" });
    assert.equal(state.initialization.status, "failed");
    assert.equal(state.cacheMissReason, "expired");
    assert.equal(state.reportFailure, "report interrupted");
    assert.equal(state.status, "partial");
    assert.equal(state.incomplete.length, 2);
    assert.equal(await readFile(join(directory, "state.json"), "utf8"), JSON.stringify(state) + "\n");
    assert.equal(await readFile(join(destination, "existing"), "utf8"), "untouched");
});

test("calibration cache replays both ordered sources and rejects changed identity, rows, graph or provider bytes", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-calibration-reuse-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    await mkdir(join(root, "provider"));
    const provider = join(root, "provider/samples.ndjson");
    const samples = '{"index":1}\n';
    await writeFile(provider, samples);
    await writeFile(join(root, "provider/summary.json"), "{}");
    const runs = [
        { correct: 1, failed: 0, dropped: 0, issues: [], decodedBodyBytes: { max: 128 }, statusCounts: { 200: 1 } },
    ];
    const graph = { bundleSha256: "graph" },
        identity = { hostname: "host", metadata: { é: "<&>" } };
    const representatives = [
        { caseId: "point", rate: 1000 },
        { caseId: "neighbors", rate: 40 },
    ];
    const records = representatives.map((r) => ({
        ...r,
        rawDirectory: r.caseId,
        rowsSha256: hash(runs),
        passed: true,
        maxDecodedBytes: 128,
    }));
    const cached = {
        key: "key",
        status: "limited",
        identity,
        records,
        providerRoot: root,
        providerSummarySha256: hash("{}"),
        providerSamplesSha256: hash(samples),
        reused: false,
    };
    const file = join(root, "cache.json"),
        calls = [];
    const check = async (entry, overrides = {}) => {
        calls.length = 0;
        await writeFile(file, JSON.stringify(entry).replace('"rate":1000,', '"rate":1e3,'));
        return runNativeSchedule(
            "__calibration-cache",
            { file, key: "key", graph, identity, representatives },
            async (step) => {
                if (step.action === "digest") return hash(step.value);
                assert.equal(step.action, "analyze");
                calls.push(step.directory);
                const r = representatives.find((c) => c.caseId === step.directory);
                return {
                    caseIds: [r.caseId],
                    rate: r.rate,
                    warmupMs: 10000,
                    durationMs: 30000,
                    graph,
                    runs,
                    ...overrides,
                };
            },
        );
    };
    assert.deepEqual(await check(cached), { ...cached, reused: true });
    assert.deepEqual(calls, ["point", "neighbors"]);
    await assert.rejects(check(cached, { traversalSource: "__g_other-graph" }), /cache traversal source differs/);
    await assert.rejects(check({ ...cached, identity: {} }), /cache identity\/status/);
    assert.deepEqual(calls, []);
    await assert.rejects(check({ ...cached, records: [...records].reverse() }), /cache coverage changed/);
    assert.deepEqual(calls, []);
    for (const fields of [{ warmupMs: 9999 }, { runs: [] }, { graph: {} }, { runs: [{ ...runs[0], correct: 0 }] }]) {
        await assert.rejects(check(cached, fields), /cache raw verification/);
        assert.deepEqual(calls, ["point"]);
    }
    for (const fields of [{ passed: false }, { maxDecodedBytes: "128" }, { rowsSha256: "different" }]) {
        await assert.rejects(
            check({ ...cached, records: [{ ...records[0], ...fields }, records[1]] }),
            /cache raw verification/,
        );
    }
    await appendFile(provider, "\n");
    await assert.rejects(check(cached), /cache provider evidence changed/);
    assert.deepEqual(calls, ["point", "neighbors"]);
});

test("a new calibration record uses exact provider text, scoped CPU samples and verified row health", async (t) => {
    const providerRoot = await mkdtemp(join(tmpdir(), "hgbench-calibration-record-"));
    t.after(() => rm(providerRoot, { recursive: true, force: true }));
    const folder = join(providerRoot, "provider");
    await mkdir(folder);
    const summary = JSON.stringify({ status: "completed", errors: { request: 0 }, note: "scope <&>" }, null, 2) + "\n";
    await writeFile(join(folder, "summary.json"), summary);
    const row = {
        correct: 4,
        failed: 0,
        dropped: 0,
        issues: ["measurement:go-resource-isolation-unverified"],
        decodedBodyBytes: { max: 10 },
    };
    const probes = [
        { caseId: "a", rate: 1000, rawDirectory: "first", runs: [row] },
        { caseId: "b", rate: 40, rawDirectory: "second", runs: [row] },
    ];
    const sample = (index, elapsedMs, averageCpuCores, eventLoopUtilization) => ({
        index,
        elapsedMs,
        averageCpuCores,
        eventLoopUtilization,
    });
    const finish = async (last, selected = probes) => {
        const text =
            [sample(0, 1000, 1, 1), sample(1, 499, 1, 1), last].map((s) => JSON.stringify(s)).join("\n") + "\n";
        await writeFile(join(folder, "samples.ndjson"), text);
        const result = await runNativeSchedule(
            "__calibration-record",
            { key: "calibration-key", identity: {}, graph: true, providerRoot, probes: selected },
            async (step) => {
                assert.equal(step.action, "digest");
                return hash(step.value);
            },
        );
        assert.equal(result.providerSummarySha256, hash(summary));
        assert.equal(result.providerSamplesSha256, hash(text));
        assert.deepEqual(result.providerSummary, JSON.parse(summary));
        assert.equal(result.reused, false);
        assert.equal(result.performanceAccepted, false);
        return result;
    };
    const healthy = sample(2, 500, 0.79, 0.79);
    const passed = await finish(healthy);
    assert.equal(passed.status, "passed");
    assert.deepEqual(
        passed.records,
        probes.map(({ runs, ...p }) => ({ ...p, rowsSha256: hash(runs), passed: true, maxDecodedBytes: 10 })),
    );
    const owner = join(providerRoot, "attempt"),
        cache = join(providerRoot, "cache"),
        cacheKey = hash("fixture-key"),
        graph = { bundleSha256: "graph" };
    const representatives = probes.map(({ caseId, rate }) => ({ caseId, rate }));
    await mkdir(cache);
    const start = {
        directory: owner,
        profile: { graph },
        inputSha256: "a".repeat(64),
        calibration: { identity: {}, representatives },
        preview: { cases: ["a", "b"], cache, cacheKey, budgetMs: 30000, cleanupReserveMs: 5000 },
        startedAtMs: Date.now(),
    };
    const stored = await withThroughputProgress(start, async (update, _prepare, control) => {
        await mkdir(join(owner, "calibration-provider"));
        await cp(folder, join(owner, "calibration-provider/provider"), { recursive: true });
        await assert.rejects(
            control.calibration("finish-calibration", () => assert.fail("unexpected source call")),
            /representative count/,
        );
        for (const probe of probes) {
            const label = "cal-" + probe.caseId;
            await update("stage-planned", {
                entry: { label, stage: "calibration", caseIds: [probe.caseId], loads: [{ ratePerSecond: probe.rate }] },
            });
            await update("stage-started", { label, taskId: label, rawDirectory: probe.rawDirectory });
            await update("stage-exited", { label, status: "completed" });
            await update("stage-analyzed", { label, traceBytes: 10, rows: probe.runs, verdict: "descriptive-only" });
        }
        await control.calibration("finish-calibration", () => assert.fail("unexpected source call"));
        await update("finished", { elapsedMs: 1 });
    });
    assert.deepEqual(stored.calibration, {
        ...passed,
        key: cacheKey,
        providerRoot: join(owner, "calibration-provider"),
    });
    assert.equal(await readFile(join(cache, cacheKey + ".json"), "utf8"), JSON.stringify(stored.calibration) + "\n");
    const observed = [];
    const reused = await withThroughputProgress(
        { ...start, directory: owner + "-reuse", taskRoot: owner },
        async (update, _prepare, control) => {
            await control.runCalibration(
                [],
                (step, timeout) => {
                    assert.equal(step.action, "analyze");
                    assert(timeout > 0 && timeout <= 25000);
                    observed.push(step.directory);
                    const p = probes.find((p) => p.rawDirectory === step.directory);
                    return {
                        caseIds: [p.caseId],
                        rate: p.rate,
                        warmupMs: 10000,
                        durationMs: 30000,
                        graph,
                        runs: p.runs,
                    };
                },
                () => assert.fail("cache hit dispatched a new calibration"),
            );
            await update("finished", { elapsedMs: 1 });
        },
    );
    assert.deepEqual(observed, ["first", "second"]);
    assert.deepEqual(reused.calibration, { ...stored.calibration, reused: true });
    for (const [suffix, thrown, reason] of [
        ["stale", new TypeError("archived evidence changed"), "TypeError: archived evidence changed"],
        ["missing-files", Object.assign(new Error("missing raw"), { code: "ENOENT" }), undefined],
        ["refresh", undefined, "Error: explicit-refresh-requested"],
    ]) {
        const refreshed = await withThroughputProgress(
            {
                ...start,
                directory: owner + "-" + suffix,
                preview: { ...start.preview, refreshCalibration: suffix === "refresh" },
            },
            async (update, _prepare, control) => {
                const hit = await control.calibration("check-calibration", () => {
                    assert(thrown);
                    throw thrown;
                });
                assert.equal(hit, false);
                await update("finished", { elapsedMs: 1 });
            },
        );
        assert.equal(refreshed.cacheMissReason, reason);
    }
    for (const limited of [sample(2, 500, 0.8, 0.1), sample(2, 500, 0.1, 0.8)]) {
        const rec = await finish(limited);
        assert.equal(rec.providerHealthy, false);
        assert.equal(rec.status, "limited");
    }
    const rejected = await finish(healthy, [probes[0], { ...probes[1], runs: [{ ...row, failed: 1 }] }]);
    assert.equal(rejected.providerHealthy, true);
    assert.equal(rejected.records[1].passed, false);
    assert.equal(rejected.status, "limited");
    await writeFile(join(folder, "summary.json"), "{");
    await rm(join(folder, "samples.ndjson"));
    await assert.rejects(
        runNativeSchedule("__calibration-record", { key: "key", identity: {}, providerRoot, probes }, async (step) => {
            assert.equal(step.action, "parse-summary");
            JSON.parse(Buffer.from(step.bytes, "base64").toString());
            return {};
        }),
        SyntaxError,
    );
});

test("native graph plans bind pool order, resolve response-size ties and reject invalid budgets before driver inspection", async () => {
    const ids = ["point", "neighbors", "common", "shortest", "gremlin-neighbors"];
    const requests = ids.map((id) => ({ id, requestPool: [{ id }] }));
    const req = {
        track: "graph",
        preset: "quick",
        budgetMode: "total",
        graph: { dataset: { scaleFactor: 10 } },
        caseIds: ids,
        cases: requests,
        settings: { ...throughputPresets.quick, maxTraceBytes: 8192 },
        suite: { suiteId: "suite", version: "1", bundleSha256: "suite-sha" },
        initializationPolicy: { policy: "graph-cases-once-v1", budgetMs: 180000, maxTraceBytes: 1048576 },
        encoding: "gzip",
        cache: "cache",
        requestTimeoutMs: 10000,
        drainMs: 1000,
    };
    let collected = 0;
    const compile = (overrides = {}) =>
        runNativeSchedule("__throughput-plan", { ...req, ...overrides }, async (step) => {
            if (step.action === "digest") return hash(step.value);
            if (step.action === "response-sizes")
                return { neighbors: 100, common: 120, shortest: 120, "gremlin-neighbors": 1 };
            assert.equal(step.action, "driver");
            collected++;
            return {
                runtime: {
                    node: process.version,
                    hostname: "test",
                    platform: process.platform,
                    arch: process.arch,
                    release: "test",
                    cpus: [],
                    totalmem: 0,
                },
                nodeBinary: process.execPath,
            };
        });
    await assert.rejects(compile({ budgetMs: 999 }), { code: "THROUGHPUT_BUDGET" });
    assert.equal(collected, 0);
    const result = await compile();
    assert.deepEqual(result.preview.cases, ids);
    assert.deepEqual(result.representatives, [
        { caseId: "point", rate: 1000 },
        { caseId: "common", rate: 40 },
    ]);
    assert.equal(result.preview.targetInitialization.maxTraceBytes, 8192);
    assert.match(result.preview.scope, /SF10/);
    assert.equal(result.identity.pools, hash(requests));
    assert.deepEqual(
        result.preview.parameterPools,
        requests.map((c) => ({ caseId: c.id, size: 1, sha256: hash(c.requestPool) })),
    );
    const calibration = await compile({ calibrationOnly: true });
    assert.equal(calibration.preview.targetInitialization, undefined);
    assert.equal(calibration.preview.fixedWindowMs, 80000);
});

test("the Go attempt submits a real measurement and hands only its evidence to the adapter", async (t) => {
    if (!["linux", "darwin"].includes(process.platform)) return t.skip("native POSIX task store");
    const root = await mkdtemp(join(tmpdir(), "hgbench-owned-measure-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const selected = (await inspect()).questions.find((q) => q.id === "scalar-add");
    const body = JSON.stringify({ status: { code: 200 }, result: { data: expectedData(selected) } });
    let requests = 0;
    const server = http.createServer((req, res) => {
        req.resume();
        req.on("end", () => {
            requests++;
            res.setHeader("content-type", "application/json");
            res.end(body);
        });
    });
    await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
    t.after(
        () =>
            new Promise((resolve) => {
                server.closeAllConnections();
                server.close(resolve);
            }),
    );
    const settings = JSON.parse(await readFile("examples/http-suite-functional.json"));
    const file = join(root, "settings.json"),
        directory = join(root, "attempt");
    await writeFile(
        file,
        JSON.stringify({
            ...settings,
            caseIds: [selected.id],
            endpoint: `http://127.0.0.1:${server.address().port}/gremlin`,
        }),
    );
    const { profile } = await generateHttpProfile(file, join(root, "profile.json"), false);
    const result = await withThroughputProgress(
        {
            directory,
            profile,
            suiteSize: 11,
            inputSha256: "a".repeat(64),
            taskRoot: root,
            controllerSubmissions: true,
            startedAtMs: Date.now(),
            preview: {
                cases: [selected.id],
                settings: { ...throughputPresets.quick, minFreeBytes: 0 },
                budgetMs: 120000,
                cleanupReserveMs: 5000,
            },
        },
        async (update, _prepare, control) => {
            const completed = await control.runStage(
                {
                    stage: "exploration",
                    case: profile.cases[0],
                    window: { concurrency: [1], warmupMs: 0, durationMs: 150, repeats: 1 },
                },
                async (step) => {
                    assert.equal(step.action, "read-evidence");
                    const { analyzeStage } = await import("../components/http/analyzer.mjs");
                    const { analysis, traceBytes } = await analyzeStage(step.directory);
                    return {
                        rows: analysis.runs,
                        verdict: analysis.verdict,
                        execution: analysis.execution,
                        traceBytes,
                    };
                },
            );
            assert.equal(completed.partial, false);
            assert(completed.points[0].goodput > 0);
            // Keep the attempt owner alive while checking that its finished
            // detached worker has been reaped between measurement stages.
            const live = JSON.parse(await readFile(join(directory, "state.json")));
            const { pid } = JSON.parse(await readFile(join(root, "tasks", live.stages[0].taskId, "owner.json")));
            const until = Date.now() + 2000;
            while (true) {
                try {
                    process.kill(pid, 0);
                } catch (error) {
                    if (error.code !== "ESRCH") throw error;
                    break;
                }
                if (Date.now() >= until) {
                    const { stdout } = await promisify(execFile)("ps", ["-o", "stat=", "-p", String(pid)]);
                    assert.fail("finished task worker still present while the attempt is open: " + stdout.trim());
                }
                await delay(20);
            }
            await update("case-finished", { caseId: selected.id, confirmed: true });
            await update("finished", { elapsedMs: 5 });
        },
    );
    assert.equal(result.status, "completed");
    assert(requests > 0);
    const [stage] = result.stages,
        receipt = JSON.parse(await readFile(join(directory, stage.label, "run.json")));
    assert.equal(receipt.taskId, stage.taskId);
    assert.equal(receipt.submissionAcknowledged, true);
    const frozen = JSON.parse(await readFile(receipt.taskPlan));
    assert.equal(frozen.digest, receipt.planDigest);
    assert(frozen.plan.timeoutMs <= 115000 && frozen.plan.timeoutMs > 0);
    assert.equal(result.activeTask, null);
    await assert.rejects(stat(join(root, "tasks", stage.taskId, "cancel.json")), { code: "ENOENT" });
});

test(
    "loss of the native attempt stops its already dispatched task",
    { skip: !["linux", "darwin"].includes(process.platform), timeout: 30000 },
    async (t) => {
        const root = await mkdtemp(join(tmpdir(), "hgbench-lost-owner-")),
            dir = join(root, "attempt");
        t.after(() => rm(root, { recursive: true, force: true }));
        const server = http.createServer((req) => req.resume());
        await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
        t.after(
            () =>
                new Promise((resolve) => {
                    server.closeAllConnections();
                    server.close(resolve);
                }),
        );
        const settings = JSON.parse(await readFile("examples/http-suite-functional.json"));
        const file = join(root, "source.json");
        await writeFile(
            file,
            JSON.stringify({
                ...settings,
                caseIds: ["scalar-add"],
                endpoint: `http://127.0.0.1:${server.address().port}/gremlin`,
                requestTimeoutMs: 20000,
            }),
        );
        const { profile } = await generateHttpProfile(file, join(root, "profile.json"), false);
        const owner = spawn(controllerPath, ["__throughput-progress"], {
            stdio: ["pipe", "pipe", "inherit"],
            env: { ...process.env, HGBENCH_NODE: process.execPath, HGBENCH_LAUNCHER_NODE_VERSION: process.version },
        });
        const closed = once(owner, "close");
        const frames = createInterface({ input: owner.stdout })[Symbol.asyncIterator]();
        const send = (data) => owner.stdin.write(JSON.stringify(data) + "\n");
        const stateAt = async (file) => JSON.parse(await readFile(file));
        let taskId;
        try {
            send({
                directory: dir,
                taskRoot: root,
                controllerSubmissions: true,
                profile,
                suiteSize: 11,
                startedAtMs: Date.now(),
                inputSha256: "a".repeat(64),
                preview: {
                    cases: ["scalar-add"],
                    settings: { ...throughputPresets.quick, minFreeBytes: 0 },
                    budgetMs: 120000,
                    cleanupReserveMs: 5000,
                },
            });
            assert.equal(JSON.parse((await frames.next()).value).usedTraceBytes, 0);
            const request = once(server, "request", { signal: AbortSignal.timeout(10000) });
            send({
                action: "run-stage",
                prepare: {
                    case: profile.cases[0],
                    stage: "exploration",
                    window: { concurrency: [1], warmupMs: 0, durationMs: 1000, repeats: 1 },
                },
            });
            await request;
            const receiptDeadline = Date.now() + 3000;
            do {
                taskId = (await stateAt(join(dir, "state.json"))).activeTask;
                if (taskId) break;
                await delay(20);
            } while (Date.now() < receiptDeadline);
            assert.match(taskId, /^task-/);
            assert.equal(owner.kill("SIGKILL"), true);
            await closed;
            const file = join(root, "tasks", taskId, "state.json");
            let state = await stateAt(file);
            const until = Date.now() + 5000;
            while (state.phase !== "finished" && Date.now() < until) {
                await delay(30);
                state = await stateAt(file);
            }
            assert.equal(state.state, "cancelled", "task should cancel after its foreground attempt exits");
            assert.equal((await stateAt(join(dir, "state.json"))).activeTask, taskId);
        } finally {
            owner.stdin.destroy();
            if (owner.exitCode === null && owner.signalCode === null) owner.kill("SIGKILL");
            await closed;
            if (taskId) {
                await cancelTask(root, taskId);
                await followTask(root, taskId);
            }
        }
    },
);

test("the stage owner checkpoints child exit before evidence and never dispatches again after a reader failure", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-stage-owner-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const { profile } = await generateHttpProfile("examples/http-suite-functional.json", join(root, "base.json"), true);
    const selected = profile.cases[0];
    const spec = {
        stage: "exploration",
        case: selected,
        window: { concurrency: [1], warmupMs: 0, durationMs: 250, repeats: 1 },
    };
    for (const result of ["completed", "partial", "reader failure"]) {
        const directory = join(root, result),
            id = "task-0123456789abcdef",
            raw = join(directory, "evidence");
        const state = () => readFile(join(directory, "state.json"), "utf8").then(JSON.parse);
        const error = new Error("reader rejected this inventory");
        const actions = [];
        const receipt = await withThroughputProgress(
            {
                directory,
                profile,
                suiteSize: profile.cases.length,
                inputSha256: "a".repeat(64),
                taskRoot: root,
                startedAtMs: Date.now(),
                preview: {
                    cases: [selected.id],
                    settings: { ...throughputPresets.quick, minFreeBytes: 0 },
                    budgetMs: 30000,
                    cleanupReserveMs: 5000,
                },
            },
            async (update, _prepare, control) => {
                const stage = control.runStage(spec, async (step) => {
                    actions.push(step.action);
                    const persisted = await state();
                    if (step.action === "submit") {
                        assert.equal(persisted.stages[0].status, "preparing");
                        assert.equal(JSON.parse(await readFile(step.file)).cases[0].id, selected.id);
                        return { taskId: id, rawDirectory: raw };
                    }
                    if (step.action === "follow") {
                        assert.equal(persisted.activeTask, id);
                        return { status: result === "partial" ? "cancelled" : "completed" };
                    }
                    assert.equal(step.action, "read-evidence");
                    assert.equal(step.directory, raw);
                    assert.equal(persisted.activeTask, null);
                    assert.equal(persisted.stages[0].status, result === "partial" ? "cancelled" : "completed");
                    if (result === "reader failure") throw error;
                    return {
                        rows: [
                            { correct: 3, concurrency: 4, correctCompletedInWindowPerSecond: 2.5, issues: [] },
                            {
                                correct: 0,
                                concurrency: 8,
                                correctCompletedInWindowPerSecond: 0,
                                issues: ["request-budget-exhausted"],
                            },
                        ],
                        traceBytes: 173,
                        verdict: "descriptive-only",
                        execution: { complete: true },
                    };
                });
                if (result === "reader failure") await assert.rejects(stage, (e) => e === error);
                else {
                    const r = await stage;
                    assert.equal(r.partial, result === "partial");
                    assert.deepEqual(r.runs, []);
                    assert.deepEqual(
                        r.points,
                        result === "partial"
                            ? []
                            : [
                                  { concurrency: 4, goodput: 2.5, eligible: true },
                                  { concurrency: 8, goodput: 0, eligible: false },
                              ],
                    );
                }
                await update("finished", {
                    elapsedMs: 10,
                    failure: result === "completed" ? undefined : { code: "PARTIAL", message: result },
                });
            },
        );
        assert.deepEqual(actions, ["submit", "follow", "read-evidence"]);
        assert.equal(receipt.stages.length, 1);
        assert.equal(receipt.stages[0].traceBytes, result === "reader failure" ? undefined : 173);
        assert.equal(receipt.usedTraceBytes, result === "reader failure" ? 0 : 173);
    }
});

test("the attempt publishes its terminal state before reporting and preserves both failure causes", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-finish-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    for (const mode of ["completed", "report failure", "expired"]) {
        const directory = join(root, mode),
            expectedFailure =
                mode === "completed"
                    ? undefined
                    : { code: "THROUGHPUT_CHILD_PARTIAL", message: "original child failure" };
        let reports = 0;
        const state = await withThroughputProgress(
            {
                directory,
                profile: {},
                inputSha256: "a".repeat(64),
                preview: { cases: ["a"], calibrationOnly: true, budgetMs: 30000, cleanupReserveMs: 5000 },
                startedAtMs: Date.now() - (mode === "expired" ? 60000 : 0),
            },
            async (_update, _prepare, control) => {
                await control.finish(expectedFailure, 302.5, async (input, output, timeout) => {
                    reports++;
                    assert.equal(input, directory);
                    assert.equal(output, join(directory, "report"));
                    assert(timeout > 0 && timeout <= 30000);
                    const durable = JSON.parse(await readFile(join(input, "state.json")));
                    assert.equal(durable.status, expectedFailure ? "partial" : "completed");
                    assert.deepEqual(durable.failure, expectedFailure ?? null);
                    if (mode === "report failure") throw new TypeError("unreadable measurement");
                });
                await assert.rejects(
                    control.finish(expectedFailure, 303, () => assert.fail("duplicate report")),
                    /already finalized/,
                );
            },
        );
        assert.equal(reports, mode === "expired" ? 0 : 1);
        assert.equal(
            state.reportFailure,
            mode === "completed"
                ? undefined
                : mode === "expired"
                  ? "Error: Whole-run deadline reached"
                  : "TypeError: unreadable measurement",
        );
        const { reportHtml, reportJson, ...durable } = state;
        assert.equal(reportHtml, join(directory, "report/report.html"));
        assert.equal(reportJson, join(directory, "report/report.json"));
        assert.deepEqual(durable, JSON.parse(await readFile(join(directory, "state.json"))));
        assert.deepEqual(durable.failure, expectedFailure ?? null);
        assert.equal(durable.elapsedMs, 302.5);
    }
});

test("a failed calibration probe stops the provider and preserves the last reusable record", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-probe-failure-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const { profile } = await generateHttpProfile("examples/http-suite-functional.json", join(root, "base.json"), true);
    const representatives = [
        { caseId: "scalar-add", rate: 1000 },
        { caseId: "rows-4096", rate: 40 },
    ];
    const cache = join(root, "cache"),
        cacheKey = hash("preserve-record");
    await mkdir(cache);
    await writeFile(join(cache, cacheKey + ".json"), "previous record");
    for (const failure of ["partial first", "reader rejects second"]) {
        const directory = join(root, failure),
            probed = [];
        const error = new Error("raw inventory could not be verified");
        await withThroughputProgress(
            {
                directory,
                profile,
                taskRoot: root,
                suiteSize: 11,
                inputSha256: "a".repeat(64),
                startedAtMs: Date.now(),
                calibration: { identity: {}, representatives },
                preview: {
                    track: "http",
                    cases: [profile.cases[0].id],
                    calibrationOnly: true,
                    refreshCalibration: true,
                    cache,
                    cacheKey,
                    settings: { ...throughputPresets.quick, minFreeBytes: 0 },
                    budgetMs: 60000,
                    cleanupReserveMs: 5000,
                },
            },
            async (update, _prepare, control) => {
                const result = control.runCalibration(
                    profile.cases,
                    () => assert.fail("refresh should bypass cache reads"),
                    async (step) => {
                        if (step.action === "submit") {
                            const p = JSON.parse(await readFile(step.file));
                            probed.push({ caseId: p.cases[0].id, rate: p.loads[0].ratePerSecond });
                            return { taskId: "task-0123456789abcdef", rawDirectory: step.directory };
                        }
                        if (step.action === "follow") return { status: "completed" };
                        assert.equal(step.action, "read-evidence");
                        if (probed.length === 2) throw error;
                        return {
                            rows: [{ correct: 1, failed: 0, issues: [] }],
                            traceBytes: 10,
                            verdict: failure === "partial first" ? "partial" : "descriptive-only",
                        };
                    },
                );
                if (failure === "partial first") assert.equal((await result).partial, true);
                else await assert.rejects(result, (e) => e === error);
                assert.deepEqual(probed, failure === "partial first" ? representatives.slice(0, 1) : representatives);
                const provider = JSON.parse(
                    await readFile(join(directory, "calibration-provider/provider/summary.json")),
                );
                assert.equal(provider.status, "completed");
                const state = JSON.parse(await readFile(join(directory, "state.json")));
                assert.equal(state.calibration, null);
                assert.equal(state.stages.length, probed.length);
                await update("finished", { elapsedMs: 1, failure: { code: "PARTIAL", message: failure } });
            },
        );
        assert.equal(await readFile(join(cache, cacheKey + ".json"), "utf8"), "previous record");
    }
});

test("the Go owner confirms a case only after recording its eligible exploration", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-case-cycle-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const { profile } = await generateHttpProfile("examples/http-suite-functional.json", join(root, "base.json"), true);
    const selected = profile.cases[0];
    for (const [outcome, pending] of [
        ["confirmed", null],
        ["healthy neighbor", null],
        ["failed repeats", "confirmation"],
        ["missing repeats", "confirmation"],
        ["no candidate", "no-eligible-candidate"],
        ["partial exploration", "exploration-and-confirmation"],
        ["partial confirmation", "exploration-and-confirmation"],
        ["aborted", "exploration-and-confirmation"],
    ]) {
        const signal = new AbortController();
        const directory = join(root, outcome);
        const stages = [];
        const preview = {
            cases: [selected.id],
            budgetMs: 30000,
            cleanupReserveMs: 5000,
            settings: { ...throughputPresets.standard, concurrency: [1, 2], minFreeBytes: 0 },
        };
        const result = await withThroughputProgress(
            {
                directory,
                preview,
                profile,
                inputSha256: "a".repeat(64),
                suiteSize: 11,
                taskRoot: root,
                startedAtMs: Date.now(),
            },
            async (update, _prepare, control) => {
                await assert.rejects(
                    control.runStage({ stage: "case", case: profile.cases[1] }, () => assert.fail("unexpected child")),
                    /next planned case/,
                );
                const run = control.runStage({ stage: "case", case: selected }, async (step) => {
                    if (step.action === "submit") {
                        const state = JSON.parse(await readFile(join(directory, "state.json")));
                        const entry = state.stages.at(-1);
                        stages.push(entry.stage);
                        assert.equal(state.selections.length, entry.stage === "confirmation" ? 1 : 0);
                        const p = JSON.parse(await readFile(step.file));
                        assert.equal(
                            p.durationMs,
                            entry.stage === "confirmation"
                                ? preview.settings.confirmDurationMs
                                : preview.settings.exploreDurationMs,
                        );
                        assert.equal(p.repeats, entry.stage === "confirmation" ? preview.settings.confirmRepeats : 1);
                        return { taskId: "task-0123456789abcdef", rawDirectory: step.directory };
                    }
                    if (step.action === "follow") return { status: "completed" };
                    assert.equal(step.action, "read-evidence");
                    if (outcome === "aborted") signal.abort();
                    const confirming = stages.at(-1) === "confirmation";
                    const repeats = confirming ? preview.settings.confirmRepeats : 1;
                    const rows = [1, 2].flatMap((concurrency) =>
                        Array.from({ length: repeats }, (_, i) => ({
                            correct: outcome === "no candidate" ? 0 : 1,
                            failed: Number(
                                confirming &&
                                    i === 0 &&
                                    (outcome === "failed repeats" ||
                                        (outcome === "healthy neighbor" && concurrency === 1)),
                            ),
                            concurrency,
                            repeat: i + 1,
                            correctCompletedInWindowPerSecond: 5,
                            issues: [],
                        })),
                    );
                    if (confirming && outcome === "missing repeats") rows.length = 1;
                    const verdict =
                        outcome === "partial " + stages.at(-1)
                            ? "partial"
                            : rows.some((r) => r.failed)
                              ? "quality-issues"
                              : "descriptive-only";
                    return { rows, traceBytes: 17, verdict };
                });
                if (outcome === "aborted") await assert.rejects(run, { code: "THROUGHPUT_CANCELLED" });
                else assert.equal((await run).partial, outcome.startsWith("partial"));
                await update("finished", { elapsedMs: 1 });
            },
            signal.signal,
        );
        const confirmation = !pending || pending === "confirmation" || outcome === "partial confirmation";
        assert.deepEqual(stages, confirmation ? ["exploration", "confirmation"] : ["exploration"]);
        assert.equal(result.usedTraceBytes, 17 * stages.length);
        assert.equal(result.selections.length, outcome === "partial exploration" ? 0 : 1);
        assert.deepEqual(result.incomplete, pending ? [{ caseId: selected.id, stage: pending }] : [], outcome);
        assert.equal(result.status, pending ? "partial" : "completed", outcome);
    }
});

test("the stage planner applies the remaining trace budget and never replaces a published child profile", async (t) => {
    const directory = await mkdtemp(join(tmpdir(), "hgbench-stage-budget-"));
    t.after(() => rm(directory, { recursive: true, force: true }));
    const generated = await generateHttpProfile(
        "examples/http-suite-functional.json",
        join(directory, "base.json"),
        true,
    );
    const { cases, ...base } = generated.profile;
    const request = {
        directory,
        base,
        case: cases[0],
        suiteSize: cases.length,
        stage: "confirmation",
        window: { concurrency: [2, 1], repeats: 3, warmupMs: 0, durationMs: 250 },
        maxRequestsPerPhase: 200,
        maxTraceBytes: 8192,
        maxTotalTraceBytes: 10000,
        usedTraceBytes: 5000,
    };
    const plan = (overrides = {}) => controllerJson(["__throughput-stage"], { ...request, ...overrides });
    const { entry, candidate } = await plan();
    assert.equal(candidate, undefined);
    const bytes = await readFile(entry.profileFile);
    const profile = JSON.parse(bytes);
    assert.equal(profile.maxTraceBytes, 5000);
    assert.equal(profile.repeats, 3);
    assert.deepEqual(
        profile.loads.map((l) => l.concurrency),
        [2, 1],
    );
    assert.deepEqual(profile.benchmark.caseIds, [cases[0].id]);
    assert.equal(profile.benchmark.coverage, "subset");
    assert.equal((await plan({ usedTraceBytes: 5500 })).file.code, "EEXIST");
    assert.deepEqual(await readFile(entry.profileFile), bytes);
    await assert.rejects(plan({ case: cases[1], usedTraceBytes: 5905 }), { code: "THROUGHPUT_TRACE_BUDGET" });
    await assert.rejects(stat(join(directory, "confirm-" + cases[1].id + ".json")), { code: "ENOENT" });
    const traversalSource = "__g_DEFAULT-hugegraph";
    for (const stage of ["calibration", "exploration", "confirmation"]) {
        const result = await plan({
            stage,
            base: { ...base, benchmark: { ...base.benchmark, traversalSource } },
            case: cases[2],
            maxRequestsPerPhase: 1200,
            rate: 40,
            endpoint: base.endpoint,
        });
        const generatedStage = JSON.parse(await readFile(result.entry.profileFile));
        assert.equal(generatedStage.benchmark.traversalSource, traversalSource);
        assert.deepEqual(generatedStage.cases[0].body, { ...cases[2].body, aliases: { g: traversalSource } });
    }
    const invalid = await plan({ case: cases[1], window: { ...request.window, concurrency: [257] } });
    assert.equal(invalid.candidate.loads[0].concurrency, 257);
    await assert.rejects(stat(invalid.entry.profileFile), { code: "ENOENT" });
    const attempt = join(directory, "live");
    const start = {
        directory: attempt,
        preview: {
            cases: [cases[0].id],
            settings: { maxRequestsPerPhase: 200, maxTraceBytes: 8192, maxTotalTraceBytes: 10000 },
            targetInitialization: { maxTraceBytes: 7000 },
        },
        profile: generated.profile,
        inputSha256: "1".repeat(64),
        suiteSize: cases.length,
    };
    await withThroughputProgress(start, async (update, prepare) => {
        const spec = { case: cases[0], stage: "exploration", window: request.window };
        await update("init-budget");
        const { entry: first, candidate } = await prepare(spec);
        assert.equal(candidate, undefined);
        const statePath = join(attempt, "state.json");
        assert.deepEqual(JSON.parse(await readFile(statePath)).stages, [first]);
        await update("stage-started", { label: first.label, taskId: "first", rawDirectory: "raw" });
        await update("stage-exited", { label: first.label, status: "completed" });
        await update("stage-analyzed", { label: first.label, rows: [], verdict: "descriptive-only", traceBytes: 5000 });
        await assert.rejects(update("init-budget"), { code: "THROUGHPUT_TRACE_BUDGET" });
        await assert.rejects(prepare(spec), { code: "EEXIST" });
        const next = await prepare({ ...spec, stage: "confirmation" });
        assert.deepEqual(await readFile(next.entry.profileFile), bytes);
        assert.equal(JSON.parse(await readFile(statePath)).stages.length, 2);
        await update("finished", {
            elapsedMs: 5,
            failure: { code: "THROUGHPUT_CANCELLED", message: "stopped before dispatch" },
        });
    });
    const fallback = join(directory, "source-input");
    const noncanonical = {
        ...generated.profile,
        target: { ...generated.profile.target, label: "source-" + String.fromCharCode(0xd800) },
    };
    await withThroughputProgress({ ...start, directory: fallback, profile: noncanonical }, async (update, prepare) => {
        const { entry, candidate } = await prepare({ case: cases[0], stage: "confirmation", window: request.window });
        assert.equal(candidate.target.label, noncanonical.target.label);
        assert.deepEqual(JSON.parse(await readFile(join(fallback, "state.json"))).stages, []);
        await assert.rejects(stat(entry.profileFile), { code: "ENOENT" });
        await update("finished", {
            elapsedMs: 5,
            failure: { code: "TEST", message: "source validator rejected candidate" },
        });
    });
});

test(
    "real HTTP standard and quick share reverified light calibration, confirm new windows, preserve partial and reject damaged evidence",
    { timeout: 480000 },
    async (t) => {
        const dir = await mkdtemp(join(tmpdir(), "hgbench-throughput-"));
        let passed = false;
        t.after(() =>
            passed ? rm(dir, { recursive: true, force: true }) : console.error("Kept failed evidence:", dir),
        );
        const suite = await inspect();
        const bodies = new Map(
            suite.questions.map((q) => [
                JSON.stringify(q.body),
                Buffer.from(JSON.stringify({ status: { code: 200 }, result: { data: expectedData(q) } })),
            ]),
        );
        let requests = 0;
        const server = http.createServer((req, res) => {
            const chunks = [];
            req.on("data", (b) => chunks.push(b));
            req.on("end", () => {
                requests++;
                const body = bodies.get(Buffer.concat(chunks).toString());
                setTimeout(() => {
                    if (!body) {
                        res.statusCode = 400;
                        res.end();
                    } else {
                        res.setHeader("content-type", "application/json");
                        res.end(body);
                    }
                }, 5);
            });
        });
        await new Promise((r) => server.listen(0, "127.0.0.1", r));
        t.after(
            () =>
                new Promise((r) => {
                    server.closeAllConnections();
                    server.close(r);
                }),
        );
        const settings = JSON.parse(await readFile("examples/http-suite-functional.json"));
        settings.endpoint = `http://127.0.0.1:${server.address().port}/gremlin`;
        const settingsFile = join(dir, "suite.json"),
            profile = join(dir, "profile.json");
        await writeFile(settingsFile, JSON.stringify(settings));
        await generateHttpProfile(settingsFile, profile, false);
        let input = profile;
        if (process.env.HGBENCH_GO_BINARY) {
            input = join(dir, "go.json");
            await registerHttpGo(profile, process.env.HGBENCH_GO_BINARY, input, {
                gomaxprocs: 2,
                cpuQuotaCores: 2,
                maxRssBytes: 1073741824,
            });
        }
        const override = join(dir, "windows.json");
        await writeFile(
            override,
            JSON.stringify({
                concurrency: [1, 2],
                exploreWarmupMs: 0,
                exploreDurationMs: 100,
                confirmWarmupMs: 0,
                confirmDurationMs: 100,
                confirmRepeats: 2,
            }),
        );
        const root = join(dir, "tasks"),
            cache = process.env.HGBENCH_LIGHT_CACHE ?? join(dir, "cache");
        const opts = {
            out: join(dir, "standard"),
            root,
            cache,
            preset: "standard",
            settings: override,
            budgetMs: 420000,
        };
        const dry = await runHttpThroughput(input, { ...opts, dryRun: true });
        assert.equal(dry.dispatched, false);
        assert.equal(dry.cases.length, 11);
        assert.equal(requests, 0);
        await assert.rejects(stat(opts.out), { code: "ENOENT" });
        if (!process.env.HGBENCH_LIGHT_CACHE) await assert.rejects(stat(cache), { code: "ENOENT" });
        const native = Boolean(process.env.HGBENCH_GO_BINARY);
        const cli = (name, out, budget, ...extra) =>
            promisify(execFile)(
                native ? controllerPath : process.execPath,
                [
                    ...(native ? [] : ["dist/cli.js"]),
                    "--root",
                    root,
                    "http",
                    "throughput",
                    name,
                    input,
                    "--out",
                    out,
                    "--settings",
                    override,
                    "--cache",
                    cache,
                    "--budget-ms",
                    String(budget),
                    ...extra,
                ],
                {
                    maxBuffer: 16 * 1024 ** 2,
                    env: native ? { ...process.env, HGBENCH_NODE: join(dir, "no-node"), PATH: dir } : process.env,
                },
            );
        const standard = JSON.parse((await cli("run", opts.out, opts.budgetMs, "--preset", "standard")).stdout).data;
        assert.equal(standard.status, "completed", JSON.stringify(standard.failure));
        assert(["passed", "limited"].includes(standard.calibration.status));
        assert.equal(standard.calibration.records.length, 2);
        assert.equal(dry.cacheKey, standard.cacheKey);
        if (native) {
            assert.equal(standard.calibration.identity.policy, "light-go-driver-v1");
            assert.equal(standard.calibration.providerSummary.kind, "http-go-calibration-summary");
            assert.equal(standard.calibration.providerSummary.track, "http");
        }
        assert.equal(standard.stages.filter((s) => s.stage === "exploration").length, 11);
        assert.equal(standard.stages.filter((s) => s.stage === "confirmation").length, 11);
        const report = JSON.parse(await readFile(standard.reportJson));
        assert.equal(report.cases.length, 11);
        assert.equal(report.performanceAccepted, false);
        assert(report.cases.every((c) => c.confirmed.length > 0));
        assert.equal(report.version, "0.2.1");
        for (const c of report.cases) {
            assert.equal(
                c.confirmed.find((r) => r.concurrency === c.peakConcurrency).median,
                c.highestObservedConfirmedGoodput,
            );
            assert.equal(
                c.confirmed.find((r) => r.concurrency === c.recommendedConcurrency).median,
                c.recommendedGoodput,
            );
        }
        const html = await readFile(standard.reportHtml, "utf8");
        assert.match(html, /Export SVG/);
        assert.match(html, /2-window confirmation observation/);
        assert.match(html, /峰值并发/);
        assert.match(html, /推荐并发/);
        assert.match(html, /repeats share the same service JVM/);
        assert.doesNotMatch(html, /independently confirmed observation/);
        await assert.rejects(runHttpThroughput(input, opts), (e) => e.code === "THROUGHPUT_EXISTS");
        const quick = await runHttpThroughput(input, {
            ...opts,
            preset: "quick",
            out: join(dir, "quick"),
            budgetMs: 120000,
        });
        assert.equal(quick.status, "completed", JSON.stringify(quick.failure));
        assert.equal(quick.calibration.reused, true);
        assert.equal(quick.cases.length, 3);
        assert.equal(
            quick.stages.some((s) => s.stage === "calibration"),
            false,
        );
        const before = requests;
        const calibration = JSON.parse((await cli("calibrate", join(dir, "only-calibration"), 120000)).stdout).data;
        assert.equal(calibration.status, "completed");
        assert.equal(calibration.calibration.reused, true);
        const limited = await cli("run", join(dir, "deadline"), 1000, "--preset", "standard").then(
            () => {
                throw new Error("Expected a partial run");
            },
            (error) => {
                assert.equal(error.code, 6, error.stdout + error.stderr);
                const reply = JSON.parse(error.stdout);
                assert.equal(reply.ok, true);
                return reply.data;
            },
        );
        assert.equal(limited.status, "partial");
        assert(limited.incomplete.length);
        assert.equal(requests, before);
        await reportThroughput(opts.out, join(dir, "rebuilt"));
        assert.deepEqual(JSON.parse(await readFile(join(dir, "rebuilt/report.json"))), report);
        const raw = standard.stages.find((s) => s.stage === "exploration").rawDirectory;
        await appendFile(join(raw, "traces/r0001.ndjson"), "{}\n");
        const corrupt = await reportThroughput(opts.out, join(dir, "corrupt"));
        assert.equal(corrupt.status, "partial");
        assert(JSON.parse(await readFile(corrupt.reportJson)).evidenceIssues.some((e) => /hash|size/i.test(e.reason)));
        passed = true;
    },
);

test("HTTP standard default budget is 90 minutes and explicit/custom/quick/calibration budgets retain their scopes", async (t) => {
    const dir = await mkdtemp(join(tmpdir(), "hgbench-budget-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const settings = JSON.parse(await readFile("examples/http-suite-functional.json"));
    const suiteFile = join(dir, "suite.json"),
        profile = join(dir, "profile.json"),
        override = join(dir, "override.json");
    await writeFile(suiteFile, JSON.stringify(settings));
    await writeFile(override, "{}");
    await generateHttpProfile(suiteFile, profile, false);
    const opts = { root: join(dir, "tasks"), out: join(dir, "dry"), preset: "standard", dryRun: true };
    const standard = await runHttpThroughput(profile, opts);
    assert.equal(standard.fixedWindowMs, 3300000);
    assert.equal(standard.defaultBudgetMs, 5400000);
    assert.equal(standard.budgetMs, 5400000);
    assert.equal((await runHttpThroughput(profile, { ...opts, budgetMs: 10000 })).budgetMs, 10000);
    const quick = await runHttpThroughput(profile, { ...opts, preset: "quick" });
    assert.equal(quick.budgetMs, quick.fixedWindowMs + 180000 + 3 * 30000);
    const custom = await runHttpThroughput(profile, { ...opts, settings: override });
    assert.equal(custom.budgetMs, custom.fixedWindowMs + 180000 + 11 * 30000);
    const calibration = await runHttpThroughput(profile, { ...opts, calibrationOnly: true });
    assert.equal(calibration.budgetMs, 80000 + 180000 + 11 * 30000);
    await assert.rejects(stat(opts.out), { code: "ENOENT" });
    await assert.rejects(stat(opts.root), { code: "ENOENT" });
});

test(
    "cancelling the foreground Go throughput controller stops its active task and preserves partial evidence",
    { timeout: 90000 },
    async (t) => {
        if (!["darwin", "linux"].includes(process.platform)) return t.skip("POSIX process signals");
        const dir = await mkdtemp(join(tmpdir(), "hgbench-throughput-cancel-"));
        t.after(() => rm(dir, { recursive: true, force: true }));
        const profile = join(dir, "suite.json");
        await generateHttpProfile("examples/http-suite-functional.json", profile, false);
        const run = promisify(execFile);
        for (const signal of ["SIGTERM", "SIGKILL", "facts-loss"]) {
            const root = join(dir, signal + "-tasks"),
                out = join(dir, signal);
            const command = run(
                controllerPath,
                ["--root", root, "http", "throughput", "calibrate", profile, "--out", out, "--budget-ms", "120000"],
                { env: { ...process.env, HGBENCH_NODE: process.execPath, NODE_OPTIONS: "" } },
            );
            const finished = command.then(
                () => {
                    throw Error("calibration finished before cancellation");
                },
                (err) => err,
            );
            const stateMatching = async (predicate) => {
                const until = Date.now() + 25000;
                while (Date.now() < until) {
                    const state = await readFile(join(out, "state.json"), "utf8").then(JSON.parse, (err) => {
                        if (err.code !== "ENOENT") throw err;
                    });
                    if (state && predicate(state)) return state;
                    await delay(25);
                }
                assert.fail("timed out waiting for persisted calibration state " + signal);
            };
            try {
                const live = await Promise.race([
                    stateMatching((state) => state.activeTask),
                    finished.then((err) => {
                        throw err;
                    }),
                ]);
                const { stdout } = await run("ps", ["-A", "-o", "pid=,ppid=,command="]);
                const processes = stdout
                    .split("\n")
                    .map((line) => /^\s*(\d+)\s+(\d+)\s+(.+)$/.exec(line))
                    .filter(Boolean);
                const owned = (parent, arg) => {
                    const children = processes.filter((row) => Number(row[2]) === parent && row[3].endsWith(" " + arg));
                    assert.equal(children.length, 1, "expected one direct child " + arg);
                    return Number(children[0][1]);
                };
                const worker = owned(command.child.pid, "__throughput-live");
                const facts = owned(worker, "--throughput-facts");
                if (signal === "facts-loss") process.kill(facts, "SIGKILL");
                else assert.equal(command.child.kill(signal), true);
                const end = await finished;
                if (signal === "SIGKILL") assert.equal(end.signal, signal);
                else {
                    assert.equal(end.code, 6);
                    const reply = JSON.parse(end.stdout);
                    assert.equal(reply.ok, true);
                    assert.equal(reply.data.status, "partial");
                    if (signal === "facts-loss") assert.match(reply.data.reportFailure, /disconnected/);
                }
                const saved = await stateMatching((state) => state.status === "partial" && state.activeTask === null);
                assert.equal(saved.stages.length, 1);
                assert.equal(saved.stages[0].taskId, live.activeTask);
                const status = await run(controllerPath, ["--root", root, "task", "status", "--id", live.activeTask]);
                assert.equal(JSON.parse(status.stdout).data.state, "cancelled");
            } finally {
                command.child.kill("SIGTERM");
            }
        }
    },
);
