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
import { mkdtemp, readFile, writeFile, access, readdir, rm } from "node:fs/promises";
import { join, resolve } from "node:path";
import { tmpdir } from "node:os";
import http from "node:http";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { createHash } from "node:crypto";
import {
    prepareGraphProfile,
    verifyGraphProfile,
    validateGraphImport,
    graphCases,
    legacyGraphInitializationPolicy,
    graphInitializationPolicy,
    graphInitializationProfile,
} from "../dist/graph.js";
import { controllerJson } from "../dist/native-task-plan.js";
import { withThroughputProgress } from "../dist/native-schedule.js";
import { controllerPath } from "../dist/native-controller.js";
import { hash } from "../dist/io.js";
import { generateHttpProfile } from "../dist/http-suite.js";
import { registerHttpGo } from "../dist/http-go.js";
import { runHttpThroughput } from "../dist/http-throughput.js";
import { graphThroughputPresets, throughputFixedMs } from "../dist/throughput.js";
import { validGraphValue, graphResponse } from "../components/http/graph-validation.mjs";
import { reportThroughput, readGraphInitialization } from "../components/http/throughput-report.mjs";

import { writeRegisteredGraphProfile } from "./graph-project.fixture.mjs";

const a = "person:9007199254740993",
    b = "person:9007199254740994";
test("native graph prepare preserves vertex escaping, traversal form parameters and the Gremlin alias", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-pool-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const file = join(root, "source.json"),
        profile = join(root, "base.json"),
        out = join(root, "profiles", "result.json");
    const ref = reference(),
        id = "person !'()*~+/空😀";
    for (const [caseId, pool] of Object.entries(ref.pools)) {
        pool[0].source = id;
        if (caseId === "point") pool[0].rule.id = id;
        if (caseId === "shortest") pool[0].rule.source = id;
    }
    await writeFile(file, JSON.stringify(ref, null, 2) + "\n");
    await writeRegisteredGraphProfile(profile);
    const target = "https://localhost:443/proxy/graphspaces/DEFAULT/graphs/sample";
    const args = [
        "graph",
        "prepare",
        file,
        "--profile",
        profile,
        "--out",
        out,
        "--graph-url",
        target,
        "--traversal-source",
        "__g_sample",
    ];
    const env = { ...process.env, HGBENCH_NODE: join(root, "missing-node"), PATH: root };
    const run = promisify(execFile);
    const result = JSON.parse((await run(controllerPath, args, { env })).stdout).data;
    assert.equal(result.dispatched, false);
    const saved = JSON.parse(await readFile(out));
    const pools = Object.fromEntries(saved.cases.map((c) => [c.id, c.requestPool[0]]));
    assert.equal(
        pools.point.url,
        target.replace(":443", "") + "/graph/vertices/" + encodeURIComponent(JSON.stringify(id)),
    );
    assert.equal(new URL(pools.neighbors.url).searchParams.get("source"), JSON.stringify(id));
    assert.match(pools.neighbors.url, /\+%21%27%28%29\*%7E%2B%2F/);
    assert.equal(pools["gremlin-neighbors"].url, "https://localhost/proxy/gremlin");
    assert.deepEqual(pools["gremlin-neighbors"].body.bindings, { userId: id });
    assert.deepEqual(pools["gremlin-neighbors"].body.aliases, { g: "__g_sample" });
    assert.equal(
        saved.graph.reference.artifactSha256,
        createHash("sha256")
            .update(await readFile(file))
            .digest("hex"),
    );
    await assert.rejects(
        run(controllerPath, args, { env }),
        (e) => e.code === 6 && JSON.parse(e.stdout).error.message.includes("EEXIST"),
    );
    const reused = await prepareGraphProfile(file, profile, {
        out,
        graphUrl: target,
        traversalSource: "__g_sample",
        reuse: true,
    });
    assert.deepEqual(reused, result);

    await t.test("the initialization owner binds the published bytes and preserves a conflicting file", async () => {
        for (const mode of ["native", "source", "conflict"]) {
            const directory = join(root, mode);
            const input = structuredClone(saved);
            if (mode === "source") input.target.label = "source-" + String.fromCharCode(0xd800);
            const policy = mode === "native" ? graphInitializationPolicy : legacyGraphInitializationPolicy;
            const preview = {
                cases: graphCases,
                settings: { maxTotalTraceBytes: 8192 },
                targetInitialization: { ...policy, maxTraceBytes: 4096 },
            };
            const start = {
                directory,
                preview,
                profile: input,
                inputSha256: "a".repeat(64),
                suiteSize: 5,
                taskRoot: join(directory, "tasks"),
            };
            const file = join(directory, "initialization.json");
            await withThroughputProgress(start, async (update, _stage, runtime) => {
                if (mode === "conflict") await writeFile(file, "original");
                const expected = graphInitializationProfile(input, 4096, policy);
                let sourceCalls = 0;
                const prepare = () =>
                    runtime.prepareInitialization(() => {
                        sourceCalls++;
                        return expected;
                    });
                if (mode === "conflict") {
                    await assert.rejects(prepare(), { code: "EEXIST", syscall: "open", path: file });
                    assert.equal(await readFile(file, "utf8"), "original");
                    assert.equal(JSON.parse(await readFile(join(directory, "state.json"))).usedTraceBytes, 0);
                } else {
                    await prepare();
                    const bytes = await readFile(file);
                    assert.equal(bytes.toString(), JSON.stringify(expected, null, 2) + "\n");
                    const state = JSON.parse(await readFile(join(directory, "state.json")));
                    assert.equal(state.initialization.profileSha256, createHash("sha256").update(bytes).digest("hex"));
                    assert.equal(state.usedTraceBytes, 4096);
                    if (mode === "source") {
                        const rejection = new Error("source declined this initialization snapshot");
                        const startProbe = () =>
                            runtime.runInitialization(async (step) => {
                                assert.equal(step.action, "prepare-initialization");
                                assert.deepEqual(step.preparation, { handled: false });
                                throw rejection;
                            });
                        await assert.rejects(startProbe(), (e) => e === rejection);
                        await assert.rejects(startProbe(), /Cannot execute another graph initialization/);
                        await assert.rejects(access(start.taskRoot), { code: "ENOENT" });
                    }
                    await assert.rejects(prepare(), /Cannot prepare another/);
                    await update("init-finished", { childReleased: true, reason: "initialization fixture" });
                    const finished = JSON.parse(await readFile(join(directory, "state.json")));
                    assert(
                        finished.initialization.controllerElapsedMs >= 0 &&
                            Number.isFinite(finished.initialization.controllerElapsedMs),
                    );
                }
                assert.equal(sourceCalls, mode === "source" ? 1 : 0);
                await update("finished", { elapsedMs: 1, failure: { code: "FIXTURE", message: mode } });
            });
        }
    });
});

