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
import { join } from "node:path";
import { hostname, tmpdir } from "node:os";
import { controllerPath } from "../dist/native-controller.js";
import { readFile, lstat, readdir, mkdir, mkdtemp, writeFile, rm, rename } from "node:fs/promises";
import http from "node:http";
import { once } from "node:events";
import { setTimeout as delay } from "node:timers/promises";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { fixture, writeRegisteredGraphProfile } from "./graph-project.fixture.mjs";
import { importGraphDataset, runGraphProject, graphDatasets, graphStatus } from "../dist/graph-project.js";
import { hash } from "../dist/io.js";
import { graphProjectSchema } from "../dist/graph-project-contracts.js";
import { prepareGraphProfile } from "../dist/graph.js";
import { generateHttpProfile } from "../dist/http-suite.js";
import { registerHttpGo } from "../dist/http-go.js";
const read = async (path) => JSON.parse(await readFile(path, "utf8"));
const run = promisify(execFile);
test("concurrent import resumes reclaim a stale v1 marker once and release only their own lock", async (t) => {
    if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX directory locks");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-import-lock-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const marker = join(dir, ".import.lock");
    const dead = Number((await run(process.execPath, ["-p", "process.pid"])).stdout);
    const local = hostname();
    await writeFile(marker, JSON.stringify({ pid: dead, hostname: local }));
    const lock = async (action, ...extra) =>
        JSON.parse((await run(controllerPath, ["__import-lock", action, dir, ...extra])).stdout);
    const calls = await Promise.allSettled(Array.from({ length: 12 }, () => lock("acquire")));
    const won = calls.filter((r) => r.status === "fulfilled");
    assert.equal(won.length, 1);
    assert.equal(won[0].value.handled, true);
    for (const r of calls.filter((r) => r.status === "rejected"))
        assert.equal(JSON.parse(r.reason.stdout).error.code, "GRAPH_IMPORT_LOCK");
    assert.deepEqual(await read(marker), { pid: process.pid, hostname: local });
    const rejected = (e) => JSON.parse(e.stdout).error.code === "GRAPH_IMPORT_LOCK";
    await assert.rejects(lock("release", "different-owner"), rejected);
    assert.deepEqual(await read(marker), { pid: process.pid, hostname: local });
    await lock("release", won[0].value.id);
    await assert.rejects(lstat(marker), { code: "ENOENT" });
    for (const original of [
        { pid: process.pid, hostname: local },
        { pid: dead, hostname: "another-host" },
    ]) {
        await writeFile(marker, JSON.stringify(original));
        await assert.rejects(lock("acquire"), rejected);
        assert.deepEqual(await read(marker), original);
    }
});

