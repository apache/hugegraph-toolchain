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
import assert from "node:assert/strict";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { freezePlan } from "../dist/plans.js";
import { submit, wait, cancel } from "../dist/store.js";

test("fixture controller reaches analysis without requiring unrelated SF100 contracts", async () => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-controller-contract-"));
    let id;
    try {
        const plan = await freezePlan("examples/controller-smoke.json");
        assert.equal(plan.scope, "controller-fixture");
        id = (await submit(root, plan)).experimentId;
        const result = await wait(root, id, 15000);
        assert.equal(result.state, "completed", JSON.stringify(result));
        const analysis = JSON.parse(await readFile(join(result.evidenceDir, "analysis", "result.json"), "utf8"));
        assert.equal(analysis.verdict, "descriptive-only");
    } finally {
        if (id) {
            await cancel(root, id);
            await wait(root, id, 5000);
        }
        await rm(root, { recursive: true, force: true });
    }
});

test("the native controller runs external paired components without a Node runtime and seals failures", async (t) => {
    if (process.platform === "win32") return t.skip("Unix process groups");
    const { execFileSync, spawnSync } = await import("node:child_process");
    const { writeFile } = await import("node:fs/promises");
    const { resolve } = await import("node:path");
    const root = await mkdtemp(join(tmpdir(), "hgbench-fixture-components-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    const python = execFileSync("python3", ["-c", "import sys;print(sys.executable)"], { encoding: "utf8" }).trim();
    const env = { ...process.env, PATH: root, HGBENCH_NODE: join(root, "missing-node") };
    const call = (args, status = 0) => {
        const result = spawnSync(binary, ["--root", root, ...args], { encoding: "utf8", env, timeout: 20000 });
        assert.equal(result.status, status, result.stderr + result.stdout);
        return JSON.parse(result.stdout).data;
    };
    const script = join(root, "component.py");
    await writeFile(
        script,
        `import json,pathlib,sys,time
role=sys.argv[1]
if '--describe' in sys.argv:
    print(json.dumps(dict(protocolVersion=1,kind=role,id=role,version="1",scopes=["controller-fixture"],configurationSchema={})))
else:
    r=json.loads(pathlib.Path(sys.argv[sys.argv.index("--request")+1]).read_text())
    out=pathlib.Path(sys.argv[sys.argv.index("--output")+1])
    if role=="executor":
        data={k:r[k] for k in ["protocolVersion","scope","experimentId","runId","caseId","variantId","block"]}
        fault=r["caseConfig"].get("fault")
        if fault=="hang": time.sleep(60)
        if fault=="wrong-id": data["variantId"]="unbound"
        data.update(kind="execution",samples=[dict(durationMs=1,correct=True)],validation=dict(checked=1,failed=0))
    else:
        data={k:r[k] for k in ["protocolVersion","scope","experimentId","planDigest"]}
        data.update(kind="analysis",verdict="descriptive-only",summary=dict(runs=len(r["results"])),reportHtml="<p>paired</p>")
    out.write_text(json.dumps(data))
`,
    );
    for (const kind of ["executor", "analyzer"])
        await writeFile(
            join(root, kind + ".json"),
            JSON.stringify({
                protocolVersion: 1,
                id: kind,
                version: "1",
                kind,
                command: [python, script, kind],
                trackedFiles: [script],
            }),
        );
    const source = JSON.parse(await readFile("examples/controller-smoke.json", "utf8"));
    source.executor = "executor.json";
    source.analyzer = "analyzer.json";
    source.blocks = 1;
    source.cases = source.cases.slice(0, 1);
    const input = join(root, "input.json"),
        plan = join(root, "plan.json");
    for (const [key, code] of [
        ["ok", null],
        ["wrong-id", "RESULT_IDENTITY_MISMATCH"],
        ["hang", "COMPONENT_TIMEOUT"],
    ]) {
        source.componentTimeoutMs = key === "hang" ? 500 : 5000;
        source.cases[0].config = { fault: key };
        await writeFile(input, JSON.stringify(source));
        call(["plan", input, "--out", plan]);
        const state = call(["run", "--plan", plan, "--request-id", key], code ? 6 : 0);
        assert.equal(state.state, code ? "failed" : "completed");
        const args = ["--experiment", state.experimentId];
        const artifacts = call(["artifacts", "list", ...args]);
        assert(artifacts.files.some((f) => f.path === "outcome.json"));
        if (code) assert.equal(state.error.code, code);
        else {
            assert.deepEqual(call(["results", "show", ...args, "--detail", "full"]).summary, { runs: 2 });
            const runtime = JSON.parse(await readFile(join(state.evidenceDir, "runtime.json"), "utf8"));
            assert.match(runtime.go, /^go1\./);
            assert.equal(await readFile(call(["report", ...args]).path, "utf8"), "<p>paired</p>");
        }
    }
    // Historic digests sort arbitrary config keys with the old JS collation.
    // Permit only that pure validator, then exercise the same native worker.
    const compatibility = join(root, "compat");
    await writeFile(
        compatibility,
        '#!/bin/sh\n[ "$2" = --check-v1-fixture ] || exit 91\nexec "$HGBENCH_TEST_NODE" "$@"\n',
        { mode: 0o700 },
    );
    env.HGBENCH_NODE = compatibility;
    env.HGBENCH_TEST_NODE = process.execPath;
    source.componentTimeoutMs = 5000;
    source.cases[0].config = { 雪: String.fromCharCode(0xd800), 10: "ten", 2: "two", "foo-bar": 1 };
    await writeFile(input, JSON.stringify(source));
    const historical = await freezePlan(input);
    await writeFile(plan, JSON.stringify(historical));
    const state = call(["run", "--plan", plan, "--request-id", "legacy-config"]);
    assert.equal(state.state, "completed");
    assert.equal(state.planDigest, historical.digest);
    const schedule = JSON.parse(await readFile(join(state.evidenceDir, "schedule.json"), "utf8"));
    assert.deepEqual(schedule[0].caseConfig, source.cases[0].config);
    assert.match(JSON.parse(await readFile(join(state.evidenceDir, "runtime.json"), "utf8")).go, /^go1\./);
    historical.plan.seed++;
    await writeFile(plan, JSON.stringify(historical));
    call(["run", "--plan", plan, "--dry-run"], 5);
});

test("native graph dataset preparation uses the same component for all scales and forwards cancellation", async (t) => {
    if (process.platform === "win32") return t.skip("Python dataset preparation requires Unix");
    const { execFile, spawn } = await import("node:child_process");
    const { access, writeFile } = await import("node:fs/promises");
    const { once } = await import("node:events");
    const { promisify } = await import("node:util");
    const { resolve } = await import("node:path");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-dataset-cli-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const bin = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    const env = { ...process.env, HGBENCH_NODE: join(dir, "unavailable") };
    const invoke = async (cli, args) =>
        JSON.parse((await promisify(execFile)(cli[0], cli.slice(1).concat(args), { env })).stdout);
    const old = [process.execPath, resolve("dist/legacy-cli.js")];
    const common = ["graph", "dataset", "prepare", "--out", join(dir, "future output"), "--dry-run"];
    assert.deepEqual(
        await invoke([bin], ["graph", "dataset", "list"]),
        await invoke(old, ["graph", "dataset", "list"]),
    );
    for (const scale of ["1", "10", "100"]) {
        const args = [
            ...common,
            "--scale",
            scale,
            "--cache",
            join(dir, "archive cache"),
            "--max-bytes",
            "123456",
            "--resume",
        ];
        const current = await invoke([bin], args);
        // Compare with the Python component independently of both CLI implementations.
        const result = await promisify(execFile)("python3", [resolve("tools/graph-dataset.py"), ...args.slice(3)]);
        assert.deepEqual(current.data, JSON.parse(result.stdout));
        assert.equal(current.data.targetRequests, 0);
    }
    await assert.rejects(access(join(dir, "future output")), { code: "ENOENT" });
    const python = (await promisify(execFile)("python3", ["-c", "import sys; print(sys.executable)"])).stdout.trim();
    const helper = join(dir, "slow preparation");
    await writeFile(
        helper,
        "#!" +
            python +
            "\nimport pathlib,signal,sys,time\np=pathlib.Path(sys.argv[sys.argv.index('--out')+1])\ndef end(*_):\n p.with_suffix('.stopped').touch()\n sys.exit(1)\nsignal.signal(signal.SIGTERM,end)\np.touch()\ntime.sleep(30)\n",
        { mode: 0o700 },
    );
    const marker = join(dir, "ready");
    const child = spawn(bin, ["graph", "dataset", "prepare", "--out", marker, "--python", helper], { env });
    let stdout = "";
    child.stdout.on("data", (d) => (stdout += d));
    const done = once(child, "close");
    try {
        const end = Date.now() + 5000;
        while (
            !(await access(marker).then(
                () => true,
                () => false,
            ))
        ) {
            assert(Date.now() < end, "component failed to start");
            await new Promise((r) => setTimeout(r, 20));
        }
        child.kill("SIGTERM");
        assert.deepEqual(await done, [6, null]);
        assert.match(JSON.parse(stdout).error.message, /aborted/);
        await access(marker + ".stopped");
    } finally {
        child.kill();
        await done;
    }
});

test("the CLI and SDK freeze the same historical fixture and verify its bound files in order", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX external executable");
    const { spawnSync } = await import("node:child_process");
    const { realpath, symlink, writeFile } = await import("node:fs/promises");
    const { resolve } = await import("node:path");
    const { builtins, loadPlan, verifyPlan } = await import("../dist/plans.js");
    const { hash } = await import("../dist/io.js");
    const dir = await realpath(await mkdtemp(join(tmpdir(), "hgbench-sdk-plan-")));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const input = join(dir, "input.json"),
        frozen = join(dir, "frozen.json"),
        tracked = join(dir, "tracked");
    await writeFile(tracked, "original");
    await symlink(tracked, join(dir, "also-tracked"));
    for (const kind of ["executor", "analyzer"]) {
        await writeFile(
            join(dir, kind + ".json"),
            JSON.stringify({
                protocolVersion: 1,
                id: kind,
                kind,
                version: "1",
                command: ["/bin/sh"],
                trackedFiles: ["tracked", "also-tracked"],
            }),
        );
    }
    const plan = JSON.parse(await readFile("examples/controller-smoke.json", "utf8"));
    plan.executor = "executor.json";
    plan.analyzer = "analyzer.json";
    const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    const save = () => writeFile(input, JSON.stringify(plan).replace('"negative-zero"', "-0"));
    const compile = (env) => {
        const p = spawnSync(binary, ["plan", input, "--out", frozen], { encoding: "utf8", env });
        assert.equal(p.status, 0, p.stderr + p.stdout);
        return JSON.parse(p.stdout).data;
    };
    await save();
    const first = compile({ ...process.env, HGBENCH_NODE: join(dir, "absent") });
    assert.deepEqual(await loadPlan(frozen), first.resolvedPlan);
    plan.cases[0].config = { 10: "ten", 2: "two", 雪: "\ud800", negZero: "negative-zero" };
    await save();
    const adapter = join(dir, "source"),
        node = process.execPath;
    await writeFile(adapter, '#!/bin/sh\n[ "$2" = "--fixture-fact" ] || exit 75\nexec "$TEST_NODE" "$@"\n', {
        mode: 0o700,
    });
    const cli = compile({ ...process.env, HGBENCH_NODE: adapter, TEST_NODE: node });
    const sdk = await freezePlan(input);
    assert.ok(Object.is(sdk.plan.cases[0].config.negZero, -0));
    assert.deepEqual(JSON.parse(JSON.stringify(sdk)), cli.resolvedPlan);
    assert.deepEqual(await loadPlan(frozen), cli.resolvedPlan);
    const { digest, ...content } = sdk;
    assert.equal(digest, hash(content));
    assert.equal(sdk.executor.files.filter((f) => f.path === tracked).length, 1);
    assert.equal(
        sdk.executor.files.some((f) => f.path.endsWith("also-tracked")),
        false,
    );
    const alias = "sdk-only-executor";
    builtins[alias] = join(dir, "executor.json");
    t.after(() => {
        delete builtins[alias];
    });
    plan.executor = alias;
    await save();
    assert.equal((await freezePlan(input)).executor.manifestPath, builtins[alias]);
    plan.cases[1].id = plan.cases[0].id;
    plan.analyzer = "missing-component";
    await save();
    await assert.rejects(freezePlan(input), { code: "DUPLICATE_ID" });
    await writeFile(tracked, "changed");
    await assert.rejects(verifyPlan(sdk), { code: "COMPONENT_CHANGED" });
    await rm(tracked);
    await assert.rejects(verifyPlan({ ...sdk, digest: "altered" }), { code: "PLAN_DIGEST_MISMATCH" });
    await assert.rejects(loadPlan(frozen), { code: "COMPONENT_UNAVAILABLE" });
});

test("plan consumers reject unavailable and oversized inputs without launching a runtime or reserving a task", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX process owner");
    const { spawnSync } = await import("node:child_process");
    const { open, readdir, realpath } = await import("node:fs/promises");
    const { resolve } = await import("node:path");
    const dir = await realpath(await mkdtemp(join(tmpdir(), "hgbench-plan-read-")));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const fd = await open(join(dir, "large.json"), "wx");
    try {
        await fd.truncate(8 * 1024 ** 2 + 1);
    } finally {
        await fd.close();
    }
    const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    for (const file of ["./missing.json", "large.json"]) {
        for (const args of [
            ["doctor", "--plan", file],
            ["run", "--plan", file],
            ["task", "plan", file, "--out", "compiled"],
            ["task", "run", "--plan", file],
        ]) {
            const r = spawnSync(binary, ["--root", "store", ...args], {
                cwd: dir,
                env: { ...process.env, HGBENCH_NODE: join(dir, "absent"), PATH: dir },
                encoding: "utf8",
            });
            assert.equal(r.status, 2, r.stderr + r.stdout);
            const { error } = JSON.parse(r.stdout);
            assert.equal(error.code, file === "large.json" ? "INPUT_TOO_LARGE" : "INPUT_UNREADABLE");
            if (file.startsWith(".")) {
                const spelling = args[0] === "task" && args[1] === "run" ? join(dir, "missing.json") : file;
                assert.ok(error.message.includes(spelling), error.message);
            }
        }
    }
    assert.deepEqual(await readdir(dir), ["large.json"]);
});