function reference() {
    const pools = {};
    pools.point = [
        { id: "p0", stratum: "hit", source: a, rule: { kind: "vertex", id: a, label: "person", absent: false } },
        {
            id: "p1",
            stratum: "miss",
            source: "missing",
            rule: { kind: "vertex", id: "missing", label: "person", absent: true },
        },
    ];
    for (const id of ["neighbors", "gremlin-neighbors", "common"])
        pools[id] = [
            {
                id: "p0",
                stratum: "nonempty",
                source: a,
                ...(id === "common" ? { target: b } : {}),
                rule: { kind: "id-set", pointer: "/vertices", allowed: [b, "c", "d"], count: 3 },
            },
            {
                id: "p1",
                stratum: "empty",
                source: b,
                ...(id === "common" ? { target: a } : {}),
                rule: { kind: "id-set", pointer: "/vertices", allowed: [], count: 0 },
            },
        ];
    pools.shortest = [
        {
            id: "p0",
            stratum: "distance-2",
            source: a,
            target: b,
            rule: {
                kind: "shortest-path",
                pointer: "/path",
                source: a,
                target: b,
                distance: 2,
                edges: [
                    [a, "c"],
                    ["c", b],
                    [a, "d"],
                    ["d", b],
                ],
            },
        },
        {
            id: "p1",
            stratum: "unreachable",
            source: b,
            target: a,
            rule: { kind: "shortest-path", pointer: "/path", source: b, target: a, distance: -1, edges: [] },
        },
    ];
    return {
        schemaVersion: 1,
        kind: "graph-query-reference",
        dataset: {
            id: "PROTOCOL-FIXTURE-ONLY-no-loaded-graph",
            scaleFactor: 100,
            manifestSha256: "a".repeat(64),
            vertices: 282637871,
            edges: 1775513741,
        },
        origin: "independent-csv",
        provenance: { scope: "Protocol fixture; declared metadata only, no SF100 import or graph result" },
        pools,
    };
}
test("graph defaults retain five cases and SF100; independent set/path validator rejects semantic errors", () => {
    assert.equal(throughputFixedMs(5, graphThroughputPresets.quick), 625000);
    assert.equal(throughputFixedMs(5, graphThroughputPresets.standard), 3150000);
    const r = reference();
    const set = r.pools.neighbors[0].rule;
    assert.ok(validGraphValue(["d", b, "c"], set));
    for (const wrong of [["d", "d", b], ["d", b], ["d", b, "wrong"], [Number(a.slice(7)), "c", "d"], null])
        assert.equal(validGraphValue(wrong, set), false);
    const path = r.pools.shortest[0].rule;
    assert.ok(validGraphValue([a, "d", b], path));
    assert.equal(validGraphValue([a, b], path), false);
    assert.equal(validGraphValue([b, "d", a], path), false);
    assert.deepEqual(graphResponse({ ...r.pools.shortest[1], method: "GET" }), { path: [] });
});
test(
    "graph pooled GET/POST -> Go -> shared quick/standard -> verified raw/coverage -> SVG, with cached calibration",
    { timeout: 720000 },
    async (t) => {
        const binary = process.env.HGBENCH_GO_BINARY;
        if (!binary) return t.skip("Set HGBENCH_GO_BINARY to the current registered native Go runner");
        const dir = process.env.HGBENCH_GRAPH_EVIDENCE
            ? resolve(process.env.HGBENCH_GRAPH_EVIDENCE)
            : await mkdtemp(join(tmpdir(), "hgbench-graph-"));
        let calls = 0,
            bad = false,
            badGremlin = false,
            abortOnGremlin = null;
        const initializedCases = new Set();
        const routes = new Map();
        const server = http.createServer((req, res) => {
            const chunks = [];
            req.on("data", (b) => chunks.push(b));
            req.on("end", () => {
                const bodyKey =
                    req.method === "POST" ? JSON.stringify(JSON.parse(Buffer.concat(chunks).toString())) : "";
                const row = routes.get(req.url + bodyKey);
                calls++;
                if (
                    !row ||
                    req.method !== row.method ||
                    (row.method === "POST" &&
                        JSON.stringify(JSON.parse(Buffer.concat(chunks).toString())) !== JSON.stringify(row.body))
                ) {
                    res.writeHead(400);
                    res.end("{}");
                    return;
                }
                if (row.method === "POST" && abortOnGremlin) {
                    const controller = abortOnGremlin;
                    abortOnGremlin = null;
                    setTimeout(() => controller.abort(), 20);
                    return;
                }
                let body = graphResponse(row);
                if (row.rule.kind === "id-set") {
                    const key =
                        row.rule.pointer === "/same_neighbors"
                            ? "same_neighbors"
                            : row.rule.pointer === "/vertices"
                              ? "vertices"
                              : null;
                    if (key) body[key].reverse();
                }
                if (row.rule.kind === "shortest-path" && row.rule.distance === 2) body = { path: [a, "d", b] };
                if (bad && row.rule.kind === "vertex") body = { id: "wrong", label: "person" };
                if (badGremlin && row.method === "POST") body = { result: { data: ["wrong"] } };
                const delay = initializedCases.has(row.caseId) ? 5 : 1200;
                initializedCases.add(row.caseId);
                setTimeout(() => {
                    res.writeHead(row.expectedStatus, { "Content-Type": "application/json" });
                    res.end(JSON.stringify(body));
                }, delay);
            });
        });
        await new Promise((r) => server.listen(Number(process.env.HGBENCH_GRAPH_PORT ?? 0), "127.0.0.1", r));
        t.after(
            () =>
                new Promise((r) => {
                    server.closeAllConnections();
                    server.close(r);
                }),
        );
        const settings = JSON.parse(await readFile("examples/http-suite-functional.json"));
        settings.endpoint = `http://127.0.0.1:${server.address().port}/gremlin`;
        Object.assign(settings, { requestTimeoutMs: 1000, drainMs: 1000, maxRequestsPerPhase: 1000000 });
        await writeFile(join(dir, "settings.json"), JSON.stringify(settings));
        await generateHttpProfile(join(dir, "settings.json"), join(dir, "http.json"), false);
        await registerHttpGo(join(dir, "http.json"), binary, join(dir, "go.json"), {
            gomaxprocs: 2,
            cpuQuotaCores: 2,
            maxRssBytes: 1073741824,
        });
        const ref = reference();
        await writeFile(join(dir, "reference.json"), JSON.stringify(ref));
        const importedEdges = Math.ceil(ref.dataset.edges * 0.95);
        const importSnapshot = join(dir, "snapshot.json");
        await writeFile(
            importSnapshot,
            JSON.stringify({
                schemaVersion: 1,
                kind: "graph-import-snapshot",
                sourceManifestSha256: ref.dataset.manifestSha256,
                acknowledgedPrefixSha256: "c".repeat(64),
                vertices: ref.dataset.vertices,
                edges: importedEdges,
                expectedVertices: ref.dataset.vertices,
                expectedEdges: ref.dataset.edges,
                writersStopped: true,
                basis: "loader-acknowledgements",
                vertexContentVerified: true,
                edgeContentVerified: false,
                labels: [
                    {
                        category: "vertices",
                        label: "person",
                        expected: String(ref.dataset.vertices),
                        acknowledged: String(ref.dataset.vertices),
                        missing: "0",
                    },
                    {
                        category: "edges",
                        label: "person_knows_person",
                        expected: "10",
                        acknowledged: "10",
                        missing: "0",
                    },
                    {
                        category: "edges",
                        label: "other",
                        expected: String(ref.dataset.edges - 10),
                        acknowledged: String(importedEdges - 10),
                        missing: String(ref.dataset.edges - importedEdges),
                    },
                ],
            }),
        );
        const profile = join(dir, "graph.json");
        await prepareGraphProfile(join(dir, "reference.json"), join(dir, "go.json"), {
            out: profile,
            importSnapshot,
            minEdgeCoverage: 0.95,
            graphUrl: `http://127.0.0.1:${server.address().port}/graphspaces/DEFAULT/graphs/sf100`,
            traversalSource: "__g_sf100",
        });
        const p = JSON.parse(await readFile(profile));
        verifyGraphProfile(p);
        const legacy = await controllerJson(["__graph-query-profile", "initialize"], {
            profile: p,
            policy: legacyGraphInitializationPolicy,
            maxTraceBytes: 4096,
        });
        assert(legacy.handled);
        assert.deepEqual(legacy.profile.cases, [p.cases[4]]);
        assert.equal(legacy.profile.maxTraceBytes, 4096);
        const locale = structuredClone(p);
        locale.cases[0].body = { ä: 1, z: 2 };
        const { bundleSha256, ...binding } = locale.graph;
        locale.graph.bundleSha256 = hash({ binding, cases: locale.cases });
        assert.equal((await controllerJson(["__graph-query-profile", "verify"], { profile: locale })).handled, false);
        verifyGraphProfile(locale);
        assert.deepEqual(
            p.cases.map((c) => c.id),
            graphCases,
        );
        for (const c of p.cases)
            for (const r of c.requestPool) {
                const u = new URL(r.url);
                routes.set(u.pathname + u.search + (r.method === "POST" ? JSON.stringify(r.body) : ""), {
                    ...r,
                    caseId: c.id,
                });
            }
        const drift = structuredClone(p);
        drift.cases[0].requestPool[0].rule.id = "changed";
        assert.throws(() => verifyGraphProfile(drift));
        const custom = join(dir, "windows.json");
        await writeFile(
            custom,
            JSON.stringify({
                concurrency: [1, 2],
                exploreWarmupMs: 0,
                exploreDurationMs: 100,
                confirmWarmupMs: 0,
                confirmDurationMs: 100,
                confirmRepeats: 2,
            }),
        );
        const options = {
            out: join(dir, "standard"),
            root: join(dir, "tasks"),
            preset: "standard",
            track: "graph",
            settings: custom,
            cache: process.env.HGBENCH_GRAPH_CACHE ?? join(dir, "cache"),
            budgetMs: 420000,
        };
        const dry = await runHttpThroughput(profile, { ...options, dryRun: true });
        assert.equal(dry.track, "graph");
        assert.equal(dry.targetInitialization.requestTimeoutMs, 30000);
        assert.equal(dry.targetInitialization.requests, 5);
        assert.deepEqual(dry.targetInitialization.caseIds, graphCases);
        assert.deepEqual(dry.cases, graphCases);
        assert.equal(calls, 0);
        await assert.rejects(access(options.out));
        const cli = (name, out, preset, budget) =>
            promisify(execFile)(
                controllerPath,
                [
                    "--root",
                    options.root,
                    "graph",
                    name,
                    profile,
                    "--out",
                    out,
                    "--preset",
                    preset,
                    "--settings",
                    custom,
                    "--cache",
                    options.cache,
                    "--budget-ms",
                    String(budget),
                ],
                { maxBuffer: 16 * 1024 ** 2, env: { ...process.env, HGBENCH_NODE: join(dir, "no-node"), PATH: dir } },
            );
        const result = JSON.parse((await cli("run", options.out, "standard", options.budgetMs)).stdout).data;
        assert.equal(result.status, "completed", JSON.stringify(result.failure));
        assert.equal(result.incomplete.length, 0);
        assert.equal(result.calibration.records.length, 2);
        assert.equal(result.calibration.identity.policy, "light-go-driver-v1");
        assert.equal(result.calibration.providerSummary.kind, "http-go-calibration-summary");
        assert.equal(result.calibration.providerSummary.track, "graph");
        assert.equal(dry.cacheKey, result.cacheKey);
        assert.equal(result.stages.filter((s) => s.stage !== "calibration").length, 10);
        const report = JSON.parse(await readFile(result.reportJson));
        assert.equal(report.initialization.evidenceVerified, true);
        assert.equal(report.initialization.requests, 5);
        assert.deepEqual(
            report.initialization.cases.map((c) => c.caseId),
            graphCases,
        );
        const initRoot = join(options.out, "initialization/evidence");
        const initArgs = {
            profile: JSON.parse(await readFile(join(initRoot, "profile.json"))),
            policy: result.targetInitialization,
        };
        const nativeReceipt = () => controllerJson(["__graph-probe-receipt", initRoot], initArgs);
        const { controllerElapsedMs, ...offlineReceipt } = report.initialization;
        assert(Number.isFinite(controllerElapsedMs));
        assert.deepEqual(await nativeReceipt(), offlineReceipt);
        for (const [i, c] of report.initialization.cases.entries()) {
            assert.ok(c.responseMs >= 1000); // Every first call exceeds the unchanged 1s formal fixture limit.
            const id = `p${String(i + 1).padStart(4, "0")}`;
            const init = JSON.parse(await readFile(join(options.out, `initialization/evidence/preflight/${id}.json`)));
            const sample = JSON.parse(await readFile(join(initRoot, `preflight/${id}.ndjson`), "utf8"));
            assert.equal(c.responseMs, sample.endMs - sample.sentMs);
            assert.equal(c.phaseElapsedMs, init.phases[0].elapsedMs);
            assert.equal(init.phases[0].sent, 1);
            assert.deepEqual(init.phases[0].counts, { ok: 1 });
        }
        assert.equal(
            JSON.parse(await readFile(join(options.out, "explore-gremlin-neighbors.json"))).requestTimeoutMs,
            1000,
        );
        for (const c of report.cases) {
            assert.equal(c.rows.length, 6);
            for (const row of c.rows) {
                assert.equal(row.failed, 0);
                assert.equal(row.parameters.poolSize, 2);
                assert.equal(row.parameters.sentCoverage, 1);
            }
        }
        assert.equal(report.performanceAccepted, false);
        assert.match(await readFile(join(options.out, "report/report.html"), "utf8"), /Imported edges: 95/);
        assert.equal(
            (await readdir(join(options.out, "report/charts"))).some((n) => n.endsWith("-concurrency.svg")),
            true,
        );
        const quick = await runHttpThroughput(profile, {
            ...options,
            preset: "quick",
            out: join(dir, "quick"),
            // Bounded Linux containers need room for process/evidence overhead between the fixed windows.
            budgetMs: 240000,
        });
        assert.equal(quick.status, "completed", JSON.stringify(quick.failure));
        assert.equal(quick.calibration.reused, true);
        assert.equal(quick.initialization.requests, 5);
        const beforeCalibration = calls;
        const calibration = JSON.parse(
            (await cli("calibrate", join(dir, "only-calibration"), "quick", 120000)).stdout,
        ).data;
        assert.equal(calibration.calibration.reused, true);
        assert.equal(calibration.status, "completed");
        assert.equal(calls, beforeCalibration);
        const rebuilt = await reportThroughput(options.out, join(dir, "rebuilt"));
        assert.deepEqual(JSON.parse(await readFile(join(dir, "rebuilt/report.json"))).cases, report.cases);
        // Actual Go/HTTP windows with synthetic observation inputs: diagnostics cannot change metrics or gates.
        const origin = Date.parse(report.cases[0].rows[0].diagnostics.startedAt);
        const last = Math.max(...report.cases.flatMap((c) => c.rows.map((r) => Date.parse(r.diagnostics.finishedAt))));
        const hosts = Array.from(
            { length: Math.ceil((last - origin) / 1000) + 4 },
            (_, i) => JSON.stringify({ atUnix: (origin - 1000 + i * 1000) / 1000, swapTotalBytes: 0 }) + "\n",
        ).join("");
        const gc = `[${new Date(origin + 50).toISOString()}][0.05s][info][gc] GC(1) Pause Full (synthetic protocol observation) 32M->16M(64M) 10.000ms\n`;
        const sha = (b) => createHash("sha256").update(b).digest("hex");
        await writeFile(join(dir, "host.ndjson"), hosts);
        await writeFile(join(dir, "gc.log"), gc);
        const manifest = {
            schemaVersion: 1,
            kind: "throughput-target-diagnostics",
            planSha256: report.planSha256,
            maxSampleGapMs: 1500,
            hostSamples: {
                path: "host.ndjson",
                bytes: Buffer.byteLength(hosts),
                sha256: sha(hosts),
                format: "sf100-host-guard-v1",
            },
            gcLogs: [{ role: "server", path: "gc.log", bytes: Buffer.byteLength(gc), sha256: sha(gc) }],
        };
        await writeFile(join(dir, "observations.json"), JSON.stringify(manifest));
        const callsBeforeReport = calls;
        const attached = await reportThroughput(options.out, join(dir, "attached"), {
            targetDiagnostics: join(dir, "observations.json"),
        });
        const attachedReport = JSON.parse(await readFile(attached.reportJson));
        assert.deepEqual(attachedReport.cases, report.cases);
        assert.equal(attachedReport.performanceAccepted, false);
        assert.equal(attachedReport.targetDiagnostics.rows.length, 30);
        assert(attachedReport.targetDiagnostics.rows.every((r) => r.swap.status === "sampled-disabled"));
        assert(attachedReport.targetDiagnostics.rows.some((r) => r.gc.loggedPauses === 1));
        assert.match(await readFile(attached.reportHtml, "utf8"), /不改变性能资格/);
        const relocated = await reportThroughput(options.out, join(dir, "relocated"), {
            targetDiagnostics: join(dir, "attached/target-diagnostics/manifest.json"),
        });
        assert.deepEqual(JSON.parse(await readFile(relocated.reportJson)), attachedReport);
        // Read the same captured host samples and GC file through the installed command with no observer process.
        const nativeOut = join(dir, "native-attachments");
        await promisify(execFile)(
            controllerPath,
            [
                "graph",
                "report",
                options.out,
                "--out",
                nativeOut,
                "--target-diagnostics",
                join(dir, "observations.json"),
            ],
            { env: { ...process.env, HGBENCH_NODE: join(dir, "missing-node"), PATH: dir } },
        );
        assert.deepEqual(await readFile(join(nativeOut, "report.json")), await readFile(attached.reportJson));
        for (const name of ["manifest.json", "host.ndjson", "gc.log"]) {
            assert.deepEqual(
                await readFile(join(nativeOut, "target-diagnostics", name)),
                await readFile(join(dir, "attached/target-diagnostics", name)),
            );
        }
        const missing = join(dir, "missing-observations.json");
        await assert.rejects(
            reportThroughput(options.out, join(dir, "absent-attachment"), { targetDiagnostics: missing }),
            (e) => e.code === "ENOENT" && e.syscall === "open" && e.path === missing,
        );

        assert.equal(calls, callsBeforeReport);
        const beforeInitFailure = calls;
        badGremlin = true;
        const failedInit = await runHttpThroughput(profile, {
            ...options,
            preset: "quick",
            out: join(dir, "bad-initialization"),
            budgetMs: 30000,
        });
        assert.equal(failedInit.status, "partial");
        assert.equal(failedInit.failure.code, "GRAPH_INITIALIZATION_FAILED");
        assert.equal(failedInit.initialization.status, "failed");
        assert.equal(failedInit.stages.filter((s) => s.stage !== "calibration").length, 0);
        assert.equal(calls - beforeInitFailure, 5); // Stop at the fifth answer: no retry or measurement.
        const rejectedInit = JSON.parse(
            await readFile(join(dir, "bad-initialization/initialization/evidence/preflight/p0005.json")),
        );
        assert.deepEqual(rejectedInit.phases[0].counts, { "wrong-answer": 1 });
        badGremlin = false;
        const beforeCancel = calls;
        const controller = new AbortController();
        abortOnGremlin = controller;
        const cancelledInit = await runHttpThroughput(profile, {
            ...options,
            preset: "quick",
            out: join(dir, "cancel-initialization"),
            budgetMs: 30000,
            signal: controller.signal,
        });
        assert.equal(cancelledInit.status, "partial");
        assert.equal(cancelledInit.initialization.status, "failed");
        assert.equal(cancelledInit.activeTask, null);
        assert.equal(cancelledInit.stages.filter((s) => s.stage !== "calibration").length, 0);
        assert.equal(calls - beforeCancel, 5);
        assert.equal(
            JSON.parse(await readFile(join(options.root, "tasks", cancelledInit.initialization.taskId, "state.json")))
                .state,
            "cancelled",
        );
        const initTrace = join(options.out, "initialization/evidence/preflight/p0005.ndjson");
        const originalTrace = await readFile(initTrace);
        await writeFile(initTrace, Buffer.concat([originalTrace, Buffer.from("\n")]));
        assert.equal(await nativeReceipt(), null);
        await assert.rejects(
            readGraphInitialization(options.out, JSON.parse(await readFile(join(options.out, "plan.json")))),
            /Probe evidence mismatch/,
        );
        await writeFile(initTrace, originalTrace);
        const callsBeforeWrongAnswer = calls;
        bad = true;
        const failed = await runHttpThroughput(profile, {
            ...options,
            preset: "quick",
            out: join(dir, "wrong-answer"),
            budgetMs: 30000,
        });
        assert.equal(failed.status, "partial");
        assert.ok(failed.incomplete.length);
        assert.equal(failed.failure?.code, "GRAPH_INITIALIZATION_FAILED");
        assert.equal(calls - callsBeforeWrongAnswer, 1);
        assert.equal(failed.stages.filter((s) => s.stage !== "calibration").length, 0);
        const badProbe = join(dir, "wrong-answer/initialization/evidence/preflight");
        assert.equal(JSON.parse(await readFile(join(badProbe, "result.json"))).passed, false);
        const rejected = JSON.parse(await readFile(join(badProbe, "p0001.json"))).phases[0];
        assert.deepEqual(rejected.counts, { "wrong-answer": 1 });
        assert.equal(rejected.sent, 1);
        assert.equal(rejected.budgetExhausted, false);
        assert.equal(rejected.cancelled, false);
        await writeFile(
            join(dir, "acceptance.json"),
            JSON.stringify(
                {
                    scope: "Protocol fixture, no graph imported or measured",
                    standard: report.cases.reduce((n, c) => n + c.rows.length, 0),
                    quick: quick.status,
                    cacheReused: quick.calibration.reused,
                    wrongAnswerRejected: failed.status === "partial",
                    performanceAccepted: false,
                },
                null,
                2,
            ),
        );
    },
);