test("default SF1, optional SF10/SF100, public help and preparation preview", async () => {
    const definitions = await graphDatasets();
    assert.equal(definitions.defaultScale, 1);
    assert.deepEqual(
        definitions.datasets.map((d) => d.scaleFactor),
        [1, 10, 100],
    );
    for (const args of [
        ["graph", "dataset", "prepare", "--help"],
        ["graph", "import", "--help"],
        ["graph", "benchmark", "--help"],
    ]) {
        const result = await run(process.execPath, ["dist/cli.js", ...args]);
        assert.match(result.stdout, /--dry-run/);
    }
    const dry = await run(process.execPath, [
        "dist/cli.js",
        "graph",
        "dataset",
        "prepare",
        "--out",
        "/tmp/hgbench-do-not-create-sf1",
        "--dry-run",
    ]);
    assert.equal(JSON.parse(dry.stdout).data.scaleFactor, 1);
});
test("lightweight import checks source/ack counts, prioritizes knows, persists coverage and resumes without replay", async (t) => {
    const c = await fixture(t),
        out = join(c.dir, "import");
    await mkdir(join(c.home, "lib/nested"));
    const nested = join(c.home, "lib/nested/named ' 库.jar");
    const nestedFact = await c.write(nested, "tracked bytes");
    const options = {
        out,
        loaderHome: c.home,
        graphUrl: c.graphUrl,
        traversalSource: c.traversalSource,
        minimumEdgeCoverage: 0.5,
    };
    const dry = await importGraphDataset(c.data, { ...options, dryRun: true });
    assert.equal(dry.fullContentScan, false);
    assert.equal(c.state.checks, 0);
    await assert.rejects(lstat(out));
    const starts = await Promise.allSettled([importGraphDataset(c.data, options), importGraphDataset(c.data, options)]);
    const won = starts.filter((r) => r.status === "fulfilled");
    assert.equal(won.length, 1);
    assert.equal(starts.find((r) => r.status === "rejected").reason.code, "GRAPH_IMPORT_EXISTS");
    const imported = won[0].value;
    assert.equal(imported.status, "completed");
    assert.deepEqual(
        c.state.loads.map((l) => l.label),
        ["person", "person_knows_person", "background"],
    );
    const component = await read(join(out, "component.json"));
    assert.deepEqual(
        component.trackedFiles.find((f) => f.path === nested),
        { path: nested, sha256: nestedFact.sha256 },
    );
    assert.deepEqual(
        component.trackedFiles.slice(-2).map((f) => f.path),
        [join(out, "loader-log4j2.xml"), join(out, "loader-launcher.sh")],
    );
    const { identity } = await read(join(out, "state.json"));
    const loader = await read(join(out, "loader.json"));
    assert.equal(identity.component, hash(component));
    assert.equal(loader.planDigest, hash(identity));
    assert.equal(loader.target.epoch, "graph-" + loader.planDigest.slice(0, 24));
    assert.equal(loader.target.topologyDigest, hash(identity.target));
    const snapshot = await read(imported.snapshot);
    assert.equal(snapshot.vertices, 2);
    assert.equal(snapshot.edges, 2);
    assert.equal(snapshot.edgeContentVerified, false);
    assert.equal(c.state.schemas, 1);
    assert.equal(c.state.checks, 1);
    await importGraphDataset(c.data, { ...options, resume: true });
    assert.equal(c.state.loads.length, 3);
    assert.equal(c.state.schemas, 1);
    const status = await graphStatus(out);
    assert.equal(status.states["state.json"].stage, "completed");
    await assert.rejects(importGraphDataset(c.data, { ...options, resume: true, minimumEdgeCoverage: 1 }), {
        code: "GRAPH_IMPORT_CHANGED",
    });
});
test("SDK import uses one Go worker for all shards and honors environment changes before dispatch", async (t) => {
    if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX Loader supervision");
    const c = await fixture(t);
    const launcher = join(c.home, "bin/hugegraph-loader.sh");
    const source = await readFile(launcher, "utf8");
    await writeFile(
        launcher,
        source.replace(
            "const args=",
            'if(process.env.HGBENCH_TEST_DISPATCH !== "current") process.exit(8);\nconst args=',
        ),
    );
    const probe = `
        import assert from "node:assert/strict";
        import {ChildProcess} from "node:child_process";
        const seen=[], spawn=ChildProcess.prototype.spawn;
        ChildProcess.prototype.spawn=function(options){
            const command=options.args?.[1];
            if(command?.startsWith("__"))seen.push(command);
            return spawn.call(this,options);
        };
        const {importGraphDataset}=await import("./dist/graph-project.js");
        const [data,optionsText,rotate]=process.argv.slice(1),options=JSON.parse(optionsText);
        const transport=globalThis.fetch;
        let calls=0;
        globalThis.fetch=(...args)=>{
            calls++;
            if(rotate==="yes")process.env.HGBENCH_TEST_DISPATCH="current";
            return transport(...args);
        };
        const result=await importGraphDataset(data,options);
        assert.equal(result.status,"completed");
        assert.equal(result.coverage.fullImport,true);
        assert.equal(calls,2);
        const replay=await importGraphDataset(data,{...options,resume:true});
        assert.deepEqual(replay,result);
        assert.equal(calls,2);
        assert.equal(seen.filter(n=>n==="__graph-import-sdk").length,2);
        assert.equal(seen.filter(n=>n==="__graph-import-shard").length,rotate==="yes"?4:0,seen.join(","));
        assert(!seen.includes("__import-schedule")&&!seen.includes("__graph-schema")&&!seen.includes("__loader-jobs"),seen.join(","));
    `;
    for (const rotate of [false, true]) {
        const options = {
            out: join(c.dir, rotate ? "rotated" : "inherited"),
            loaderHome: c.home,
            graphUrl: c.graphUrl,
            traversalSource: c.traversalSource,
            minimumEdgeCoverage: 1,
        };
        await run(
            process.execPath,
            ["--input-type=module", "-e", probe, c.data, JSON.stringify(options), rotate ? "yes" : "no"],
            {
                env: { ...process.env, HGBENCH_TEST_DISPATCH: rotate ? "before" : "current" },
            },
        );
    }
    assert.equal(c.state.schemas, 2);
    assert.equal(c.state.loads.length, 8);
});

