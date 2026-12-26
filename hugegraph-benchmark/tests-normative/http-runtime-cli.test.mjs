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
import { mkdtemp, writeFile, readFile, rm, access } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { setTimeout as delay } from "node:timers/promises";
import { controllerPath } from "../dist/native-controller.js";
import { httpRuntimeProvenanceSpecSchema } from "../dist/http-runtime-contracts.js";
const exec = promisify(execFile),
    cli = resolve("dist/cli.js"),
    MiB = 1024 * 1024;
const spec = () => ({
    schemaVersion: 1,
    kind: "http-runtime-provenance-spec",
    sourceOrigin: "linux-procfs",
    budgets: {
        wallMs: 60000,
        commandMs: 5000,
        handshakeMs: 10000,
        cleanupMs: 5000,
        maxRawBytes: 256 * 1024,
        maxEvidenceBytes: 8 * MiB,
        maxExecutableBytes: 256 * MiB,
        maxHashBytes: 768 * MiB,
    },
    container: { cpus: 0.25, memoryBytes: 128 * MiB, pids: 32, tmpfsBytes: 8 * MiB },
});
const invoke = (args, options = {}) =>
    exec(process.execPath, [cli, "http", "runtime", ...args], { timeout: 10000, maxBuffer: 2 * MiB, ...options });

test("runtime CLI help and schema expose effects, original identity and explicit budgets without execution", async () => {
    for (const action of [undefined, "probe", "verify", "stop"])
        assert.match((await invoke([...(action ? [action] : []), "--help"])).stdout, /runtime|probe|proof/);
    const schema = JSON.parse((await exec(process.execPath, [cli, "schema", "http-runtime-provenance-spec"])).stdout);
    assert.equal(schema.ok, true);
    assert.equal(schema.data.additionalProperties, false);
    assert.deepEqual(httpRuntimeProvenanceSpecSchema.parse(spec()), spec());
    for (const changed of [
        { ...spec(), command: ["arbitrary"] },
        { ...spec(), sourceOrigin: "fixture" },
        { ...spec(), budgets: { ...spec().budgets, wallMs: 5000 } },
        { ...spec(), budgets: { ...spec().budgets, cleanupMs: 10001 } },
        { ...spec(), container: { ...spec().container, pids: 128 } },
    ])
        assert.equal(httpRuntimeProvenanceSpecSchema.safeParse(changed).success, false);
});

test("invalid runtime spec refuses before invoking the component or creating an output", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-runtime-cli-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const input = join(root, "invalid.json"),
        output = join(root, "proof");
    await writeFile(input, JSON.stringify({ ...spec(), command: ["not-allowed"] }));
    await assert.rejects(
        invoke(["probe", input, "--runtime", join(root, "missing-runtime"), "--out", output], {
            env: { ...process.env, HGBENCH_PYTHON: join(root, "missing-component-runtime") },
        }),
        (error) => {
            assert.equal(error.code, 2);
            assert.equal(JSON.parse(error.stdout).error.code, "SCHEMA_INVALID");
            return true;
        },
    );
    await assert.rejects(access(output));
});

test("runtime controller rejects malformed component envelopes and preserves declared component failures", async (t) => {
    const root = await mkdtemp(join(tmpdir(), "hgbench-runtime-protocol-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    for (const [id, raw, exitCode, expected] of [
        ["null", "null", 0, "HTTP_RUNTIME_PROTOCOL"],
        ["array", "[]", 0, "HTTP_RUNTIME_PROTOCOL"],
        ["data-array", '{"ok":true,"data":[]}', 0, "HTTP_RUNTIME_PROTOCOL"],
        ["component-failure", '{"ok":false,"error":{"code":"PROBE_IDENTITY_CHANGED"}}', 6, "HTTP_RUNTIME_FAILED"],
    ]) {
        const fake = join(root, id);
        await writeFile(
            fake,
            `#!${process.execPath}\nprocess.stdout.write(${JSON.stringify(raw)}); process.exitCode=${exitCode};\n`,
            { mode: 0o700 },
        );
        await assert.rejects(
            invoke(["verify", join(root, "proof")], { env: { ...process.env, HGBENCH_PYTHON: fake } }),
            (error) => {
                const reply = JSON.parse(error.stdout);
                assert.equal(reply.error.code, expected);
                assert.equal(error.code, 6);
                if (id === "component-failure") assert.equal(reply.error.details.code, "PROBE_IDENTITY_CHANGED");
                return true;
            },
        );
    }
});