test("graph import admission honors 95/100 choices and preserves reference-required topology", () => {
    const source = { manifestSha256: "a".repeat(64), vertices: 100, edges: 100 };
    const snapshot = {
        sourceManifestSha256: source.manifestSha256,
        expectedVertices: 100,
        expectedEdges: 100,
        vertices: 100,
        edges: 95,
        labels: [
            { category: "vertices", label: "person", expected: "100", acknowledged: "100", missing: "0" },
            { category: "edges", label: "person_knows_person", expected: "10", acknowledged: "10", missing: "0" },
            { category: "edges", label: "other", expected: "90", acknowledged: "85", missing: "5" },
        ],
    };
    assert.doesNotThrow(() => validateGraphImport(snapshot, source, 0.95));
    assert.throws(() => validateGraphImport(snapshot, source, 1), /coverage/);
    const missingKnows = structuredClone(snapshot);
    missingKnows.labels[1].acknowledged = "9";
    missingKnows.labels[1].missing = "1";
    missingKnows.labels[2].acknowledged = "86";
    missingKnows.labels[2].missing = "4";
    assert.throws(() => validateGraphImport(missingKnows, source, 0.95), /person_knows_person/);
    assert.throws(
        () => validateGraphImport({ ...snapshot, sourceManifestSha256: "b".repeat(64) }, source, 0.95),
        /identity/,
    );
    assert.throws(() => validateGraphImport({ ...snapshot, edges: 96 }, source, 0.95), /totals/);
});