test(
    "losing an SDK importer stops its active Loader and resume keeps the ambiguous attempt",
    { timeout: 30000 },
    async (t) => {
        if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX Loader supervision");
        const c = await fixture(t),
            file = join(c.home, "bin/hugegraph-loader.sh"),
            pidFile = join(c.dir, "active.pid");
        const launcher = await readFile(file, "utf8");
        await writeFile(
            file,
            launcher.replace(
                "if((await response.json()).failed)",
                `await fs.writeFile(${JSON.stringify(pidFile)},String(process.pid)); await new Promise(r=>setTimeout(r,60000)); if((await response.json()).failed)`,
            ),
        );
        const options = {
            out: join(c.dir, "interrupted"),
            loaderHome: c.home,
            graphUrl: c.graphUrl,
            traversalSource: c.traversalSource,
        };
        const child = run(process.execPath, [
            "--input-type=module",
            "-e",
            `
        import {importGraphDataset} from "./dist/graph-project.js";
        await importGraphDataset(process.argv[1],JSON.parse(process.argv[2]));
    `,
            c.data,
            JSON.stringify(options),
        ]);
        const exited = child.catch((e) => e);
        t.after(() => child.child.kill());
        let pid;
        const timeout = AbortSignal.timeout(10000);
        while (!pid) {
            try {
                pid = Number(await readFile(pidFile, "utf8"));
            } catch (e) {
                if (e.code !== "ENOENT") throw e;
            }
            if (!pid) await delay(25, null, { signal: timeout });
        }
        assert.equal(c.state.loads.length, 1);
        assert.equal(child.child.kill("SIGKILL"), true);
        assert.equal((await exited).signal, "SIGKILL");
        const stopped = AbortSignal.timeout(10000);
        for (;;) {
            try {
                process.kill(pid, 0);
            } catch (e) {
                if (e.code === "ESRCH") break;
                throw e;
            }
            await delay(25, null, { signal: stopped });
        }
        await assert.rejects(importGraphDataset(c.data, { ...options, resume: true }), {
            code: "GRAPH_IMPORT_UNKNOWN",
        });
        assert.equal(c.state.loads.length, 1);
        assert.equal(c.state.schemas, 1);
        assert.equal((await read(join(options.out, "state.json"))).completedShards, 0);
        await assert.rejects(lstat(join(options.out, "snapshot.json")), { code: "ENOENT" });
    },
);
test("resume binds each prior acknowledgement to its planned request before new writes", async (t) => {
    const c = await fixture(t),
        out = join(c.dir, "prefix"),
        options = { out, loaderHome: c.home, graphUrl: c.graphUrl, traversalSource: c.traversalSource };
    await importGraphDataset(c.data, options);
    const initial = c.state.loads.length;
    const marker = join(out, "state.json"),
        file = join(out, "shard-000001", "ack.json");
    const original = await read(file);
    async function install(ack) {
        const state = await read(marker);
        state.acknowledgements[1] = hash(ack);
        await c.write(file, ack);
        await c.write(marker, state);
    }
    // Metadata from a v1 producer with locale-ordered extensions remains resumable.
    await install({ ...original, 附加字段: "旧版" });
    await importGraphDataset(c.data, { ...options, resume: true });
    for (const change of [{ requestDigest: "0".repeat(64) }, { records: "99999999999999999999" }]) {
        await install({ ...original, ...change });
        await assert.rejects(importGraphDataset(c.data, { ...options, resume: true }), { code: "GRAPH_IMPORT_STATE" });
    }
    assert.equal(c.state.loads.length, initial);
    assert.equal(c.state.schemas, 1);
});
test("bad source totals and cancelled import stop before target requests", async (t) => {
    const c = await fixture(t);
    const options = {
        out: join(c.dir, "import"),
        loaderHome: c.home,
        graphUrl: c.graphUrl,
        traversalSource: c.traversalSource,
    };
    await assert.rejects(importGraphDataset(c.data, { ...options, signal: AbortSignal.abort() }));
    assert.equal(c.state.checks, 0);
    assert.equal(c.state.loads.length, 0);
    const meta = await read(join(c.data, "dataset.json"));
    const reference = await read(join(c.data, "reference.json"));
    meta.edges = 4;
    reference.dataset.edges = 4;
    meta.artifacts["reference.json"] = (await c.write(join(c.data, "reference.json"), reference)).sha256;
    await c.write(join(c.data, "dataset.json"), meta);
    await assert.rejects(importGraphDataset(c.data, { ...options, resume: true }), { code: "GRAPH_DATASET" });
    assert.equal(c.state.checks, 0);
});
test("import enables console acknowledgements without changing Loader config and rejects altered logging on resume", async (t) => {
    const c = await fixture(t);
    const original =
        '<Configuration><Loggers><Root level="INFO"><AppenderRef ref="file"/></Root></Loggers></Configuration>';
    const installed = join(c.home, "conf/log4j2.xml");
    await c.write(installed, original);
    const out = join(c.dir, "import $cash ' with spaces"),
        options = { out, loaderHome: c.home, graphUrl: c.graphUrl, traversalSource: c.traversalSource };
    const result = await importGraphDataset(c.data, options);
    assert.equal(result.status, "completed");
    assert.equal(await readFile(installed, "utf8"), original);
    const loads = c.state.loads.length;
    await c.write(join(out, "loader-log4j2.xml"), "changed");
    await assert.rejects(importGraphDataset(c.data, { ...options, resume: true }), { code: "GRAPH_LOADER_LOGGING" });
    assert.equal(c.state.loads.length, loads);
    assert.equal(await readFile(installed, "utf8"), original);
});
test("an ambiguous Loader write stops the chain and resume never resubmits it", async (t) => {
    const c = await fixture(t),
        options = {
            out: join(c.dir, "failed"),
            loaderHome: c.home,
            graphUrl: c.graphUrl,
            traversalSource: c.traversalSource,
        };
    c.state.failLoad = true;
    await assert.rejects(importGraphDataset(c.data, options), { code: "GRAPH_IMPORT_UNKNOWN" });
    assert.equal(c.state.loads.length, 1);
    c.state.failLoad = false;
    await assert.rejects(importGraphDataset(c.data, { ...options, resume: true }), { code: "GRAPH_IMPORT_UNKNOWN" });
    assert.equal(c.state.loads.length, 1);
    await assert.rejects(
        run(controllerPath, [
            "graph",
            "import",
            c.data,
            "--out",
            options.out,
            "--loader-home",
            c.home,
            "--graph-url",
            c.graphUrl,
            "--traversal-source",
            c.traversalSource,
            "--resume",
        ]),
        (error) => error.code === 4 && JSON.parse(error.stdout).error.code === "GRAPH_IMPORT_UNKNOWN",
    );
    assert.equal(c.state.loads.length, 1);
    const state = await read(join(options.out, "state.json"));
    assert.equal(state.completedShards, 0);
});
test("unknown schema result is not automatically replayed", async (t) => {
    const c = await fixture(t),
        options = {
            out: join(c.dir, "schema-failed"),
            budgetMs: 30000,
            loaderHome: c.home,
            graphUrl: c.graphUrl,
            traversalSource: c.traversalSource,
        };
    c.state.rejectSchema = true;
    await assert.rejects(importGraphDataset(c.data, options), { code: "GRAPH_TARGET" });
    await assert.rejects(importGraphDataset(c.data, { ...options, resume: true }), { code: "GRAPH_SCHEMA_UNKNOWN" });
    assert.equal(c.state.schemas, 1);
    assert.equal(c.state.loads.length, 0);
});
test("SF10 import uses its own dataset and Loader binding", async (t) => {
    const c = await fixture(t, 10);
    const args = [
        "dist/cli.js",
        "graph",
        "import",
        c.data,
        "--out",
        join(c.dir, "import"),
        "--loader-home",
        c.home,
        "--graph-url",
        c.graphUrl,
        "--traversal-source",
        c.traversalSource,
        "--min-edge-coverage",
        "1",
    ];
    const invoke = async (extra) => JSON.parse((await run(process.execPath, [...args, ...extra])).stdout).data;
    const preview = await invoke(["--dry-run"]);
    const direct = await run(controllerPath, [...args.slice(1), "--dry-run"], {
        env: { ...process.env, HGBENCH_NODE: join(c.dir, "missing-node") },
    });
    assert.deepEqual(JSON.parse(direct.stdout).data, preview);
    assert.equal(preview.dispatched, false);
    assert.equal(c.state.loads.length, 0);
    await assert.rejects(lstat(join(c.dir, "import")), { code: "ENOENT" });
    // The fixture Loader has its own executable. The CLI itself must finish
    // schema setup, all shard dispatches and the snapshot without its Node adapter.
    const directEnv = {
        ...process.env,
        NODE_OPTIONS: "",
        NODE_USE_ENV_PROXY: "",
        HGBENCH_NODE: join(c.dir, "missing-node"),
    };
    const result = JSON.parse((await run(controllerPath, args.slice(1), { env: directEnv })).stdout).data;
    const writes = c.state.loads.length;
    const resumed = await invoke(["--resume"]);
    assert.equal(resumed.status, "completed");
    assert.equal(c.state.loads.length, writes);
    assert.equal(result.scaleFactor, 10);
    assert.equal(result.coverage.fullImport, true);
});
test("project reservation preserves settings file errors and releases the workspace", async (t) => {
    const dir = await mkdtemp(join(tmpdir(), "hgbench-project-files-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    await writeRegisteredGraphProfile(join(dir, "go-profile.json"));
    const config = await read("examples/graph-project.json");
    const project = join(dir, "project.json");
    for (const [settings, code] of [
        ["missing", "ENOENT"],
        [".", "EISDIR"],
    ]) {
        const out = join(dir, code);
        await writeFile(project, JSON.stringify({ ...config, settings }));
        const options = { root: join(dir, "tasks"), out };
        await assert.rejects(
            runGraphProject(project, options),
            (err) =>
                err.code === code &&
                err.syscall === (code === "EISDIR" ? "read" : "open") &&
                (code === "EISDIR" ? !Object.hasOwn(err, "path") : err.path === join(dir, settings)),
        );
        assert.deepEqual(await readdir(out), []);
        await assert.rejects(runGraphProject(project, options), { code: "GRAPH_PROJECT_EXISTS" });
        await assert.rejects(runGraphProject(project, { ...options, resume: true }), { code });
        assert.deepEqual(await readdir(out), []);
    }
});

test("SDK graph projects keep caller cancellation and fetch diagnostics while Go owns the workspace", async (t) => {
    const c = await fixture(t);
    const profile = join(c.dir, "go.json"),
        project = join(c.dir, "project.json");
    await writeRegisteredGraphProfile(profile);
    await c.write(project, {
        schemaVersion: 1,
        kind: "graph-benchmark-project",
        dataset: c.data,
        profile,
        graphUrl: c.graphUrl,
        traversalSource: c.traversalSource,
        loaderHome: c.home,
    });
    const probe = `
        import assert from "node:assert/strict";
        import {readFile,lstat} from "node:fs/promises";
        import {join} from "node:path";
        import cp from "node:child_process";
        import {syncBuiltinESMExports} from "node:module";
        const spawn=cp.spawn, projects=[];
        cp.spawn=function(program,argv,...rest) {
            if(argv?.[0]?.startsWith("__graph-project-"))projects.push(argv[0]);
            return spawn.call(this,program,argv,...rest);
        };
        syncBuiltinESMExports();
        const {runGraphProject}=await import("./dist/graph-project.js");
        const [project,dir]=process.argv.slice(1),root=join(dir,"tasks");
        const stopped=new AbortController(),reason=new RangeError("caller selected stop");
        stopped.abort(reason);
        const out=join(dir,"stopped");
        await assert.rejects(runGraphProject(project,{root,out,signal:stopped.signal}), e=>e===reason);
        for(const p of [".import.lock","import","project-result.json"]) await assert.rejects(lstat(join(out,p)),{code:"ENOENT"});
        let requests=0;
        const owned=join(dir,"transport");
        globalThis.fetch=async () => {
            const lease=JSON.parse(await readFile(join(owned,".import.lock"),"utf8"));
            assert(Number.isInteger(lease.pid) && lease.pid > 0);
            if (process.platform !== "win32") assert.notEqual(lease.pid,process.pid);
            requests++;
            return new Response("unavailable",{status:503});
        };
        await assert.rejects(runGraphProject(project,{root,out:owned}), {code:"GRAPH_TARGET"});
        assert.equal(requests,1);
        await assert.rejects(lstat(join(owned,".import.lock")),{code:"ENOENT"});
        assert.deepEqual(projects,["__graph-project-sdk","__graph-project-sdk"]);
    `;
    await run(process.execPath, ["--input-type=module", "-e", probe, project, c.dir]);
    assert.equal(c.state.loads.length, 0);
});

test("native project starts the dataset component and resumes its original directory without Node", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX component processes");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-prepare-component-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    await writeRegisteredGraphProfile(join(dir, "go-profile.json"));
    const project = join(dir, "project.json"),
        out = join(dir, "work"),
        capture = join(dir, "prepare-args");
    await writeFile(project, await readFile("examples/graph-project.json"));
    await writeFile(
        join(dir, "python3"),
        '#!/bin/sh\nprintf "%s\\n" "$@" > "$CAPTURE"\necho interrupted-dataset-fixture >&2\nexit 17\n',
        { mode: 0o700 },
    );
    const env = {
        ...process.env,
        NODE_OPTIONS: "",
        NODE_USE_ENV_PROXY: "",
        HGBENCH_NODE: join(dir, "no-node"),
        PATH: dir,
        CAPTURE: capture,
    };
    for (const resume of [false, true]) {
        if (resume) await mkdir(join(out, "dataset"));
        await assert.rejects(
            run(controllerPath, ["graph", "benchmark", project, "--out", out, ...(resume ? ["--resume"] : [])], {
                env,
            }),
            (e) => e.code === 6 && JSON.parse(e.stdout).error.message.includes("interrupted-dataset-fixture"),
        );
        const [script, ...args] = (await readFile(capture, "utf8")).trimEnd().split("\n");
        assert.match(script, /tools\/graph-dataset\.py$/);
        assert.deepEqual(args, ["--out", join(out, "dataset"), "--scale", "1", ...(resume ? ["--resume"] : [])]);
        for (const name of [".import.lock", "import", "quick", "standard", "project-result.json"])
            await assert.rejects(lstat(join(out, name)), { code: "ENOENT" });
    }
});

test(
    "public project -> import -> Go quick/standard -> per-case SVG and idempotent completed resume",
    { timeout: 360000 },
    async (t) => {
        const binary = process.env.HGBENCH_GO_BINARY;
        if (!binary) return t.skip("Set HGBENCH_GO_BINARY to a current native runner");
        const c = await fixture(t),
            profile = join(c.dir, "go.json"),
            project = join(c.dir, "project.json");
        const httpSettings = await read("examples/http-suite-functional.json");
        Object.assign(httpSettings, {
            endpoint: c.origin + "/gremlin",
            requestTimeoutMs: 1000,
            drainMs: 1000,
            maxRequestsPerPhase: 1000000,
        });
        await c.write(join(c.dir, "http-settings.json"), httpSettings);
        await generateHttpProfile(join(c.dir, "http-settings.json"), join(c.dir, "http.json"), false);
        await registerHttpGo(join(c.dir, "http.json"), binary, profile, {
            gomaxprocs: 2,
            cpuQuotaCores: 2,
            maxRssBytes: 1073741824,
        });
        await c.write(join(c.dir, "windows.json"), {
            concurrency: [1],
            exploreWarmupMs: 0,
            exploreDurationMs: 100,
            confirmWarmupMs: 0,
            confirmDurationMs: 100,
            confirmRepeats: 1,
        });
        const configuration = {
            schemaVersion: 1,
            kind: "graph-benchmark-project",
            dataset: c.data,
            profile,
            settings: "windows.json",
            loader: { batchSize: 17, batchThreads: 3 },
            graphUrl: c.graphUrl,
            traversalSource: c.traversalSource,
            loaderHome: c.home,
        };
        assert.equal(graphProjectSchema.parse(configuration).scaleFactor, 1);
        await c.write(project, configuration);
        const options = { out: join(c.dir, "project-run"), root: join(c.dir, "tasks"), budgetMs: 300000 };
        const dry = await runGraphProject(project, { ...options, dryRun: true });
        assert.equal(dry.scaleFactor, 1);
        assert.equal(c.state.loads.length, 0);
        const cliArgs = [
            "--root",
            options.root,
            "graph",
            "benchmark",
            project,
            "--out",
            options.out,
            "--budget-ms",
            String(options.budgetMs),
        ];
        const invoke = (extra) =>
            run(process.execPath, ["dist/cli.js", ...cliArgs, ...extra], { maxBuffer: 16 * 1024 ** 2 });
        assert.deepEqual(JSON.parse((await invoke(["--dry-run"])).stdout).data, dry);
        const direct = (args) =>
            run(controllerPath, args, { env: { ...process.env, HGBENCH_NODE: join(c.dir, "no-node") } });
        const preview = await direct([...cliArgs, "--dry-run"]);
        assert.equal(preview.stdout, (await invoke(["--dry-run"])).stdout);
        for (const scaleFactor of [1, 10, 100]) {
            await c.write(project, { ...configuration, profile: "go.json", scaleFactor, dataset: undefined });
            const output = await direct([...cliArgs, "--preset", "quick", "--dry-run"]);
            assert.deepEqual(JSON.parse(output.stdout).data, {
                ...dry,
                scaleFactor,
                preset: "quick",
                dataset: join(options.out, "dataset"),
                stages: ["prepare-dataset", "import-by-acknowledgements", "prepare-graph-profile", "quick"],
            });
        }
        await c.write(project, configuration);
        await assert.rejects(
            direct([...cliArgs, "--budget-ms", "9", "--dry-run"]),
            (err) => err.code === 2 && JSON.parse(err.stdout).error.code === "GRAPH_PROJECT_BUDGET",
        );
        await assert.rejects(lstat(options.out), { code: "ENOENT" });
        const shim = join(c.dir, "graph-workload-node");
        const dispatches = join(c.dir, "measurement-adapters.txt");
        await writeFile(
            shim,
            '#!/bin/sh\ncase "$2" in --project-adapter) exit 92;; --throughput-adapter) echo measure >> "$DISPATCHES";; esac\nexec "$NODE" "$@"\n',
            { mode: 0o700 },
        );
        const stock = { ...process.env, NODE_OPTIONS: "", NODE_USE_ENV_PROXY: "" };
        const native = process.env.HGBENCH_TEST_NO_NODE === "1";
        const result = JSON.parse(
            (
                await run(controllerPath, cliArgs, {
                    env: native
                        ? { ...stock, HGBENCH_NODE: join(c.dir, "missing-node") }
                        : { ...stock, HGBENCH_NODE: shim, NODE: process.execPath, DISPATCHES: dispatches },
                    maxBuffer: 16 * 1024 ** 2,
                })
            ).stdout,
        ).data;
        if (native) await assert.rejects(lstat(dispatches), { code: "ENOENT" });
        else assert.equal(await readFile(dispatches, "utf8"), "measure\nmeasure\n");
        assert.equal(result.status, "completed");
        assert.equal(result.reports.length, 2);
        assert.equal(await readFile(join(options.out, "project-result.json"), "utf8"), JSON.stringify(result) + "\n");
        assert.equal((await lstat(result.imported.snapshot)).isFile(), true);
        const quickPlan = await read(join(options.out, "quick", "plan.json"));
        const standardPlan = await read(join(options.out, "standard", "plan.json"));
        assert.ok(result.imported.budgetMs < options.budgetMs);
        assert.ok(quickPlan.budgetMs < result.imported.budgetMs);
        assert.ok(standardPlan.budgetMs < quickPlan.budgetMs);
        const binding = await read(join(options.out, "import", "loader.json"));
        assert.equal(binding.batchSize, 17);
        assert.equal(binding.batchThreads, 3);
        for (const report of result.reports) {
            assert.equal(report.status, "completed", JSON.stringify(report.failure));
            const data = await read(report.reportJson);
            assert.equal(data.track, "graph");
            assert.equal(data.cases.length, 5);
            assert.match(await readFile(report.reportHtml, "utf8"), /图查询 SF1/);
            assert.ok((await readdir(join(report.directory, "report/charts"))).some((n) => n.endsWith(".svg")));
        }
        const writes = c.state.loads.length,
            queries = c.state.queries;
        const identityFile = join(options.out, "project.json");
        const identity = await read(identityFile);
        const historical = JSON.stringify(Object.fromEntries(Object.entries(identity).reverse()), null, 2);
        await writeFile(identityFile, historical);
        const resumed = await runGraphProject(project, { ...options, resume: true });
        const nativeResume = JSON.parse(
            (
                await run(controllerPath, [...cliArgs, "--resume"], {
                    env: { ...stock, HGBENCH_NODE: join(c.dir, "missing-node") },
                    maxBuffer: 16 * 1024 ** 2,
                })
            ).stdout,
        ).data;
        assert.deepEqual(nativeResume.reports, resumed.reports);
        assert.deepEqual(await read(join(options.out, "project-result.json")), nativeResume);
        assert(resumed.reports.every((r) => r.reused === true));
        const resultFile = join(options.out, "project-result.json");
        assert.equal(await readFile(resultFile, "utf8"), JSON.stringify(nativeResume) + "\n");
        const quickState = join(options.out, "quick/state.json");
        const saved = await read(quickState);
        for (const change of [{ status: "partial" }, { inputSha256: "0".repeat(64) }]) {
            await c.write(quickState, { ...saved, ...change });
            await assert.rejects(runGraphProject(project, { ...options, resume: true }), {
                code: "GRAPH_MEASUREMENT_EXISTS",
                exitCode: 4,
            });
            assert.equal(await readFile(resultFile, "utf8"), JSON.stringify(nativeResume) + "\n");
        }
        await c.write(quickState, saved);
        assert.equal(await readFile(identityFile, "utf8"), historical);
        await c.write(identityFile, { ...identity, profile: "0".repeat(64) });
        await assert.rejects(
            invoke(["--resume"]),
            (e) => e.code === 2 && JSON.parse(e.stdout).error.code === "GRAPH_PROJECT_CHANGED",
        );
        assert.equal(c.state.loads.length, writes);
        assert.equal(c.state.queries, queries);

        // Resume the boundary after quick, before standard has been dispatched.
        // Keep the original standard evidence and prove its IDs are never reused.
        await c.write(identityFile, identity);
        const oldStandard = join(options.out, "first-standard");
        await rename(join(options.out, "standard"), oldStandard);
        const previous = await read(join(oldStandard, "state.json"));
        const sdk = `
            import assert from "node:assert/strict";
            import cp from "node:child_process";
            import {syncBuiltinESMExports} from "node:module";
            const spawn=cp.spawn, controllers=[];
            cp.spawn=function(program,args,...rest){
                if(args?.[0]?.startsWith("__")) controllers.push(args[0]);
                return spawn.call(this,program,args,...rest);
            };
            syncBuiltinESMExports();
            const {runGraphProject}=await import("./dist/graph-project.js");
            const [project,out,root]=process.argv.slice(1);
            const result=await runGraphProject(project,{out,root,budgetMs:300000,resume:true});
            assert.equal(result.status,"completed");
            assert.equal(result.reports[0].reused,true);
            assert.equal(result.reports[1].reused,undefined);
            assert.equal(controllers.filter(x=>x==="__graph-project-sdk").length,1);
            assert(!controllers.some(x=>["__throughput-sdk","__throughput-progress","__graph-project-schedule"].includes(x)),controllers.join(","));
        `;
        await run(process.execPath, ["--input-type=module", "-e", sdk, project, options.out, options.root]);
        const next = await read(join(options.out, "standard/state.json"));
        assert.equal(next.stages.filter((s) => s.stage === "exploration").length, 5);
        assert.equal(next.stages.filter((s) => s.stage === "confirmation").length, 5);
        assert(next.stages.every((s) => s.taskId && !previous.stages.some((p) => p.taskId === s.taskId)));
        assert.deepEqual(await read(join(oldStandard, "state.json")), previous);
        assert.equal(c.state.loads.length, writes);
    },
);

test(
    "native graph project cancellation and controller loss release both leases before any write",
    { timeout: 60000 },
    async (t) => {
        if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX process signals");
        const binary = process.env.HGBENCH_GO_BINARY;
        if (!binary) return t.skip("Set HGBENCH_GO_BINARY to the native runner");
        const c = await fixture(t);
        const source = join(c.dir, "http.json"),
            profile = join(c.dir, "go.json");
        await generateHttpProfile("examples/http-suite-functional.json", source, false);
        await registerHttpGo(source, binary, profile, { gomaxprocs: 2, cpuQuotaCores: 2, maxRssBytes: 1073741824 });
        const server = http.createServer();
        await new Promise((r) => server.listen(0, "127.0.0.1", r));
        t.after(
            () =>
                new Promise((r) => {
                    server.closeAllConnections();
                    server.close(r);
                }),
        );
        const file = join(c.dir, "config.json");
        await c.write(file, {
            schemaVersion: 1,
            kind: "graph-benchmark-project",
            dataset: c.data,
            profile,
            graphUrl: "http://127.0.0.1:" + server.address().port + "/graphs/bench",
            traversalSource: "g",
            loaderHome: c.home,
        });
        const env = { ...process.env, NODE_OPTIONS: "", NODE_USE_ENV_PROXY: "", HGBENCH_NODE: join(c.dir, "no-node") };
        for (const signal of ["SIGTERM", "SIGKILL"]) {
            const out = join(c.dir, signal);
            const request = once(server, "request", { signal: AbortSignal.timeout(15000) });
            const command = run(controllerPath, ["graph", "benchmark", file, "--out", out], { env });
            const finished = command.then(
                () => {
                    throw new Error("Interrupted project succeeded");
                },
                (e) => e,
            );
            const [req, res] = await Promise.race([
                request,
                finished.then((e) => {
                    throw e;
                }),
            ]);
            const body = [];
            for await (const chunk of req) body.push(chunk);
            assert.match(JSON.parse(Buffer.concat(body)).gremlin, /hgbench-empty-v1/);
            // The native project worker owns the outer workspace. A separate Go
            // importer must own the inner lease while its request is in flight.
            const projectOwner = await read(join(out, ".import.lock"));
            const importOwner = await read(join(out, "import", ".import.lock"));
            assert.ok(Number.isSafeInteger(importOwner.pid));
            assert.notEqual(importOwner.pid, projectOwner.pid);
            const closed = once(res, "close", { signal: AbortSignal.timeout(10000) });
            assert.equal(command.child.kill(signal), true);
            const failed = await finished;
            if (signal === "SIGTERM") {
                assert.equal(failed.code, 6);
                assert.match(JSON.parse(failed.stdout).error.message, /aborted/i);
            } else assert.equal(failed.signal, signal);
            await closed;
            for (const dir of [out, join(out, "import")]) {
                const lock = join(dir, ".import.lock");
                const until = Date.now() + 10000;
                while (
                    await lstat(lock).then(
                        () => true,
                        (e) => {
                            if (e.code === "ENOENT") return false;
                            throw e;
                        },
                    )
                ) {
                    if (Date.now() > until) assert.fail("Project retained " + lock);
                    await delay(25);
                }
            }
            const state = await read(join(out, "import/state.json"));
            assert.equal(state.completedShards, 0);
            for (const path of ["quick", "standard", "project-result.json"])
                await assert.rejects(lstat(join(out, path)), { code: "ENOENT" });
        }
    },
);

test("graph status shares bounded reads and preserves historical SDK and CLI JSON semantics", async (t) => {
    const dir = await mkdtemp(join(tmpdir(), "hgbench-graph-status-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const state = join(dir, "state.json");
    await mkdir(join(dir, "quick"));
    await writeFile(join(dir, "quick/state.json"), '"old-state"');
    await writeFile(
        state,
        '{"status":"old","scaleFactor":null,"identity":{"scaleFactor":1},"current":-0,"failure":null,"coverage":{"b":1e999,"99":2,"1":3}}',
    );
    const status = await graphStatus(dir);
    const projected = status.states["state.json"];
    assert.equal(projected.scaleFactor, 1);
    assert.ok(Object.is(projected.currentShard, -0));
    assert.equal(projected.coverage.b, Infinity);
    assert.equal(projected.failure, null);
    assert.deepEqual(Object.keys(projected), [
        "kind",
        "stage",
        "status",
        "scaleFactor",
        "completedShards",
        "currentShard",
        "coverage",
        "activeTask",
        "failure",
        "incomplete",
    ]);
    assert.deepEqual(Object.keys(status.states["quick/state.json"]), Object.keys(projected));
    const args = ["graph", "status", dir];
    const env = { ...process.env, HGBENCH_NODE: join(dir, "no-node") };
    for (const format of ["json", "text"]) {
        const { stdout } = await run(controllerPath, ["--output", format, ...args], { env });
        const expected = { schemaVersion: 1, ok: true, command: "graph.status", data: status, nextActions: [] };
        assert.equal(stdout, JSON.stringify(expected, null, format === "text" ? 2 : undefined) + "\n");
    }
    const unicode = String.raw`{"stage":"\uD800\uD800\uDC00\\udfff","coverage":{"\uD800":1,"\uD801":2,"0":0,"\ud800":3}}`;
    await writeFile(state, unicode);
    const selected = JSON.parse(unicode);
    assert.deepEqual((await graphStatus(dir)).states["state.json"].coverage, selected.coverage);
    const { stdout } = await run(controllerPath, args, { env });
    assert.ok(stdout.includes(JSON.stringify(selected)));
    // The historical SDK accepts deeply nested, unselected state extensions.
    await writeFile(state, '{"extension":' + "[".repeat(10050) + "0" + "]".repeat(10050) + ',"stage":"loading"}');
    assert.equal((await graphStatus(dir)).states["state.json"].stage, "loading");
    assert.equal(JSON.parse((await run(controllerPath, args)).stdout).data.states["state.json"].stage, "loading");
    for (const [text, type] of [
        ["null", TypeError],
        ["{broken", SyntaxError],
    ]) {
        await writeFile(state, text);
        let message;
        try {
            JSON.parse(text).kind;
        } catch (error) {
            message = error.message;
        }
        assert.ok(message);
        await assert.rejects(graphStatus(dir), (error) => error instanceof type && error.message === message);
        await assert.rejects(
            run(controllerPath, args),
            (error) => error.code === 6 && JSON.parse(error.stdout).error.message === type.name + ": " + message,
        );
    }
    await rm(state);
    await writeFile(state, " ".repeat(8 * 1024 ** 2 + 1));
    await assert.rejects(graphStatus(dir), { code: "GRAPH_STATUS" });
    if (process.platform !== "win32")
        await assert.rejects(graphStatus(state), { code: "ENOTDIR", path: join(state, "prepare-state.json") });
});