test("native runtime controls the original component with the same arguments and combined output cap", async (t) => {
    if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX process groups");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-runtime-native-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const program = join(dir, "python"),
        file = join(dir, "settings.json"),
        runtime = join(dir, "runtime.json"),
        out = join(dir, "proof");
    await writeFile(file, JSON.stringify(spec()));
    await writeFile(
        program,
        `#!/usr/bin/env python3
import json, os, sys
if os.environ.get("FILL_BOTH"):
    sys.stderr.write("!" * (600 * 1024))
    sys.stderr.flush()
    sys.stdout.write("x" * (600 * 1024))
else:
    print(json.dumps({"ok":True,"data":{"args":sys.argv[1:]}}))
`,
        { mode: 0o700 },
    );
    const env = { ...process.env, HGBENCH_PYTHON: program, HGBENCH_NODE: join(dir, "absent-node") };
    for (const args of [
        ["describe"],
        ["verify", out],
        ["stop", out],
        ["probe", file, "--runtime", runtime, "--out", out],
    ]) {
        const result = JSON.parse((await exec(controllerPath, ["http", "runtime", ...args], { env })).stdout);
        assert.equal(result.data.args[0], "-B");
        assert.equal(result.data.args[1], resolve("components/http/runtime-provenance.py"));
        const after =
            args[0] === "probe"
                ? ["--spec", file, "--runtime", runtime, "--out", out]
                : args[1]
                  ? ["--proof", out]
                  : [];
        assert.deepEqual(result.data.args.slice(2), [args[0], ...after]);
        assert.deepEqual(
            result.nextActions,
            args[0] === "probe" ? [{ kind: "read", argv: ["hgbench", "http", "runtime", "verify", out] }] : [],
        );
    }
    await assert.rejects(
        exec(controllerPath, ["http", "runtime", "describe"], { env: { ...env, FILL_BOTH: "yes" } }),
        (e) => e.code === 6 && JSON.parse(e.stdout).error.code === "HTTP_RUNTIME_OUTPUT",
    );
});
test(
    "runtime CLI signals and SDK owner loss clean up only their component process group",
    { timeout: 30000 },
    async (t) => {
        if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX process groups");
        const dir = await mkdtemp(join(tmpdir(), "hgbench-runtime-signals-"));
        t.after(() => rm(dir, { recursive: true, force: true }));
        const python = join(dir, "python");
        await writeFile(
            python,
            `#!/usr/bin/env python3
import os, pathlib, signal, subprocess, sys, time
worker=subprocess.Popen([sys.executable,"-c","import time; time.sleep(60)"])
def finish(sig, frame):
    worker.wait()
    pathlib.Path(os.environ["MARKER"]+".stopped").write_text(str(worker.pid))
    sys.exit(0)
signal.signal(signal.SIGTERM,finish)
pathlib.Path(os.environ["MARKER"]).write_text(str(worker.pid))
time.sleep(60)
`,
            { mode: 0o700 },
        );
        const sdk =
            'import {httpRuntimeAction} from "./dist/http-runtime.js"; try {await httpRuntimeAction("describe")} catch(e){console.log(JSON.stringify({code:e.code,message:e.message}));process.exitCode=e.exitCode}';
        for (const [entry, sig] of [
            ["cli", "SIGINT"],
            ["cli", "SIGKILL"],
            ["sdk", "SIGTERM"],
            ["sdk", "SIGKILL"],
        ]) {
            const marker = join(dir, entry + sig),
                env = { ...process.env, HGBENCH_PYTHON: python, MARKER: marker };
            const child =
                entry === "cli"
                    ? exec(controllerPath, ["http", "runtime", "describe"], { env })
                    : exec(process.execPath, ["--input-type=module", "-e", sdk], { env });
            const result = child.catch((e) => e);
            t.after(() => child.child.kill());
            const readMarker = async (path) => {
                const bound = AbortSignal.timeout(6000);
                for (;;) {
                    try {
                        const pid = Number(await readFile(path, "utf8"));
                        if (pid > 0) return pid;
                    } catch (e) {
                        if (e.code !== "ENOENT") throw e;
                    }
                    await delay(25, null, { signal: bound });
                }
            };
            const pid = await readMarker(marker);
            assert(child.child.kill(sig));
            const ended = await result;
            if (sig === "SIGKILL") assert.equal(ended.signal, sig);
            else {
                assert.equal(ended.code, sig === "SIGINT" ? 130 : 143);
                const reply = JSON.parse(ended.stdout);
                assert.equal((reply.error ?? reply).code, "HTTP_RUNTIME_CANCELLED");
            }
            assert.equal(await readMarker(marker + ".stopped"), pid);
            assert.throws(() => process.kill(pid, 0), { code: "ESRCH" });
        }
    },
);

