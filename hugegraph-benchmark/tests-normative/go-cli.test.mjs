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
import { execFileSync, spawn, spawnSync } from "node:child_process";
import { realpath, mkdtemp, mkdir, readFile, rm, symlink, copyFile, writeFile, chmod, readdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";
import { once } from "node:events";
const native = resolve(
    "dist/native",
    process.platform + "-" + process.arch,
    process.platform === "win32" ? "hgbench.exe" : "hgbench",
);
function compare(args) {
    const expected = spawnSync(process.execPath, ["dist/legacy-cli.js", ...args], {
        encoding: "utf8",
        maxBuffer: 4 << 20,
    });
    const actual = spawnSync(native, args, {
        encoding: "utf8",
        maxBuffer: 4 << 20,
        env: { ...process.env, HGBENCH_NODE: "/unavailable-node" },
    });
    assert.equal(actual.status, expected.status, actual.stderr);
    if (args.includes("--help") || (args.includes("help") && actual.status === 0))
        assert.equal(actual.stdout, expected.stdout);
    else assert.deepEqual(JSON.parse(actual.stdout), JSON.parse(expected.stdout));
}

test("embedded command grammar preserves the compatibility parser's command order, help and defaults", async () => {
    const { loadProgram } = await import("../dist/command-registry.js");
    const { TOOL_VERSION } = await import("../dist/contracts.js");
    const grammar = JSON.parse(
        execFileSync(native, ["__command-grammar"], {
            env: { ...process.env, PATH: "", HGBENCH_NODE: "/unavailable-node" },
            maxBuffer: 4 * 1024 * 1024,
        }),
    );
    const program = loadProgram(TOOL_VERSION);
    const seen = [];
    const visit = (cmd, path, tree) => {
        assert.equal(tree.name, cmd.name());
        assert.deepEqual(
            tree.commands.map((c) => c.name),
            cmd.commands.map((c) => c.name()),
        );
        let help = "";
        cmd.configureOutput({
            writeOut: (part) => {
                help += part;
            },
        });
        cmd.outputHelp();
        assert.equal(grammar.help[path], help, path);
        if (grammar.routes[path]) {
            seen.push(path);
            const route = grammar.routes[path];
            assert.deepEqual(route.defaults, Object.entries(cmd.opts()), path);
            assert.deepEqual(
                route.requiredOptions,
                cmd.options.filter((o) => o.mandatory && o.defaultValue === undefined).map((o) => o.long),
                path,
            );
            for (const opt of cmd.options) {
                assert.equal(route.options[opt.long].key, opt.attributeName());
                assert.deepEqual(route.options[opt.long].choices, opt.argChoices);
            }
        }
        cmd.commands.forEach((child, i) =>
            visit(child, [path, child.name()].filter(Boolean).join(" "), tree.commands[i]),
        );
    };
    visit(program, "", grammar.tree);
    assert.deepEqual(seen.sort(), Object.keys(grammar.routes).sort());
});

test("absent benchmark inputs and invalid report bounds return the same published CLI errors without Node", async (t) => {
    if (process.platform === "win32") return t.skip("Unix workflow commands");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-absent-input-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const missing = join(dir, "missing"),
        out = join(dir, "out");
    for (const args of [
        ["benchmark", "exchange", missing],
        ["benchmark", "checkpoint", missing],
        ["benchmark", "loader-run", missing, "--out", out],
        ["http", "preset", "verify", missing],
        ["http", "preset", "report", missing, "--plan", missing, "--out", out],
        ["http", "capacity", "verify", missing],
        ["http", "comparison", "prepare", missing, "--plan", missing, "--out", out],
        [
            "http",
            "capacity",
            "report",
            missing,
            "--plan",
            missing,
            "--out",
            out,
            "--timeout-ms",
            "1.5",
            "--max-bytes",
            "1",
        ],
        [
            "http",
            "capacity",
            "confirmation",
            "report",
            missing,
            "--plan",
            missing,
            "--out",
            out,
            "--timeout-ms",
            "Infinity",
            "--max-bytes",
            "1e20",
        ],
    ])
        compare(args);
});

test("native CLI usage preserves error order, suggestions, and help without a JS parser", async (t) => {
    const cwd = await mkdtemp(join(tmpdir(), "hgbench-cli-usage-"));
    t.after(() => rm(cwd, { recursive: true, force: true }));
    const legacy = resolve("dist/legacy-cli.js");
    for (const args of [
        ["graph", "run"],
        ["graph", "run", "--out"],
        ["graph", "run", "--out", "new"],
        ["graph", "run", "a", "b", "--out", "new"],
        ["graph", "run", "--out", "--help"],
        ["graph", "run", "--wrong"],
        ["graph", "run", "--out", "x", "--presett"],
        ["graph", "hepl"],
        ["unknown😀"],
        ["schema", "a", "b"],
        ["--output", "table"],
        ["--root"],
        ["graph", "benchmark", "--help", "--preset", "bad"],
        ["task", "events", "--after-cursor", "1_0"],
        ["http", "calibration", "windows", "--window-ms", "01"],
        ["wait", "--timeout-ms", "60001"],
        ["graph", "run", "arg", "--help"],
        ["graph", "--help", "run"],
        ["--help", "graph"],
        ["--output", "bad", "--version"],
        ["--version", "--output", "bad"],
        ["graph", "run", "--out", "--version"],
    ]) {
        const expected = spawnSync(process.execPath, [legacy, ...args], { cwd, encoding: "utf8" });
        const actual = spawnSync(native, args, {
            cwd,
            encoding: "utf8",
            env: { ...process.env, PATH: "/missing-hgbench-node", HGBENCH_NODE: "/missing-hgbench-node" },
        });
        assert.deepEqual(
            [actual.status, actual.stdout, actual.stderr],
            [expected.status, expected.stdout, expected.stderr],
            args.join(" "),
        );
    }
    for (const limit of ["0x2", "2e0", "2.0", "\ufeff2"]) {
        const args = ["task", "list", "--limit", limit];
        const runList = (exe, argv) => {
            const r = spawnSync(exe, argv, {
                cwd,
                encoding: "utf8",
                env: { ...process.env, HGBENCH_NODE: "/missing-hgbench-node" },
            });
            assert.equal(r.status, 0, r.stderr);
            const doc = JSON.parse(r.stdout);
            assert(Number.isFinite(Date.parse(doc.data.observedAt)));
            delete doc.data.observedAt;
            return doc;
        };
        assert.deepEqual(runList(native, args), runList(process.execPath, [legacy, ...args]));
    }
});
test("native discovery and historical status work without launching Node", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-go-status-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    await mkdir(join(root, "quick"));
    await writeFile(
        join(root, "quick/state.json"),
        JSON.stringify({
            status: "partial",
            failure: null,
            identity: { scaleFactor: 1 },
            current: { shard: 1 },
            incomplete: [{ caseId: "shortest" }],
        }),
    );
    for (const args of [
        [],
        ["--help"],
        ["help", "graph"],
        ["benchmark", "list"],
        ["benchmark", "spec"],
        ["benchmark", "spec", "--require-release"],
        ["benchmark", "questions", "--id", "IC14"],
        ["schema", "ldbc-answer-scorecard"],
        ["benchmark", "show", "hgbench-graph-query-v0.1"],
        ["benchmark", "show", "hgbench-snb-interactive-v1-sf100"],
        ["benchmark", "show", "controller-fixture-v1"],
        ["benchmark", "show", "hgbench-http-serving-v0.1"],
        ["benchmark", "show", "unknown"],
        ["http", "help", "throughput"],
        ["graph", "dataset"],
        ["version"],
        ["http", "comparison", "report", "--help"],
        ["schema", "commands"],
        ["schema", "command:graph.dataset.import"],
        ["schema", "graph-import-snapshot"],
        ["docs", "list"],
        ["graph", "describe"],
        ["http", "throughput", "describe"],
        ["docs", "read", "quickstart"],
        ["docs", "read", "invalid"],
        ["--output", "text", "graph", "status", root],
        ["graph", "status", join(root, "none")],
    ])
        compare(args);
    if (process.platform !== "win32") {
        await symlink(join(root, "quick/state.json"), join(root, "state.json"));
        compare(["graph", "status", root]);
    }
    const output = execFileSync(process.execPath, ["dist/cli.js", "--version"], { encoding: "utf8" });
    assert.equal(
        output.trim(),
        JSON.parse(execFileSync(process.execPath, ["dist/legacy-cli.js", "version"], { encoding: "utf8" })).data
            .version,
    );
});

