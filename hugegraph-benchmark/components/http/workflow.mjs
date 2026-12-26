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

import { spawn } from "node:child_process";
import { copyFile, mkdir, stat, readdir } from "node:fs/promises";
import { arch, cpus, hostname, platform, release, totalmem } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { argumentsFor, digest, entry, json, put, withHttpController } from "./common.mjs";
import { verifySuiteEvidence } from "./suite-evidence.mjs";
import { observeWorkflowProbe, probe } from "./probe.mjs";
import { report } from "./analyzer.mjs";

const componentRoot = dirname(fileURLToPath(import.meta.url));
// Direct component users can collect raw measurements without an installed
// controller. Both schedulers use the same workload actions.
async function sourceMeasurements(s, handle) {
    let remaining = s.maxTraceBytes;
    const probe = async (phase) => {
        if (!s.serviceChecks) return;
        const r = await handle({ action: "probe", phase, remainingTraceBytes: remaining });
        remaining -= r.bytes;
        if (remaining < 0) throw new Error("Probe exhausted workflow trace budget");
        if (!r.passed) throw new Error("HTTP service probe failed; inspect partial probe evidence");
    };
    await probe("preflight");
    let n = 0;
    for (let repeat = 0; repeat < s.repeats; repeat++)
        for (let c = 0; c < s.cases; c++)
            for (let load = 0; load < s.loads; load++) {
                if (remaining <= 0) return handle({ action: "failure", message: "Workflow trace budget exhausted" });
                const step = {
                    action: "measure",
                    id: "r" + String(++n).padStart(4, "0"),
                    case: c,
                    load,
                    repeat,
                    remainingTraceBytes: remaining,
                };
                await handle({ ...step, action: "prepare", writeRequest: true });
                const r = await handle(step);
                remaining -= r.bytes;
                if (remaining < 0) throw new Error("Workflow trace budget exceeded");
                await handle({ ...step, action: "completed" });
            }
    await probe("postcheck");
}