test("fixture admission verifies a complete SDK frame before reserving; original oversized plans retain their outcome", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX worker");
    const { spawnSync } = await import("node:child_process");
    const { controllerPath } = await import("../dist/native-controller.js");
    const { hash } = await import("../dist/io.js");
    const root = await mkdtemp(join(tmpdir(), "hgbench-fixture-frame-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const plan = await freezePlan("examples/controller-smoke.json");
    const { digest: _, ...content } = plan;
    content.plan.cases[0].config["旧配置"] = "<&>" + "x".repeat(8 * 1024 * 1024);
    const frozen = { ...content, digest: hash(content) };
    const frame = JSON.stringify({ plan: frozen, requestId: "incomplete", parentExperimentId: "" });
    for (const size of [Buffer.byteLength(frame) - 1, Buffer.byteLength(frame) + 1]) {
        const invalid = spawnSync(controllerPath, ["__experiment-submit", root, String(size)], {
            input: frame,
            encoding: "utf8",
            timeout: 20000,
        });
        assert.notEqual(invalid.status, 0);
        assert.match(invalid.stderr, /incomplete or oversized/);
    }
    await assert.rejects(readFile(join(root, "experiments")), { code: "ENOENT" });
    const first = await submit(root, frozen, "large");
    const state = await wait(root, first.experimentId, 10000);
    assert.equal(state.state, "failed");
    assert.equal(state.error.code, "INPUT_TOO_LARGE");
    assert.equal(state.completedRuns, 0);
    assert.equal((await cancel(root, first.experimentId)).cancellationRequested, false);
    assert.equal((await submit(root, frozen, "large")).reused, true);
    assert.equal(await readFile(join(state.evidenceDir, "plan.json"), "utf8"), JSON.stringify(frozen, null, 2) + "\n");
});

test("external tasks preserve UTF-16 arguments in plans and pass their UTF-8 bytes to the worker", async (t) => {
    if (process.platform === "win32") return t.skip("POSIX worker");
    const { spawnSync } = await import("node:child_process");
    const { mkdir, realpath, writeFile } = await import("node:fs/promises");
    const { resolve } = await import("node:path");
    const { hash } = await import("../dist/io.js");
    const dir = await realpath(await mkdtemp(join(tmpdir(), "hgbench-argv-")));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const binary = resolve("dist/native/" + process.platform + "-" + process.arch + "/hgbench");
    const run = (args, status = 0) => {
        const result = spawnSync(binary, ["--root", "store", ...args], {
            cwd: dir,
            env: { ...process.env, PATH: dir, HGBENCH_NODE: join(dir, "unavailable") },
            encoding: "utf8",
            timeout: 20000,
        });
        assert.equal(result.status, status, result.stderr + result.stdout);
        return JSON.parse(result.stdout);
    };
    await writeFile(join(dir, "tracked"), "v1");
    const arg = "🚀 / \\ud83d / \ud800 / \udfff / �";
    const task = {
        schemaVersion: 1,
        kind: "component-task",
        name: "argv",
        command: ["/bin/sh", "-c", 'printf "%s" "$1" > observed', "worker", arg],
        cwd: ".",
        trackedFiles: ["tracked"],
        effect: "filesystem",
        timeoutMs: 5000,
    };
    const escaped = (value) => JSON.stringify(value).replaceAll("🚀", "\\uD83D\\uDE80");
    await writeFile(join(dir, "source"), escaped(task));
    const plan = run(["task", "plan", "source", "--out", "frozen"]).data.frozen;
    const { digest, ...content } = plan;
    assert.equal(digest, hash(content));
    assert.equal(plan.plan.command.at(-1), arg);
    await writeFile(join(dir, "frozen"), escaped(plan));
    assert.equal(run(["task", "run", "--plan", "frozen", "--dry-run"]).data.planDigest, digest);
    const result = run(["task", "run", "--plan", "frozen", "--request-id", "original"]).data;
    assert.equal(result.state, "completed");
    assert.deepEqual(await readFile(join(dir, "observed")), Buffer.from(arg));
    // Archived JSON can distinguish paths that the POSIX filesystem maps to one name.
    const cwd = join(dir, "work-\ud800");
    const first = join(cwd, "input-\ud800"),
        second = join(cwd, "input-\ud801");
    await mkdir(cwd);
    await writeFile(first, "v1");
    await writeFile(join(dir, "source-path"), JSON.stringify({ ...task, cwd, trackedFiles: [first] }));
    const normal = run(["task", "plan", "source-path", "--dry-run"]).data.frozen;
    assert.deepEqual(normal.plan.trackedFiles, [await realpath(first)]);
    const archived = structuredClone(content);
    archived.plan.cwd = cwd;
    archived.plan.trackedFiles = [first, second];
    const tracked = archived.files.find((item) => item.path.endsWith("/tracked"));
    tracked.path = first;
    archived.files.push({ ...tracked, path: second });
    const signed = () => ({ ...archived, digest: hash(archived) });
    await writeFile(join(dir, "archived"), JSON.stringify(signed()));
    assert.equal(run(["task", "run", "--plan", "archived", "--dry-run"]).data.planDigest, hash(archived));

    const { controllerJson } = await import("../dist/native-task-plan.js");
    const { data: child } = await controllerJson(
        ["__submit-window", join(dir, "store")],
        { frozen: signed(), budgetMs: 4500, deadlineMs: Date.now() + 10000 },
        undefined,
        new AbortController().signal,
        { ...process.env, PATH: dir, HGBENCH_NODE: join(dir, "unavailable") },
    );
    assert.equal(run(["task", "wait", "--id", child.taskId, "--timeout-ms", "10000"]).data.state, "completed");
    const { digest: timedDigest, ...timed } = JSON.parse(await readFile(join(child.evidenceDir, "plan.json")));
    assert.equal(timedDigest, hash(timed));
    assert.deepEqual(timed.plan, { ...archived.plan, timeoutMs: 4500 });
    assert.deepEqual(timed.files, archived.files);
    assert.deepEqual(await readFile(join(cwd, "observed")), Buffer.from(arg));

    await writeFile(first, "different bytes");
    const changed = "Tracked file changed: " + first;
    const checkpoint = ["task", "run", "--plan", "archived", "--request-id", "changed-archive"];
    assert.equal(run([...checkpoint, "--dry-run"], 5).error.message, changed);
    assert.deepEqual(run(checkpoint, 5).error, { code: "COMPONENT_CHANGED", message: changed, retryable: false });
    await assert.rejects(
        controllerJson(
            ["__submit-window", join(dir, "store")],
            { frozen: signed(), budgetMs: 4500, deadlineMs: Date.now() + 10000 },
            undefined,
            new AbortController().signal,
        ),
        { code: "COMPONENT_CHANGED", message: changed },
    );
    const failure = run(["task", "status", "--request-id", "changed-archive"]).data;
    assert.equal(failure.dispatched, false);
    assert.deepEqual(failure.error, { code: "TASK_SUBMISSION_FAILED", message: "Error: " + changed });
    assert.deepEqual(run([...checkpoint, "--detach"]).data.error, failure.error);

    archived.files.at(-1).path = first;
    await writeFile(join(dir, "collision"), JSON.stringify(signed()));
    assert.equal(run(["task", "run", "--plan", "collision", "--dry-run"], 5).error.code, "TASK_IDENTITY_INVALID");
    const high = arg.indexOf("\ud800");
    assert.notEqual(high, -1);
    plan.plan.command[4] = arg.slice(0, high) + "\ufffd" + arg.slice(high + 1);
    assert.notEqual(plan.plan.command[4], arg);
    assert.deepEqual(Buffer.from(plan.plan.command[4]), Buffer.from(arg));
    await writeFile(join(dir, "altered"), JSON.stringify(plan));
    assert.equal(run(["task", "run", "--plan", "altered", "--dry-run"], 5).error.code, "PLAN_DIGEST_MISMATCH");
});