test("detached native worker accepts an existing JS-frozen plan without a Node adapter", async (t) => {
    if (process.platform === "win32") return t.skip("Component tasks require Linux or macOS");
    const root = await mkdtemp(join(tmpdir(), "hgbench-go-worker-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const script = join(root, "check.mjs");
    await writeFile(script, "console.log(process.argv[2])");
    const arg = "<>& · 😀" + String.fromCharCode(0x2028, 0x2029) + "\\u2028";
    const { freezeTaskPlanV1 } = await import("../dist/tasks.js");
    const f = await freezeTaskPlanV1({
        schemaVersion: 1,
        kind: "component-task",
        name: "unicode",
        command: [process.execPath, script, arg],
        cwd: root,
        trackedFiles: [script],
        effect: "read-only",
        timeoutMs: 3000,
        terminateGraceMs: 2000,
        maxLogBytes: 1048576,
    });
    const id = "task-0123456789abcdef",
        dir = join(root, "tasks", id);
    await mkdir(dir, { recursive: true });
    const token = "cfd75714-f2ef-4789-9cde-301946a744f4";
    const state = {
        schemaVersion: 1,
        taskId: id,
        planDigest: f.digest,
        phase: "queued",
        state: "queued",
        createdAt: new Date().toISOString(),
        updatedAt: new Date().toISOString(),
        dispatched: false,
        effect: "none",
        processExitCode: null,
        error: null,
    };
    for (const [name, value] of Object.entries({
        "controller.json": [],
        "plan.json": f,
        "state.json": state,
        "launch.json": { token },
    }))
        await writeFile(join(dir, name), JSON.stringify(value));
    execFileSync(native, ["__task-worker", root, id, token], {
        env: { ...process.env, HGBENCH_NODE: "/unavailable-node" },
    });
    assert.equal(JSON.parse(await readFile(join(dir, "state.json"))).state, "completed");
    assert.equal(await readFile(join(dir, "stdout.log"), "utf8"), arg + "\n");
    for (const command of ["status", "wait", "cancel"]) compare(["--root", root, "task", command, "--id", id]);
});

test("Go task plan produces the same transferable bytes and digest as the published CLI", async (t) => {
    if (process.platform === "win32") return t.skip("Native component planning uses Unix executable lookup");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-go-freeze-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const fixture = join(dir, "input.json");
    const paths = ["😀.txt", "\uE000.txt", "a&b.txt"];
    for (const path of paths) await writeFile(join(dir, path), "x");
    await writeFile(
        fixture,
        JSON.stringify({
            schemaVersion: 1,
            kind: "component-task",
            name: "freeze",
            command: [process.execPath, "<&>", String.fromCharCode(0x2028)],
            cwd: ".",
            trackedFiles: [...paths, paths[0]],
            effect: "read-only",
            timeoutMs: 2000,
        }),
    );
    const out = join(dir, "plan.json");
    const args = ["task", "plan", fixture, "--out", out];
    const { freezeTaskPlanV1 } = await import("../dist/tasks.js");
    const { taskPlanSchema } = await import("../dist/task-contracts.js");
    const old = Buffer.from(
        JSON.stringify(
            await freezeTaskPlanV1(taskPlanSchema.parse(JSON.parse(await readFile(fixture))), dir),
            null,
            2,
        ) + "\n",
    );
    execFileSync(native, args, { env: { ...process.env, HGBENCH_NODE: "/unavailable-node" } });
    assert.deepEqual(await readFile(out), old);
});

test("native plan, concurrent submit and wait execute a component once without Node", async (t) => {
    if (process.platform === "win32") return t.skip("Component tasks require Linux or macOS");
    const { execFile } = await import("node:child_process");
    const { promisify } = await import("node:util");
    const invoke = promisify(execFile);
    const root = await mkdtemp(join(tmpdir(), "hgbench-native-submit-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const env = { ...process.env, HGBENCH_NODE: "/unavailable-node" };
    async function call(args) {
        return JSON.parse((await invoke(native, ["--root", root, ...args], { env })).stdout).data;
    }
    await writeFile(join(root, "component.sh"), "echo once >> calls\n");
    await writeFile(
        join(root, "source.json"),
        JSON.stringify({
            schemaVersion: 1,
            kind: "component-task",
            name: "once",
            command: ["/bin/sh", "component.sh"],
            cwd: ".",
            trackedFiles: ["component.sh"],
            effect: "filesystem",
            timeoutMs: 3000,
        }),
    );
    const plan = join(root, "frozen.json");
    await call(["task", "plan", join(root, "source.json"), "--out", plan]);
    const args = ["task", "run", "--plan", plan, "--request-id", "native-same", "--detach"];
    const [a, b] = await Promise.all([call(args), call(args)]);
    assert.equal(a.taskId, b.taskId);
    assert.notEqual(a.reused, b.reused);
    assert.equal((await call(["task", "wait", "--id", a.taskId, "--timeout-ms", "5000"])).state, "completed");
    assert.equal(await readFile(join(root, "calls"), "utf8"), "once\n");
    assert.equal((await call(["task", "status", "--request-id", "native-same"])).taskId, a.taskId);
    await call(["task", "run", "--plan", plan, "--request-id", "second-task"]);
    const list = ["--root", root, "task", "list", "--limit", "1"];
    const oldPage = (args) =>
        JSON.parse(execFileSync(process.execPath, ["dist/legacy-cli.js", ...args], { encoding: "utf8" })).data;
    const newPage = await call(["task", "list", "--limit", "1"]);
    const original = oldPage(list);
    assert.equal(newPage.nextCursor, original.nextCursor);
    assert.deepEqual(newPage.items, original.items);
    assert.deepEqual(
        (await call(["task", "list", "--limit", "1", "--cursor", original.nextCursor])).items,
        oldPage([...list, "--cursor", newPage.nextCursor]).items,
    );
    for (const cmd of ["logs", "events", "artifacts"]) compare(["--root", root, "task", cmd, "--id", a.taskId]);
    compare(["--root", root, "task", "wait", "--id", a.taskId, "--after-cursor", "1", "--timeout-ms", "0"]);
});

test(
    "a foreground workflow can be interrupted before the workload adapter sends ready",
    { timeout: 15000 },
    async (t) => {
        if (process.platform === "win32") return t.skip("Unix process signals");
        const dir = await mkdtemp(join(tmpdir(), "hgbench-startup-cancel-"));
        t.after(() => rm(dir, { recursive: true, force: true }));
        const adapter = join(dir, "pending");
        await writeFile(
            adapter,
            `#!/usr/bin/env node
process.stderr.write(String(process.pid)+"\\n");
setInterval(()=>{},1000);
`,
            { mode: 0o700 },
        );
        const child = spawn(native, ["graph", "run", "unused.json", "--out", join(dir, "unused")], {
            env: { ...process.env, HGBENCH_NODE: adapter },
        });
        const exit = once(child, "close");
        const output = [];
        child.stdout.on("data", (chunk) => output.push(chunk));
        let pid;
        try {
            const [notice] = await Promise.race([
                once(child.stderr, "data", { signal: AbortSignal.timeout(5000) }),
                exit.then(([code, signal]) => {
                    throw new Error(`Controller exited before adapter startup: ${code ?? signal}`);
                }),
            ]);
            assert.match(notice.toString(), /^\d+\n$/);
            pid = Number(notice);
            const stopped = once(child, "close", { signal: AbortSignal.timeout(2000) });
            assert.equal(child.kill("SIGTERM"), true);
            const [code] = await stopped;
            assert.equal(code, 6);
            assert.match(JSON.parse(Buffer.concat(output)).error.message, /signal: terminated/);
            assert.throws(() => process.kill(pid, 0), { code: "ESRCH" });
        } finally {
            if (child.exitCode === null && child.signalCode === null) {
                if (pid) {
                    try {
                        process.kill(pid, "SIGKILL");
                    } catch (e) {
                        if (e.code !== "ESRCH") throw e;
                    }
                }
                child.kill("SIGKILL");
            }
            await exit;
        }
    },
);

test("Go previews both throughput tracks with only driver facts available", async (t) => {
    if (process.platform === "win32") return t.skip("native POSIX workflow");
    const { generateHttpProfile } = await import("../dist/http-suite.js");
    const { prepareGraphProfile } = await import("../dist/graph.js");
    const { runHttpThroughput } = await import("../dist/http-throughput.js");
    const { fixture, writeRegisteredGraphProfile } = await import("./graph-project.fixture.mjs");
    const f = await fixture(t);
    const dir = await mkdtemp(join(tmpdir(), "hgbench-preview-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const bin = join(dir, "dist/native", process.platform + "-" + process.arch);
    await mkdir(bin, { recursive: true });
    const cli = join(bin, "hgbench");
    await copyFile(native, cli);
    for (const path of ["components", "benchmarks", "dist/command-catalog.json", "dist/io.js", "package.json"])
        await symlink(resolve(path), join(dir, path));
    await copyFile(resolve("dist/throughput-plan-source.js"), join(dir, "dist/throughput-plan-source.js"));
    const http = join(dir, "http.json"),
        graph = join(dir, "graph.json"),
        registered = join(dir, "go.json");
    await generateHttpProfile("examples/http-suite-functional.json", http, false);
    await writeRegisteredGraphProfile(registered);
    await prepareGraphProfile(join(f.data, "reference.json"), registered, {
        out: graph,
        graphUrl: "http://127.0.0.1:1/graphs/sample",
        traversalSource: "__g_sample",
    });
    const settings = join(dir, "settings.json"),
        root = join(dir, "store"),
        out = join(dir, "out");
    await writeFile(settings, JSON.stringify({ concurrency: [1, 3], confirmNeighbors: false, exploreWarmupMs: 0 }));
    const env = { ...process.env, HGBENCH_NODE: process.execPath, NODE_OPTIONS: "" };
    for (const [track, file, command] of [
        ["http", http, ["http", "throughput"]],
        ["graph", graph, ["graph"]],
    ]) {
        for (const [preset, calibrationOnly] of [
            ["quick", false],
            ["standard", true],
            ["standard", false],
        ]) {
            const options = {
                track,
                preset,
                root,
                out,
                dryRun: true,
                calibrationOnly,
                refreshCalibration: true,
                ...(preset === "quick" ? { settings } : {}),
            };
            const args = [
                "--root",
                root,
                ...command,
                calibrationOnly ? "calibrate" : "run",
                file,
                "--preset",
                preset,
                "--out",
                out,
                "--refresh-calibration",
                "--dry-run",
            ];
            if (options.settings) args.push("--settings", settings);
            const actual = JSON.parse(execFileSync(cli, args, { env })).data;
            const expected = await runHttpThroughput(file, options);
            assert.equal(JSON.stringify(actual), JSON.stringify(expected));
        }
    }
    for (const path of [root, out]) await assert.rejects(realpath(path), { code: "ENOENT" });
});

test("the foreground CLI plans a live throughput attempt before reserving it", async (t) => {
    if (process.platform === "win32") return t.skip("native POSIX workflow");
    const { generateHttpProfile } = await import("../dist/http-suite.js");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-live-plan-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = join(dir, "profile.json"),
        settings = join(dir, "settings.json"),
        root = join(dir, "store"),
        hook = join(dir, "guard.cjs");
    await generateHttpProfile("examples/http-suite-functional.json", file, false);
    await writeFile(settings, JSON.stringify({ concurrency: [4, 1] }));
    await writeFile(
        hook,
        `const cp = require("node:child_process");
const spawn = cp.spawn;
cp.spawn = function (file, args, ...rest) {
    if (args?.[0] === "__throughput-plan") throw Error("nested planner was launched");
    return spawn.call(this, file, args, ...rest);
};
require("node:module").syncBuiltinESMExports();`,
    );
    const env = { ...process.env, HGBENCH_NODE: process.execPath, NODE_OPTIONS: "--require=" + JSON.stringify(hook) };
    for (const [args, code] of [
        [["run", file, "--preset", "quick"], "THROUGHPUT_EXISTS"],
        [["calibrate", file, "--preset", "standard"], "THROUGHPUT_EXISTS"],
        [["run", file, "--settings", settings], "INTERNAL_ERROR"],
        [["run", file, "--budget-ms", "0"], "THROUGHPUT_BUDGET"],
    ]) {
        const result = spawnSync(native, ["--root", root, "http", "throughput", ...args, "--out", dir], { env });
        const reply = JSON.parse(result.stdout);
        assert.equal(result.status, code === "INTERNAL_ERROR" ? 6 : 2, JSON.stringify(reply));
        assert.equal(reply.error.code, code, JSON.stringify(reply));
        if (code === "INTERNAL_ERROR") assert.match(reply.error.message, /Concurrency must be strictly increasing/);
    }
    await assert.rejects(realpath(root), { code: "ENOENT" });
    await assert.rejects(realpath(join(dir, "state.json")), { code: "ENOENT" });
});

test("the SDK uses one Go workload worker and preserves source exception types", async (t) => {
    const { generateHttpProfile } = await import("../dist/http-suite.js");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-sdk-worker-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = join(dir, "profile.json"),
        invalid = join(dir, "invalid-settings.json");
    await generateHttpProfile("examples/http-suite-functional.json", file, false);
    await writeFile(invalid, JSON.stringify({ concurrency: [2, 1] }));
    const probe = `
        import cp from "node:child_process";
        import { syncBuiltinESMExports } from "node:module";
        import assert from "node:assert/strict";
        const calls = [], presets = [], spawn = cp.spawn;
        cp.spawn = function(program, args, ...rest) {
            if (args?.[0]?.startsWith("__")) calls.push(args[0]);
            return spawn.call(this, program, args, ...rest);
        };
        const exec = cp.execFileSync;
        cp.execFileSync = function(program, args, options) {
            if (args?.length === 1 && args[0] === "__throughput-settings") {presets.push(args); assert.equal(options?.input, undefined);}
            return exec.call(this, program, args, options);
        };
        syncBuiltinESMExports();
        const { runHttpThroughput } = await import("./dist/http-throughput.js");
        const [file, root, settings] = process.argv.slice(1), opts = { root, out: root, preset: "quick", dryRun: true };
        const preview = await runHttpThroughput(file, opts);
        assert.equal(preview.dispatched, false);
        assert.equal(presets.length, 0);
        await assert.rejects(runHttpThroughput(file, {...opts, settings}), e => e.name === "ZodError" && Array.isArray(e.issues));
        await assert.rejects(runHttpThroughput(file, {...opts, out: undefined}), e => e instanceof TypeError && e.code === "ERR_INVALID_ARG_TYPE");
        await assert.rejects(runHttpThroughput(file, {...opts, dryRun: false}), { code: "THROUGHPUT_EXISTS" });
        assert.equal(calls.filter(c => c === "__throughput-sdk").length, 4);
        assert(!calls.some(c => ["__throughput-plan","__throughput-progress","__schedule"].includes(c)));
    `;
    execFileSync(process.execPath, ["--input-type=module", "-e", probe, file, dir, invalid], { stdio: "pipe" });
    await assert.rejects(realpath(join(dir, "state.json")), { code: "ENOENT" });
});

test("native workflow dispatch preserves repeated options, global scope and the dry-run flag", async (t) => {
    if (process.platform === "win32") return t.skip("Unix adapter capture");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-adapter-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const probe = join(dir, "capture");
    await writeFile(
        probe,
        `#!/bin/sh
[ "$2" = --throughput-adapter ] || exit 92
printf '%s\\n' '{"ready":true}'
IFS= read -r request
printf '%s' "$request" > "$CAPTURE"
printf '%s\\n' '{"$result":{"written":false,"dispatched":false}}'
`,
    );
    await chmod(probe, 0o700);
    const out = execFileSync(
        native,
        [
            "--root",
            dir,
            "http",
            "throughput",
            "run",
            "project.json",
            "--out",
            "unused",
            "--settings",
            "first",
            "--settings=second",
            "--dry-run",
            "--output",
            "text",
        ],
        { encoding: "utf8", env: { ...process.env, HGBENCH_NODE: probe, CAPTURE: join(dir, "request.json") } },
    );
    assert.equal(JSON.parse(out).command, "http.throughput.run");
    assert.match(out, /\n  "schemaVersion"/);
    assert.deepEqual(JSON.parse(await readFile(join(dir, "request.json"))), {
        file: "project.json",
        options: {
            root: dir,
            preset: "quick",
            budgetMode: "total",
            out: "unused",
            settings: "second",
            dryRun: true,
            calibrationOnly: false,
        },
    });
});

test("spec verification runs the configured Python once and preserves malformed-output diagnostics", async (t) => {
    if (process.platform === "win32") return t.skip("Unix executable capture");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-spec-capture-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const python = join(dir, "python"),
        calls = join(dir, "calls");
    await writeFile(
        python,
        `#!/bin/sh
echo run >> "$CALLS"
printf '%s\\n' '{broken'
`,
        { mode: 0o700 },
    );
    const result = spawnSync(native, ["benchmark", "spec"], {
        encoding: "utf8",
        env: { ...process.env, HGBENCH_PYTHON: python, HGBENCH_NODE: process.execPath, CALLS: calls },
    });
    assert.equal(result.status, 2);
    assert.equal(result.stderr, "");
    const error = JSON.parse(result.stdout).error;
    assert.equal(error.code, "SPEC_CHECK_FAILED");
    assert.throws(
        () => JSON.parse("{broken\n"),
        (expected) => expected.message === error.details.diagnostic,
    );
    assert.equal(await readFile(calls, "utf8"), "run\n");
});

test("Go sends graph and HTTP throughput reports directly to the reader and preserves partial report success", async (t) => {
    if (process.platform === "win32") return t.skip("Unix executable capture");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-report-reader-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const shim = join(dir, "reader");
    await writeFile(
        shim,
        `#!/bin/sh
[ "$1" = "$READER" ] && [ "$2" = public-report ] && [ "$3" = "old results" ] && [ "$4" = "new report" ] && [ "$5" = "target diagnostics.json" ] || exit 92
printf '%s\\n' '{"ok":true,"data":{"status":"partial","performanceAccepted":false}}'
`,
        { mode: 0o700 },
    );
    const env = {
        ...process.env,
        HGBENCH_NODE: shim,
        READER: join(await realpath("."), "components/http/throughput-reader.mjs"),
    };
    for (const track of [["graph"], ["http", "throughput"]]) {
        const result = execFileSync(
            native,
            [
                ...track,
                "report",
                "old results",
                "--out",
                "new report",
                "--target-diagnostics",
                "target diagnostics.json",
            ],
            { env, encoding: "utf8" },
        );
        const reply = JSON.parse(result);
        assert.equal(reply.command, [...track, "report"].join("."));
        assert.deepEqual(reply.data, { status: "partial", performanceAccepted: false });
    }
});

test("Go dispatches repeated compare inputs directly to the offline renderer", async (t) => {
    if (process.platform === "win32") return t.skip("Unix executable capture");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-renderer-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const shim = join(dir, "renderer");
    await writeFile(
        shim,
        `#!/bin/sh
[ "$1" = "$REPORT_MODULE" ] && [ "$2" = compare ] || exit 92
printf '%s' "$3" > "$REPORT_OPTIONS"
printf '%s\\n' '{"ok":true,"data":{"dryRun":true}}'
`,
        { mode: 0o700 },
    );
    const options = join(dir, "options.json");
    const out = execFileSync(
        native,
        [
            "http",
            "compare",
            "--input",
            "a=one",
            "--input=b=two",
            "--windows",
            "--window-ms",
            "250",
            "--dry-run",
            "--output",
            "text",
        ],
        {
            encoding: "utf8",
            env: {
                ...process.env,
                HGBENCH_NODE: shim,
                REPORT_MODULE: join(await realpath("."), "components/http/reports.mjs"),
                REPORT_OPTIONS: options,
            },
        },
    );
    assert.deepEqual(JSON.parse(out).data, { dryRun: true });
    assert.deepEqual(JSON.parse(await readFile(options, "utf8")), {
        input: ["a=one", "b=two"],
        windows: true,
        windowMs: 250,
        dryRun: true,
    });
});

test("v1 experiment status, bounded waits and cancellation reuse historical state", async (t) => {
    if (process.platform === "win32") return t.skip("fixture experiments use Unix workers");
    const { requestExperiment } = await import("../dist/store.js");
    const root = await mkdtemp(join(tmpdir(), "hgbench-experiment-control-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const key = 'old-<&>"',
        id = requestExperiment(key),
        dir = join(root, "experiments", id);
    await mkdir(dir, { recursive: true });
    const stamp = "2026-01-01T00:00:00.000Z";
    const state = {
        schemaVersion: 1,
        experimentId: id,
        planDigest: "b".repeat(64),
        state: "running",
        phase: "execute",
        createdAt: stamp,
        updatedAt: stamp,
        completedRuns: 1,
        totalRuns: 4,
    };
    await writeFile(join(dir, "state.json"), JSON.stringify(state));
    compare(["--root", root, "status", "--request-id", key]);
    compare(["--root", root, "wait", "--experiment", id, "--timeout-ms", "0"]);
    await writeFile(join(dir, "worker.json"), JSON.stringify({ pid: process.pid }));
    compare(["--root", root, "status", "--experiment", id]);
    compare(["--root", root, "cancel", "--experiment", id]);
    assert.equal(await readFile(join(dir, "cancel"), "utf8"), "requested\n");
    await writeFile(join(dir, "state.json"), JSON.stringify({ ...state, state: "cancelled", phase: "finished" }));
    compare(["--root", root, "wait", "--experiment", id, "--timeout-ms", "500"]);
    compare(["--root", root, "cancel", "--experiment", id]);
});

test("Go reserves and resumes an old paired experiment without dispatching a second worker", async (t) => {
    if (process.platform === "win32") return t.skip("fixture workers use Unix process groups");
    const { execFile } = await import("node:child_process"),
        { promisify } = await import("node:util");
    const exec = promisify(execFile),
        { freezePlan } = await import("../dist/plans.js"),
        { cancel, wait } = await import("../dist/store.js");
    const root = await mkdtemp(join(tmpdir(), "hgbench-experiment-submit-")),
        ids = new Set();
    t.after(async () => {
        for (const id of ids) {
            await cancel(root, id);
            await wait(root, id, 10000);
        }
        await rm(root, { recursive: true, force: true });
    });
    const env = { ...process.env, HGBENCH_NODE: join(root, "missing-node") };
    const cli = async (...args) => JSON.parse((await exec(native, ["--root", root, ...args], { env })).stdout).data;
    const source = JSON.parse(await readFile("examples/controller-smoke.json", "utf8"));
    source.cases = source.cases.slice(0, 1);
    source.blocks = 1;
    source.variants.forEach((v) => {
        v.config.delayMs = 30;
    });
    const file = join(root, "source.json"),
        planFile = join(root, "plan.json");
    await writeFile(file, JSON.stringify(source));
    const plan = await freezePlan(file);
    await writeFile(planFile, JSON.stringify(plan));
    assert.equal((await cli("run", "--plan", planFile, "--dry-run")).planDigest, plan.digest);
    const submit = () => cli("run", "--plan", planFile, "--detach", "--request-id", "first");
    const [a, b] = await Promise.all([submit(), submit()]);
    ids.add(a.experimentId);
    assert.equal(a.experimentId, b.experimentId);
    assert.notEqual(a.reused, b.reused);
    await cli("cancel", "--experiment", a.experimentId);
    assert.equal((await cli("wait", "--experiment", a.experimentId, "--timeout-ms", "10000")).state, "cancelled");
    const retry = () => cli("resume", "--experiment", a.experimentId, "--request-id", "linked");
    const [c, d] = await Promise.all([retry(), retry()]);
    ids.add(c.experimentId);
    assert.equal(c.experimentId, d.experimentId);
    assert.notEqual(c.reused, d.reused);
    const complete = await cli("wait", "--experiment", c.experimentId, "--timeout-ms", "10000");
    assert.equal(complete.parentExperimentId, a.experimentId);
    assert.equal(complete.state, "completed");
    assert.equal(complete.completedRuns, 2);
    const ref = ["--root", root];
    for (const path of [
        ["artifacts", "list"],
        ["report"],
        ["results", "show"],
        ["results", "show", "--detail", "full"],
    ])
        compare([...ref, ...path, "--experiment", complete.experimentId]);
    await writeFile(join(complete.evidenceDir, "report.html"), "modified");
    compare([...ref, "report", "--experiment", complete.experimentId]);

    await assert.rejects(
        cli("resume", "--experiment", complete.experimentId),
        (e) => JSON.parse(e.stdout).error.code === "RESUME_CONFLICT",
    );
    await assert.rejects(
        cli("run", "--plan", planFile, "--request-id", "linked"),
        (e) => JSON.parse(e.stdout).error.code === "REQUEST_ID_CONFLICT",
    );
    await writeFile(planFile, JSON.stringify({ ...plan, plan: { ...plan.plan, seed: 9 } }));
    await assert.rejects(
        cli("run", "--plan", planFile, "--dry-run"),
        (e) => JSON.parse(e.stdout).error.code === "PLAN_DIGEST_MISMATCH",
    );
});

test("Go exports a byte-compatible v1 fixture plan, including defaults and custom config key order", async (t) => {
    if (process.platform === "win32") return t.skip("Unix component paths");
    const root = await mkdtemp(join(tmpdir(), "hgbench-native-fixture-plan-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const input = join(root, "source.json"),
        out = join(root, "planned.json");
    const source = JSON.parse(await readFile("examples/controller-smoke.json", "utf8"));
    delete source.seed;
    delete source.componentTimeoutMs;
    delete source.blocks;
    delete source.variants[1].config;
    source.cases[0].config = { z: "<a>\u2028", abc: [true, null, { lastKey: "雪", alpha: 1.5 }], one: 0.00001 };
    for (const kind of ["executor", "analyzer"]) {
        const file = join(root, kind + ".json");
        await writeFile(
            file,
            JSON.stringify({
                protocolVersion: 1,
                id: kind,
                version: "1",
                kind,
                command: ["/bin/sh", "./component.sh"],
                trackedFiles: ["component.sh", "component.sh"],
            }),
        );
        source[kind] = kind + ".json";
    }
    await writeFile(join(root, "component.sh"), "exit 1\n");
    await writeFile(input, JSON.stringify(source));
    const args = ["plan", input, "--out", out];
    const expected = execFileSync(process.execPath, ["dist/legacy-cli.js", ...args]);
    const old = await readFile(out);
    const actual = execFileSync(native, args, { env: { ...process.env, HGBENCH_NODE: "/unavailable-node" } });
    assert.deepEqual(actual, expected);
    assert.deepEqual(await readFile(out), old);
    compare(["run", "--plan", out, "--dry-run"]);
    compare(["components", "list"]);
    await writeFile(join(root, "component.sh"), "exit 0\n");
    compare(["run", "--plan", out, "--dry-run"]);
    source.variants[1].id = source.variants[0].id;
    await writeFile(input, JSON.stringify(source));
    compare(["plan", input, "--dry-run"]);
});

test(
    "doctor and component discovery probe each frozen identity once without experiment files",
    {
        skip: process.platform === "win32",
    },
    async (t) => {
        const root = await realpath(await mkdtemp(join(tmpdir(), "hgbench-probe-")));
        t.after(() => rm(root, { recursive: true, force: true }));
        const legacy = resolve("dist/legacy-cli.js"),
            counter = join(root, "calls");
        const script = join(root, "probe.sh");
        const env = {
            ...process.env,
            HGBENCH_NODE: "/missing-node-for-probes",
            HGBENCH_LAUNCHER_NODE_VERSION: process.version,
            PROBE_CALLS: counter,
        };
        const call = (bin, args, extra = {}) => {
            const p = spawnSync(bin, args, { env: { ...env, ...extra }, encoding: "utf8", cwd: root });
            assert(p.stdout, p.stderr);
            return [p.status, JSON.parse(p.stdout)];
        };
        const desc = (c) => ({
            protocolVersion: 1,
            id: c,
            version: "1",
            kind: c,
            scopes: ["controller-fixture"],
            configurationSchema: { type: "object" },
        });
        await writeFile(
            script,
            `#!/bin/sh
[ "$2" = --describe ] || exit 72
echo "$1" >> "$PROBE_CALLS"
case "$PROBE_FAULT" in
  invalid) echo broken-json; exit ;;
  trailing) echo '${JSON.stringify(desc("executor"))} garbage'; exit ;;
  identity) echo '{"protocolVersion":1,"id":"other","version":"1","kind":"executor","scopes":["controller-fixture"],"configurationSchema":{}}'; exit ;;
  overflow) /bin/dd if=/dev/zero bs=65536 count=17 2>/dev/null; exit ;;
esac
case "$1" in
  executor) echo '${JSON.stringify(desc("executor"))}' ;;
  analyzer) echo '${JSON.stringify(desc("analyzer"))}' ;;
esac
`,
        );
        for (const kind of ["executor", "analyzer"]) {
            await writeFile(
                join(root, kind + ".json"),
                JSON.stringify({
                    protocolVersion: 1,
                    id: kind,
                    version: "1",
                    kind,
                    command: ["/bin/sh", "./probe.sh", kind],
                    trackedFiles: ["probe.sh"],
                }),
            );
        }
        const spec = JSON.parse(await readFile(resolve("examples/controller-smoke.json"), "utf8"));
        spec.executor = "executor.json";
        spec.analyzer = "analyzer.json";
        const input = join(root, "source.json"),
            plan = join(root, "frozen.json");
        await writeFile(input, JSON.stringify(spec));
        assert.equal(call(native, ["plan", input, "--out", plan])[0], 0);
        const doctor = ["doctor", "--plan", join(root, "ignored-first-plan"), "--plan", plan],
            describe = ["components", "describe", join(root, "executor.json")];
        const publicResult = call(native, doctor);
        assert.equal(publicResult[0], 0);
        assert.deepEqual(publicResult, call(process.execPath, [legacy, ...doctor]));
        assert.deepEqual(
            publicResult[1].data.checks.map((c) => c.name),
            ["node", "platform", "executor", "analyzer"],
        );
        assert.deepEqual(call(native, describe), call(process.execPath, [legacy, ...describe]));
        for (const fault of ["identity", "overflow", "invalid", "trailing"]) {
            const vars = { PROBE_FAULT: fault, HGBENCH_NODE: process.execPath };
            const actual = call(native, describe, vars),
                old = call(process.execPath, [legacy, ...describe], vars);
            assert.deepEqual(actual, old);
            assert.equal(
                actual[1].error.code,
                fault === "overflow" ? "COMPONENT_OUTPUT_LIMIT" : "INVALID_CAPABILITIES",
            );
        }
        const calls = (await readFile(counter, "utf8")).trim().split("\n");
        assert.deepEqual(calls, ["executor", "analyzer", "executor", "analyzer", ...Array(10).fill("executor")]);
        await writeFile(script, "exit 1\n", { flag: "a" });
        assert.equal(call(native, doctor)[1].error.code, "COMPONENT_CHANGED");
        assert.equal((await readFile(counter, "utf8")).trim().split("\n").length, calls.length);
        assert.deepEqual((await readdir(root)).sort(), [
            "analyzer.json",
            "calls",
            "executor.json",
            "frozen.json",
            "probe.sh",
            "source.json",
        ]);
    },
);

test(
    "a timed-out capability probe terminates its own component and descendant",
    {
        skip: process.platform === "win32",
    },
    async (t) => {
        const { describe } = await import("../dist/components.js");
        const root = await realpath(await mkdtemp(join(tmpdir(), "hgbench-slow-probe-")));
        t.after(() => rm(root, { recursive: true, force: true }));
        const file = join(root, "observed-pids"),
            script = join(root, "wait.sh");
        await writeFile(script, 'trap "" TERM\nsleep 30 &\necho "$$ $!" > "$1"\nwait\n');
        const component = {
            manifestPath: join(root, "component.json"),
            manifest: { kind: "executor", id: "slow", version: "1" },
            command: ["/bin/sh", script, file],
            files: [],
        };
        await assert.rejects(describe(component, 500), {
            code: "COMPONENT_TIMEOUT",
            exitCode: 6,
            message: "Component exceeded 500ms",
        });
        const pids = (await readFile(file, "utf8")).trim().split(" ");
        assert.equal(pids.length, 2);
        const ps = spawnSync("/bin/ps", ["-o", "stat=", "-p", pids.join(",")], { encoding: "utf8" });
        assert([0, 1].includes(ps.status), ps.stderr);
        assert(
            ps.stdout
                .trim()
                .split(/\s+/)
                .every((s) => !s || s.startsWith("Z")),
            "owned probe process remained live",
        );
    },
);

test("native CLI treats operands after -- literally across command groups and plan dispatch", async (t) => {
    const cwd = await mkdtemp(join(tmpdir(), "hgbench-literal-"));
    t.after(() => rm(cwd, { recursive: true, force: true }));
    const env = { ...process.env, HGBENCH_NODE: join(cwd, "no-node") };
    const cli = resolve("dist/legacy-cli.js");
    const suite = resolve("benchmarks/ldbc-snb-interactive-v1");
    const plan = JSON.parse(await readFile(join(suite, "sf100-plan.json"), "utf8"));
    plan.catalog = join(suite, "candidates/sf100.json");
    await writeFile(join(cwd, "--version"), JSON.stringify(plan));
    for (const args of [
        ["http", "comparison", "describe", "--execution", "--"],
        ["--", "docs", "list"],
        ["--", "help", "task"],
        ["docs", "read", "--", "quickstart"],
        ["schema", ""],
        ["schema", "missing-contract"],
        ["schema", "--", "--help"],
        ["schema", "constructor"],
        ["docs", "read", "__proto__"],
        ["--output", "text", "schema", "--", "plan"],
        ["graph", "status", "--", "--help"],
        ["graph", "status", "--wrong", "--", "--help"],
        ["graph", "--", "--root", "missing"],
        ["unknown", "--", "--help"],
        ["graph", "run", "--out", "--", "--version"],
        ["benchmark", "plan", "--", "--version"],
        ["--", "benchmark", "plan", "--version"],
        ["benchmark", "--", "plan", "--version"],
        ["benchmark", "validate", "--require-ready", "--", "--version"],
    ]) {
        const original = spawnSync(process.execPath, [cli, ...args], { cwd, encoding: "utf8" });
        const current = spawnSync(native, args, { cwd, env, encoding: "utf8" });
        assert.deepEqual(
            [current.status, current.stdout, current.stderr],
            [original.status, original.stdout, original.stderr],
            args.join(" "),
        );
    }
    const result = JSON.parse(
        spawnSync(native, ["benchmark", "plan", "--", "--version"], { cwd, env, encoding: "utf8" }).stdout,
    );
    assert.equal(result.data.contractValid, true);
    assert.equal(result.data.executed, false);
});

test("literal task plan names reach the native scheduler and reuse the request ID", async (t) => {
    if (process.platform === "win32") return t.skip("Native component tasks use POSIX process groups");
    const cwd = await realpath(await mkdtemp(join(tmpdir(), "hgbench-task-literal-")));
    t.after(() => rm(cwd, { recursive: true, force: true }));
    const root = join(cwd, "store");
    const script = join(cwd, "observe.sh");
    await writeFile(script, 'echo ran >> "$1"\n');
    await writeFile(
        join(cwd, "--help"),
        JSON.stringify({
            schemaVersion: 1,
            kind: "component-task",
            name: "literal",
            command: ["/bin/sh", script, join(cwd, "calls")],
            cwd,
            trackedFiles: [script],
            effect: "filesystem",
            timeoutMs: 5000,
            terminateGraceMs: 500,
            maxLogBytes: 65536,
        }),
    );
    const call = (args) => {
        const result = spawnSync(native, ["--root", root, "task", ...args], {
            cwd,
            env: { ...process.env, HGBENCH_NODE: join(cwd, "no-node") },
            encoding: "utf8",
            timeout: 15000,
        });
        assert.equal(result.status, 0, result.stdout + result.stderr);
        return JSON.parse(result.stdout).data;
    };
    const plan = call(["plan", "--out=-frozen", "--", "--help"]);
    assert.equal(plan.outputPath, join(cwd, "-frozen"));
    const args = ["run", "--plan=-frozen", "--request-id=literal-once", "--detach", "--"];
    const { taskId } = call(args);
    assert.ok(taskId);
    assert.equal(call(["wait", "--id=" + taskId, "--timeout-ms=10000", "--"]).state, "completed");
    assert.equal(call(args).taskId, taskId);
    assert.equal(await readFile(join(cwd, "calls"), "utf8"), "ran\n");
});

test("Go resolves component manifests, executable and tracked paths before one capability probe", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX component discovery");
    const dir = await realpath(await mkdtemp(join(tmpdir(), "hgbench-manifest-")));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const { createHash } = await import("node:crypto");
    const { resolveComponent } = await import("../dist/plans.js");
    const file = join(dir, "component.json"),
        script = join(dir, "probe"),
        alias = join(dir, "alias");
    const capability = {
        protocolVersion: 1,
        kind: "executor",
        id: "probe",
        version: "1",
        scopes: ["controller-fixture"],
        configurationSchema: {},
    };
    await writeFile(script, '#!/bin/sh\necho run >> calls\nprintf "%s\\n" ' + "'" + JSON.stringify(capability) + "'\n");
    await chmod(script, 0o755);
    await symlink(script, alias);
    const manifest = {
        protocolVersion: 1,
        id: "probe",
        version: "1",
        kind: "executor",
        command: ["./alias"],
        trackedFiles: ["probe", "alias", "component.json"],
    };
    const save = (m) => writeFile(file, JSON.stringify(m, null, 2) + "\n");
    await save(manifest);
    const run = (ref) =>
        spawnSync(native, ["components", "describe", ref], {
            cwd: dir,
            env: { ...process.env, HGBENCH_NODE: join(dir, "no-node") },
            encoding: "utf8",
        });
    const resolved = await resolveComponent("./component.json", dir);
    const ok = run("./component.json");
    assert.equal(ok.status, 0, ok.stdout + ok.stderr);
    assert.deepEqual(JSON.parse(ok.stdout).data, { component: resolved, capabilities: capability });
    assert.deepEqual(resolved.command, [script]);
    assert.deepEqual(
        resolved.files.map((f) => f.path),
        [file, script].sort(),
    );
    for (const f of resolved.files)
        assert.equal(
            f.sha256,
            createHash("sha256")
                .update(await readFile(f.path))
                .digest("hex"),
        );
    for (const [ref, code, exitCode, missing] of [
        ["absent.json", "INTERNAL_ERROR", 6, "absent.json"],
        ["component.json", "COMPONENT_UNAVAILABLE", 3, null],
        ["component.json", "INTERNAL_ERROR", 6, "absent-tracked"],
    ]) {
        if (missing === null) await save({ ...manifest, command: ["./unknown-executable"] });
        if (missing === "absent-tracked") await save({ ...manifest, trackedFiles: [missing] });
        const reply = run(ref);
        assert.equal(reply.status, exitCode, reply.stderr);
        const error = JSON.parse(reply.stdout).error;
        assert.equal(error.code, code);
        if (missing) {
            const path = join(dir, missing);
            await assert.rejects(
                resolveComponent(ref, dir),
                (e) =>
                    e.code === "ENOENT" && e.syscall === "realpath" && e.path === path && String(e) === error.message,
            );
        } else await assert.rejects(resolveComponent(ref, dir), (e) => e.code === code && e.message === error.message);
    }
    assert.equal(await readFile(join(dir, "calls"), "utf8"), "run\n");
});

test("live graph and HTTP input checks do not launch the runtime or reserve a failed attempt", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX workflow process");
    const { prepareGraphProfile } = await import("../dist/graph.js");
    const { fixture, writeRegisteredGraphProfile } = await import("./graph-project.fixture.mjs");
    const f = await fixture(t);
    const source = join(f.dir, "source.json"),
        graph = join(f.dir, "graph.json");
    await writeRegisteredGraphProfile(source);
    await prepareGraphProfile(join(f.data, "reference.json"), source, {
        out: graph,
        graphUrl: "http://127.0.0.1:1/graphs/preflight",
        traversalSource: "__g_preflight",
    });
    const root = join(f.dir, "unused-store"),
        out = join(f.dir, "unused-out");
    const env = { ...process.env, PATH: f.dir, HGBENCH_NODE: join(f.dir, "no-node"), NODE_OPTIONS: "" };
    const call = (words, code, message) => {
        const r = spawnSync(native, ["--root", root, ...words, "--out", out], {
            env,
            encoding: "utf8",
            timeout: 10000,
        });
        assert.notEqual(r.status, 0, r.stdout);
        const error = JSON.parse(r.stdout).error;
        assert.equal(error.code, code, r.stdout + r.stderr);
        assert.match(error.message, message);
    };
    for (const preset of ["quick", "standard"]) {
        const missing = join(f.dir, "absent.json");
        call(["graph", "run", missing, "--preset", preset], "INPUT_UNREADABLE", /ENOENT/);
        call(["graph", "calibrate", missing, "--preset", preset, "--dry-run"], "INPUT_UNREADABLE", /ENOENT/);
        call(["http", "throughput", "run", missing, "--preset", preset], "INPUT_UNREADABLE", /ENOENT/);
        call(
            ["http", "throughput", "calibrate", missing, "--preset", preset, "--dry-run"],
            "INPUT_UNREADABLE",
            /ENOENT/,
        );
        call(["graph", "run", graph, "--preset", preset], "INTERNAL_ERROR", /ENOENT.*realpath.*registered-runner/);
    }
    const executable = join(f.dir, "registered-runner");
    await writeFile(executable, '#!/bin/sh\necho dispatched > "$0.marker"\n');
    await chmod(executable, 0o755);
    call(["graph", "run", graph], "INTERNAL_ERROR", /registered binary SHA differs/);
    if (process.env.HGBENCH_GO_BINARY) {
        const binary = await realpath(process.env.HGBENCH_GO_BINARY);
        const id = JSON.parse(execFileSync(binary, ["version"], { encoding: "utf8" }));
        const profile = JSON.parse(await readFile(graph, "utf8"));
        profile.executor.binary = {
            path: binary,
            sha256: id.binarySha256,
            sourceSha256: id.sourceSha256,
            goVersion: id.goVersion,
            goos: id.goos,
            goarch: id.goarch,
        };
        await writeFile(graph, JSON.stringify(profile));
        // A matching real runner reaches the budget check with Node unavailable.
        call(
            ["graph", "run", graph, "--budget-mode", "stage-sum", "--budget-ms", "1000"],
            "THROUGHPUT_STAGE_BUDGET",
            /stage-sum/,
        );
    }
    for (const path of [out, root, executable + ".marker"]) await assert.rejects(realpath(path), { code: "ENOENT" });
});