export async function runWorkflow(plan, { inPlace = false } = {}) {
    let cancelled = false,
        failure = null;
    const onSignal = () => {
        cancelled = true;
    };
    if (inPlace) {
        process.on("SIGTERM", onSignal);
        process.on("SIGINT", onSignal);
    }
    try {
        const output = inPlace ? plan : join(plan, "output");
        const profile = await json(join(plan, "profile.json"));
        const target = await json(join(plan, "target-evidence.json"));
        const go = profile.schemaVersion === 2 && profile.executor?.engine === "go-http-v1";
        const engine = go ? await import("./go-engine.mjs") : null;
        const executor = go ? await json(join(plan, "executor.json")) : null;
        if (go) engine.validateGoRegistration(executor, profile);
        let executeGo = null;
        if (go && !cancelled) {
            try {
                executeGo = await engine.createGoExecution(profile);
            } catch (error) {
                if (!cancelled) throw error;
            }
        }
        if (inPlace) await put(join(output, "execution-started.json"), { startedAt: new Date().toISOString() });
        else await mkdir(output, { mode: 0o700 });
        const files = new Set(),
            runs = [];
        const track = (file) => {
            files.add(file);
            return join(output, file);
        };
        for (const file of ["profile.json", "target-evidence.json", ...(go ? ["executor.json"] : [])]) {
            if (!inPlace) await copyFile(join(plan, file), track(file));
            else track(file);
        }
        if (profile.benchmark) {
            const lock = await json(join(plan, "benchmark/bundle.lock.json"));
            await verifySuiteEvidence(plan, profile);
            if (!inPlace) await mkdir(join(output, "benchmark"));
            for (const name of ["bundle.lock.json", ...lock.files.map((f) => f.path)]) {
                if (!inPlace) await copyFile(join(plan, "benchmark", name), track(`benchmark/${name}`));
                else track(`benchmark/${name}`);
            }
        }
        for (const folder of ["requests", "runs", "traces", "target"]) await mkdir(join(output, folder));
        for (const [i, file] of target.files.entries()) {
            const dest = track(`target/${i}.json`);
            await copyFile(file.path, dest);
            if ((await digest(dest)) !== file.sha256) throw new Error("Target evidence changed during copy");
        }
        await put(track("implementation.json"), {
            schemaVersion: go ? 2 : 1,
            ...(go ? { engine: "go-http-v1", executor } : {}),
            node: process.version,
            nodeExecutableSha256: await digest(process.execPath),
            hostname: hostname(),
            platform: platform(),
            release: release(),
            arch: arch(),
            cpus: cpus().length,
            cpuModel: cpus()[0]?.model,
            hostMemoryBytes: totalmem(),
            files: await Promise.all(
                [
                    "workflow.mjs",
                    "runner.mjs",
                    "trace-writer.mjs",
                    "direct-phase-clock.mjs",
                    "runner-sanity.mjs",
                    "phase-clock-reference.py",
                    "clock-correlation.mjs",
                    "analyzer.mjs",
                    "report-view.mjs",
                    "build-info.mjs",
                    "common.mjs",
                    "suite-evidence.mjs",
                    "probe.mjs",
                    ...(go ? ["go-engine.mjs"] : []),
                ].map(async (file) => ({ file, sha256: await digest(join(componentRoot, file)) })),
            ),
            timing: go
                ? "Go time.Time monotonic elapsed with raw Linux CLOCK_MONOTONIC brackets; host association requires new independent verification"
                : "Node performance.now per phase; raw hrtime brackets preserve actual boundaries including drain; host association requires separate verification",
            resourceIsolation: "External task/container/cgroup controls must be recorded separately",
            workflow: {
                layout: inPlace ? "in-place" : "planned-output",
                probes: go ? "registered Go runner per case" : "in-process",
                analysis: "in-process",
                goIdentity: go ? "once-per-workflow plus native pre-request identity in every Go process" : null,
            },
        });
        let unfinished = null;
        let completionError;
        async function child(args) {
            if (go) return executeGo(args);
            await new Promise((done, reject) => {
                const p = spawn(process.execPath, [join(componentRoot, "runner.mjs"), ...args], {
                    stdio: ["ignore", "inherit", "inherit"],
                });
                p.on("error", reject);
                p.on("close", (code, signal) =>
                    code === 0 ? done() : reject(new Error(`runner exited ${code} (${signal})`)),
                );
            });
        }
        async function runnerError({ message, code, path, args }) {
            const error = new Error(message);
            if (code) {
                const { nativeFileError } = await import("../../dist/io.js");
                Object.assign(error, {
                    errno: nativeFileError({ code, message }).errno,
                    code,
                    syscall: "spawn " + path,
                    path,
                    spawnargs: args,
                });
            }
            return error;
        }
        async function measure(step) {
            if (step.action === "file-error") {
                const { nativeFileError } = await import("../../dist/io.js");
                throw nativeFileError(step.fault);
            }
            if (step.action === "failure") {
                if (cancelled && step.message === "Workflow trace budget exhausted")
                    throw new Error("HTTP workflow cancelled");
                throw new Error(step.message);
            }
            if (step.action === "probe-open") return { start: !cancelled };
            if (step.action === "probe-case") {
                if (cancelled) throw new Error("HTTP workflow cancelled");
                if (go) return { dispatch: true };
                return observeWorkflowProbe(profile, step, join(output, step.phase), false);
            }
            if (step.action === "probe-observe") {
                if (step.childError) throw await runnerError(step.childError);
                return observeWorkflowProbe(profile, step, join(output, step.phase), true);
            }
            if (step.action === "probe-finished") {
                track(step.phase + "/result.json");
                for (const file of step.files) track(step.phase + "/" + file.path);
                return {};
            }
            if (step.action === "probe") {
                if (cancelled) return { bytes: 0, passed: true };
                const result = await probe(
                    profile,
                    step.phase,
                    join(output, step.phase),
                    step.remainingTraceBytes,
                    executeGo,
                );
                track(step.phase + "/result.json");
                for (const file of result.files) track(step.phase + "/" + file.path);
                return { bytes: result.traceBytes, passed: result.passed };
            }
            const { id, repeat } = step;
            const item = profile.cases[step.case],
                load = profile.loads[step.load];
            if (step.action === "completed") {
                runs.push(id);
                unfinished = null;
                process.stdout.write(
                    JSON.stringify({ event: "http-run-completed", id, case: item.id, load: load.id, repeat }) + "\n",
                );
                if (completionError) throw completionError;
                return {};
            }
            if (step.action === "launch") {
                if (cancelled) throw new Error("HTTP workflow cancelled");
                return { dispatch: true };
            }
            if (step.action !== "prepare" && step.action !== "measure" && step.action !== "observe")
                throw new Error("Unexpected measurement scheduler action");
            if (step.action !== "observe" && cancelled) throw new Error("HTTP workflow cancelled");
            const requestName = "requests/" + id + ".json",
                traceName = "traces/" + id + ".ndjson",
                resultName = "runs/" + id + ".json";
            if (step.action === "prepare") {
                const request = track(requestName);
                track(traceName);
                track(resultName);
                unfinished = { id, caseId: item.id, loadId: load.id, repeat, result: resultName };
                if (step.writeRequest)
                    await put(request, {
                        schemaVersion: go ? 2 : 1,
                        id,
                        profile,
                        case: item,
                        load,
                        repeat,
                        remainingTraceBytes: step.remainingTraceBytes,
                    });
                return { ready: true };
            }
            const request = join(output, requestName),
                trace = join(output, traceName),
                result = join(output, resultName);
            let childError;
            if (step.action === "observe") {
                if (step.childError) {
                    childError = await runnerError(step.childError);
                }
            } else {
                try {
                    await child(["--request", request, "--trace", trace, "--output", result]);
                } catch (error) {
                    childError = error;
                }
            }
            let observed;
            try {
                observed = await json(result);
            } catch (error) {
                throw childError ?? error;
            }
            // A failure receipt preserves partial raw data under result. It must
            // never enter measurement accounting, even if that nested phase started.
            if (go && observed?.kind === "http-go-run-failure")
                throw new Error(
                    `Go run ${id} failed: ${String(observed.error ?? "missing failure reason").slice(0, 700)}`,
                    { cause: childError },
                );
            if (!Array.isArray(observed?.phases)) throw childError ?? new Error(`Run ${id} has no phase records`);
            if (go && profile.executor.hostIdentityGate) {
                await engine.verifyGoIdentityGates(result, observed, profile);
                for (const path of engine.goIdentityFiles(`runs/${id}.json`)) track(path);
            }
            // A cancelled warmup has no measurement; retain it as unfinished data,
            // without manufacturing a measurement row or changing the denominator.
            if (!observed.phases.some((phase) => phase.name === "measurement"))
                throw childError ?? new Error("Measurement was not started");
            completionError =
                childError ??
                (observed.phases.some((phase) => phase.cancelled) ? new Error("HTTP run was cancelled") : undefined);
            return { bytes: observed.traceBytes };
        }
        try {
            const settings = {
                cases: profile.cases.length,
                loads: profile.loads.length,
                repeats: profile.repeats,
                serviceChecks: Boolean(profile.serviceChecks),
                maxTraceBytes: profile.maxTraceBytes,
            };
            await withHttpController(
                ["__http-measurement"],
                "HTTP measurement scheduler",
                async (request) => {
                    let step = await request({
                        directory: resolve(output),
                        node: process.execPath,
                        component: componentRoot,
                        profile,
                    });
                    while (step.action !== "done") step = await request(await measure(step));
                },
                () => sourceMeasurements(settings, measure),
            );
            if (cancelled) throw new Error("HTTP workflow cancelled");
        } catch (error) {
            if (!inPlace) throw error;
            failure = String(error).slice(0, 1000);
        }
        async function sealSource() {
            // Preserve failed/cancelled probe artifacts too; only the analyzer decides
            // which complete records can be verified and displayed as observations.
            if (failure)
                for (const phase of ["preflight", "postcheck"]) {
                    try {
                        for (const name of await readdir(join(output, phase)))
                            if (/^(result\.json|p\d{4}\.(json|ndjson|request\.json))$/.test(name))
                                track(`${phase}/${name}`);
                    } catch (error) {
                        if (error.code !== "ENOENT") throw error;
                    }
                }
            const inventory = [];
            for (const path of files) {
                try {
                    inventory.push({
                        path,
                        sha256: await digest(join(output, path)),
                        bytes: (await stat(join(output, path))).size,
                    });
                } catch (error) {
                    if (error.code !== "ENOENT") throw error;
                }
            }
            const completed = new Set(runs);
            const partialFiles = failure
                ? inventory.filter((f) => {
                      const match = /^(requests|runs|traces)\/(r\d{4})\./.exec(f.path);
                      return match && !completed.has(match[2]);
                  })
                : [];
            const partialNames = new Set(partialFiles.map((f) => f.path));
            await put(join(output, "raw.lock.json"), {
                schemaVersion: go ? 3 : 2,
                ...(go ? { engine: "go-http-v1" } : {}),
                kind: "http-raw-evidence",
                serviceChecks: Boolean(profile.serviceChecks),
                runs,
                files: inventory.filter((f) => !partialNames.has(f.path)),
                ...(inPlace
                    ? {
                          execution: {
                              state: failure ? "partial" : "complete",
                              reason: failure,
                              ...(unfinished ? { unfinished } : {}),
                              plannedRuns: profile.cases.length * profile.loads.length * profile.repeats,
                          },
                          partialFiles,
                      }
                    : {}),
            });
            const manifestSHA = await digest(join(output, "raw.lock.json"));
            await report(output, join(output, "analysis"));
            if ((await digest(join(output, "raw.lock.json"))) !== manifestSHA)
                throw new Error("Raw manifest changed during analysis");
            await put(join(output, failure ? "partial.json" : "completed.json"), {
                schemaVersion: 1,
                kind: failure ? "http-workflow-partial" : "http-workflow-completed",
                runs: runs.length,
                rawManifestSha256: manifestSHA,
                reportSha256: await digest(join(output, "analysis/report.json")),
                reason: failure,
                performanceAccepted: false,
            });
        }
        await withHttpController(
            ["__http-seal", resolve(output)],
            "HTTP evidence writer",
            async (request) => {
                let reply = await request({
                    go,
                    inPlace,
                    serviceChecks: Boolean(profile.serviceChecks),
                    runs,
                    files: [...files],
                    plannedRuns: profile.cases.length * profile.loads.length * profile.repeats,
                    reason: failure,
                    unfinished,
                });
                if (reply.action === "report") {
                    await report(output, join(output, "analysis"));
                    reply = await request({ reported: true });
                }
                if (reply.action === "file-error") {
                    const { nativeFileError } = await import("../../dist/io.js");
                    throw nativeFileError(reply.fault);
                }
                if (reply.action !== "done") throw new Error(reply.message ?? "Unexpected workflow seal response");
            },
            sealSource,
        );
        if (failure) throw new Error(failure);
    } finally {
        if (inPlace) {
            process.removeListener("SIGTERM", onSignal);
            process.removeListener("SIGINT", onSignal);
        }
    }
}
if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href)
    await entry(async () => {
        const flat = process.argv.includes("--layout");
        const args = argumentsFor(flat ? ["--plan", "--layout"] : ["--plan"]);
        if (flat && args["--layout"] !== "in-place") throw new Error("Unknown HTTP layout");
        await runWorkflow(resolve(args["--plan"]), { inPlace: flat });
    }, "HTTP workflow: --plan NEW-plan [--layout in-place]\nOne execution, shared probes/analysis, independent measurement processes; task owns cancellation.");