test("graph prepare returns the original file diagnostic before reading a profile or writing output", async (t) => {
    if (process.platform === "win32") return t.skip("native POSIX CLI");
    const root = await mkdtemp(join(tmpdir(), "hgbench-graph-absent-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const missing = join(root, "absent.json"),
        out = join(root, "new.json");
    const options = { out, graphUrl: "http://localhost/graphs/bench", traversalSource: "bench" };
    await assert.rejects(prepareGraphProfile(missing, "missing-profile", options), {
        code: "ENOENT",
        syscall: "open",
        path: missing,
    });
    const { spawnSync } = await import("node:child_process");
    const run = spawnSync(
        controllerPath,
        [
            "graph",
            "prepare",
            missing,
            "--profile",
            "missing-profile",
            "--out",
            out,
            "--graph-url",
            options.graphUrl,
            "--traversal-source",
            options.traversalSource,
        ],
        {
            env: { ...process.env, HGBENCH_NODE: join(root, "absent-node") },
            encoding: "utf8",
        },
    );
    assert.equal(run.status, 6);
    assert.deepEqual(JSON.parse(run.stdout).error, {
        code: "INTERNAL_ERROR",
        message: `Error: ENOENT: no such file or directory, open '${missing}'`,
        retryable: false,
    });
    await assert.rejects(readFile(out), { code: "ENOENT" });
});

test("offline replay binds the original plan bytes before reading stages or creating a report", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-report-input-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const plan = {
        version: "0.2.0",
        track: "http",
        preset: "quick",
        cases: ["a"],
        settings: { a: 1, b: [2] },
        suite: { id: "suite" },
        encoding: "identity",
        profile: {},
    };
    const state = { ...plan, kind: "http-throughput-run", settings: { b: [2], a: 1 }, stages: [], status: "partial" };
    const body = Buffer.from(JSON.stringify(plan) + "\n");
    state.planSha256 = createHash("sha256").update(body).digest("hex");
    const input = () => controllerJson(["__throughput-report-input"], { directory: root });
    await writeFile(join(root, "plan.json"), body);
    await writeFile(join(root, "state.json"), JSON.stringify(state));
    assert.deepEqual((await input()).input, { state, plan, title: "HTTP" });
    await writeFile(join(root, "plan.json"), JSON.stringify(plan));
    assert.equal((await input()).error.message, "Frozen plan digest changed");
    await writeFile(join(root, "plan.json"), body);
    state.settings.a = 0;
    await writeFile(join(root, "state.json"), JSON.stringify(state));
    const out = join(root, "new-report");
    await assert.rejects(reportThroughput(root, out), { name: "Error", message: "State/plan mismatch: settings" });
    if (process.platform !== "win32") {
        const { spawnSync } = await import("node:child_process");
        const r = spawnSync(controllerPath, ["http", "throughput", "report", root, "--out", out], {
            env: { ...process.env, HGBENCH_NODE: join(root, "missing-node") },
            encoding: "utf8",
        });
        assert.equal(r.status, 6);
        assert.equal(JSON.parse(r.stdout).error.message, "Error: State/plan mismatch: settings");
    }
    await assert.rejects(readFile(join(out, "report.json")), { code: "ENOENT" });
});

test("the installed Go report rebuilds missing-stage archives without trusting saved rows or requiring Node", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX native launcher");
    const { spawnSync } = await import("node:child_process");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-report-replay-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const cases = ["point"],
        plan = {
            track: "graph",
            version: "0.2.0",
            preset: "quick",
            cases,
            settings: { maxTraceBytes: 1048576 },
            graph: {},
            parameterPools: [],
            suite: { id: "archived" },
            encoding: "identity",
            targetInitialization: graphInitializationPolicy,
            profile: { graph: { dataset: { scaleFactor: 1 } }, cases: [{ id: "point" }], requestTimeoutMs: 10000 },
        };
    const raw = JSON.stringify(plan) + "\n";
    await writeFile(join(dir, "plan.json"), raw);
    await writeFile(
        join(dir, "state.json"),
        JSON.stringify({
            ...plan,
            profile: undefined,
            kind: "graph-throughput-run",
            CalibrationOnly: true,
            status: "completed",
            planSha256: createHash("sha256").update(raw).digest("hex"),
            initialization: { status: "completed" },
            stages: [
                {
                    stage: "exploration",
                    Stage: "calibration",
                    label: "explore-point",
                    rawDirectory: "/original",
                    rows: [{ correct: 99999 }],
                },
            ],
        }),
    );
    const out = join(dir, "rebuilt");
    const run = () =>
        spawnSync(controllerPath, ["graph", "report", dir, "--out", out], {
            env: { ...process.env, PATH: dir, HGBENCH_NODE: join(dir, "missing-node") },
            encoding: "utf8",
            timeout: 20000,
        });
    const r = run();
    assert.equal(r.status, 0, r.stderr + r.stdout);
    assert.equal(JSON.parse(r.stdout).data.status, "partial");
    const result = JSON.parse(await readFile(join(out, "report.json")));
    assert.equal(result.initialization.evidenceVerified, false);
    assert.deepEqual(
        result.evidenceIssues.map((x) => x.stage),
        ["initialization", "explore-point"],
    );
    assert.deepEqual(result.derivedIncomplete, [{ caseId: "point", stage: "exploration" }]);
    assert.deepEqual(result.cases[0].rows, []);
    assert.equal(result.cases[0].highestObservedConfirmedGoodput, null);
    assert.equal(result.performanceAccepted, false);
    const archived = await readFile(join(out, "report.html"));
    const sdk = await reportThroughput(dir, join(dir, "sdk"));
    assert.deepEqual(JSON.parse(await readFile(sdk.reportJson)), result);
    assert.equal(run().status, 6);
    await assert.rejects(reportThroughput(dir, out), { code: "EEXIST" });
    assert.deepEqual(await readFile(join(out, "report.html")), archived);
    // Older JS callers could persist truthy numeric flags. Its compatibility
    // reader must resolve stage evidence relative to this relocated directory.
    const oldState = JSON.parse(await readFile(join(dir, "state.json")));
    oldState.calibrationOnly = 1;
    await writeFile(join(dir, "state.json"), JSON.stringify(oldState));
    const compatible = await reportThroughput(dir, join(dir, "legacy"));
    const replayed = JSON.parse(await readFile(compatible.reportJson));
    assert.deepEqual(replayed.evidenceIssues, result.evidenceIssues);
    assert.deepEqual(replayed.derivedIncomplete, []);
});