test("capacity and calibration CLI read the live workflow through Go without a Node launcher", async (t) => {
    if (!["linux", "darwin"].includes(process.platform)) return t.skip("POSIX supervisors");
    const dir = await mkdtemp(join(tmpdir(), "hgbench-grouped-http-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const python = join(dir, "python"),
        attempt = join(dir, "original");
    await writeFile(
        python,
        `#!/usr/bin/env python3
import json, os, sys
print(json.dumps({"ok":True,"data":{"name":os.path.basename(sys.argv[2]),"args":sys.argv[3:]}}))
`,
        { mode: 0o700 },
    );
    const env = { ...process.env, HGBENCH_PYTHON: python, HGBENCH_NODE: join(dir, "missing-node") };
    for (const family of ["capacity", "calibration"]) {
        for (const action of ["describe", "status", "stop"]) {
            const args = ["http", family, action, ...(action === "describe" ? [] : [attempt])];
            const result = JSON.parse((await exec(controllerPath, args, { env })).stdout);
            assert.equal(result.command, args.slice(0, 3).join("."));
            const data =
                action === "describe" ? result.data[family === "capacity" ? "executor" : "workflow"] : result.data;
            assert.deepEqual(data, {
                name: family + "-workflow.py",
                args: [action, ...(action === "describe" ? [] : ["--attempt", attempt])],
            });
        }
    }
    await writeFile(python, "#!/usr/bin/env python3\nprint('null')\n");
    await assert.rejects(
        exec(controllerPath, ["http", "capacity", "status", attempt], { env }),
        (e) => e.code === 6 && JSON.parse(e.stdout).error.code === "HTTP_CAPACITY_PROTOCOL",
    );
});

test(
    "Go reports option and runtime schema problems before any execution, without a JS interpreter",
    { skip: process.platform === "win32" },
    async (t) => {
        const root = await mkdtemp(join(tmpdir(), "hgbench-native-options-"));
        t.after(() => rm(root, { recursive: true, force: true }));
        const input = join(root, "input.json"),
            out = join(root, "out");
        const env = {
            ...process.env,
            PATH: root,
            HGBENCH_NODE: join(root, "missing-node"),
            HGBENCH_PYTHON: join(root, "missing-python"),
        };
        async function check(args) {
            const result = async (program, params, options = {}) =>
                exec(program, params, options).then(
                    () => assert.fail("unexpected success"),
                    (e) => ({ status: e.code, body: JSON.parse(e.stdout) }),
                );
            const original = await result(process.execPath, [resolve("dist/legacy-cli.js"), ...args]);
            assert.equal(original.status, 2);
            assert.deepEqual(await result(controllerPath, args, { env }), original);
        }
        for (const change of [
            { command: ["not-allowed"] },
            { ...spec(), budgets: { ...spec().budgets, wallMs: 5000, cleanupMs: 10001 } },
            { ...spec(), sourceOrigin: "fixture" },
            { ...spec(), container: { pids: "16", keys: [] } },
            {},
        ]) {
            await writeFile(input, JSON.stringify(change));
            await check(["http", "runtime", "probe", input, "--runtime", input, "--out", out]);
        }
        for (const flags of [
            ["--preset", "fast"],
            ["--budget-mode", "bad"],
            ...["0", "1.5", "604800001", "abc", "Infinity", "1e20"].map((n) => ["--budget-ms", n]),
        ]) {
            await check(["http", "preset", "plan", "--project", input, "--out", out, ...flags]);
        }
        await assert.rejects(access(out), { code: "ENOENT" });
    },
);