test(
    "a throughput evidence provider releases an in-flight read when its controller disappears",
    { timeout: 10000 },
    async (t) => {
        const { spawn } = await import("node:child_process");
        const { once } = await import("node:events");
        const dir = await mkdtemp(join(tmpdir(), "hgbench-reader-disconnect-"));
        t.after(() => rm(dir, { recursive: true, force: true }));
        const hook = join(dir, "hold-read.mjs");
        await writeFile(
            hook,
            `import fs from "node:fs/promises";
import {syncBuiltinESMExports} from "node:module";
const stat = fs.stat;
fs.stat = async function(path, ...args) {
    if (String(path).endsWith("initialization/evidence/profile.json")) {
        process.stderr.write("reading\\n");
        await new Promise(resolve => setTimeout(resolve, 60000));
    }
    return stat.call(this,path,...args);
};
syncBuiltinESMExports();
`,
        );
        const child = spawn(
            process.execPath,
            ["--import", hook, resolve("components/http/throughput-reader.mjs"), "report-facts"],
            { stdio: ["pipe", "pipe", "pipe"] },
        );
        const closed = once(child, "close");
        t.after(async () => {
            if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
            await closed;
        });
        const started = once(child.stderr, "data");
        const plan = {
            track: "graph",
            targetInitialization: graphInitializationPolicy,
            settings: { maxTraceBytes: graphInitializationPolicy.maxTraceBytes },
        };
        child.stdin.write(
            JSON.stringify({ directory: dir, out: join(dir, "out"), input: { state: {}, plan, title: "graph" } }) +
                "\n",
        );
        child.stdin.write(JSON.stringify({ action: "initialization" }) + "\n");
        assert.equal(String((await started)[0]), "reading\n");
        child.stdin.end();
        assert.deepEqual(await closed, [1, null]);
        await assert.rejects(readFile(join(dir, "out", "report.json")), { code: "ENOENT" });
    },
);
