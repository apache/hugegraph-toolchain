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

import { mkdir, writeFile } from "node:fs/promises";
import { throughputPlanFact } from "./throughput-plan-source.js";
import { join, resolve, dirname } from "node:path";
import { execFile } from "node:child_process";
import { fileURLToPath } from "node:url";
import {
    runNativeThroughput,
    workflowFacts,
    checkProgressReply,
    calibrationFact,
    serveWorkflow,
    type InitializationEffect,
    type StageEffect,
    type CompletedStage,
} from "./native-schedule.js";
import { promisify } from "node:util";
import { z } from "zod";
import { inspectHttpInputWithDigest, validateHttpProfile, prepareHttpExecution } from "./http.js";
import { httpAnyProfileSchema, type HttpGoProfile, type HttpProfile } from "./http-contracts.js";
import { goBaseProfile } from "./http-go.js";
import type { HttpSuite } from "./http-suite.js";
import { runHttpProfile } from "./http-run.js";
import { cancelTask, followTask } from "./tasks.js";
import { BenchError, hash, readJson, nativeFileError } from "./io.js";
import { packageRoot } from "./plans.js";
import { completeHttpPreparation } from "./http-plan.js";
import { graphInitializationProfile } from "./graph.js";
type Profile = HttpProfile | HttpGoProfile;
type HttpThroughputOptions = {
    out: string;
    root: string;
    preset: string;
    settings?: string;
    cache?: string;
    dryRun?: boolean;
    budgetMs?: number;
    signal?: AbortSignal;
    calibrationOnly?: boolean;
    budgetMode?: "total" | "stage-sum";
    refreshCalibration?: boolean;
    track?: "http" | "graph";
};
export async function runHttpThroughput(file: string, options: HttpThroughputOptions) {
    const startedAtMs = Date.now();
    const track = options.track === "graph" ? "graph" : "http";
    let input: string, root: string;
    try {
        input = resolve(file);
        root = resolve(options.root);
    } catch (error) {
        // Preserve the first SDK diagnostic for malformed JavaScript arguments.
        const { throughputPresets } = await import("./throughput.js");
        if (!Object.hasOwn(throughputPresets, options.preset))
            throw new BenchError("THROUGHPUT_PRESET", "Use quick or standard");
        throw error;
    }
    const { signal, ...opts } = options;
    const facts = throughputFacts(input, options);
    try {
        return await runNativeThroughput(
            {
                file: input,
                root,
                track,
                node: process.execPath,
                startedAtMs,
                options: {
                    ...opts,
                    budgetMode: opts.budgetMode ?? "total",
                    dryRun: Boolean(opts.dryRun),
                    calibrationOnly: Boolean(opts.calibrationOnly),
                    refreshCalibration: Boolean(opts.refreshCalibration),
                    budgetMs: opts.budgetMs === undefined || Number.isSafeInteger(opts.budgetMs) ? opts.budgetMs : -1,
                },
            },
            facts,
            signal,
        );
    } finally {
        await facts.release();
    }
}
type ThroughputInput = { base: Profile; inputSha256: string; httpSuite?: HttpSuite };
async function sourceThroughputInput(inputFile: string, graph: boolean): Promise<ThroughputInput> {
    const input = await inspectHttpInputWithDigest(inputFile);
    let base = input.profile;
    if (base.schemaVersion === 2 && base.executor.hostIdentityGate)
        throw new BenchError(
            "THROUGHPUT_HOST_OBSERVER",
            "Use the controlled comparison workflow for profiles requiring host handshakes; no setting was disabled",
        );
    if (
        graph &&
        (!base.graph || base.schemaVersion !== 2 || base.cases.length !== 5 || base.cases.some((c) => !c.requestPool))
    )
        throw new BenchError(
            "GRAPH_SUITE",
            "Use graph prepare with the five independent reference pools and Go executor",
        );
    if (!graph && (base.graph || base.cases.some((c) => c.requestPool)))
        throw new BenchError("THROUGHPUT_TRACK", "Use graph run for a graph profile");
    if (graph) {
        const { verifyGraphProfile } = await import("./graph.js");
        verifyGraphProfile(base);
    }
    if (!graph && !base.benchmark)
        throw new BenchError(
            "THROUGHPUT_SUITE",
            "Use a generated HTTP Serving suite profile with independently verified answers",
        );
    if (base.schemaVersion === 2)
        base = {
            ...base,
            executor: {
                ...base.executor,
                binary: { ...base.executor.binary, path: resolve(dirname(inputFile), base.executor.binary.path) },
            },
        };
    base = {
        ...base,
        target: { ...base.target, evidenceFiles: base.target.evidenceFiles.map((f) => resolve(dirname(inputFile), f)) },
    };
    return { base, inputSha256: input.inputSha256, httpSuite: input.suite ?? undefined };
}
function planFact(file: string, options: HttpThroughputOptions) {
    const inputFile = resolve(file),
        graph = options.track === "graph";
    return async (step: any) => {
        if (step.action === "output-directory") return resolve(options.out);
        if (step.action === "source-input") return sourceThroughputInput(inputFile, graph);
        if (step.action === "source-settings") {
            const { resolveThroughputSettings, throughputSettingsSchema } = await import("./throughput.js");
            const schema = z.strictObject(throughputSettingsSchema.shape).partial();
            return resolveThroughputSettings(
                graph ? "graph" : "http",
                options.preset as Parameters<typeof resolveThroughputSettings>[1],
                options.settings ? await readJson(resolve(options.settings), schema, 65536) : undefined,
            );
        }
        if (step.action === "inspect-executor") {
            const engine = await import(join(packageRoot, "components/http/go-engine.mjs"));
            await engine.inspectGoBinary(step.value);
            return { verified: true };
        }
        return throughputPlanFact(step);
    };
}
type BoundPreview = {
    cacheKey: string;
    cache: string;
    targetInitialization?: { maxTraceBytes: number; budgetMs: number };
};
function requireComplete(completed?: CompletedStage) {
    if (completed?.partial)
        throw new BenchError(
            "THROUGHPUT_CHILD_PARTIAL",
            `${completed.label}: ${completed.execution?.reason ?? "Child did not complete; its full planned denominator and raw evidence are retained"}`.slice(
                0,
                1000,
            ),
        );
}
function workloadFacts(options: HttpThroughputOptions, base: Profile, preview: BoundPreview) {
    const root = resolve(options.root),
        directory = resolve(options.out);
    const { cacheKey: key, targetInitialization, cache } = preview;
    // Keep the live task handle for signal delivery even while its durable
    // acknowledgement is in flight. Go owns the attempt state and trace total.
    let activeTask: string | null = null,
        stopped = false;
    const onAbort = () => {
        stopped = true;
        if (activeTask) void cancelTask(root, activeTask);
    };
    async function followSourceTask(taskId: string, deadline: number) {
        activeTask = taskId;
        if (stopped) await cancelTask(root, taskId);
        const { state } = await followTask(root, taskId, deadline);
        activeTask = null;
        return { status: state };
    }
    // The analyzer remains the only reader of raw evidence.
    async function component(action: string, path: string, out: string, timeout: number) {
        const { stdout } = await promisify(execFile)(
            process.execPath,
            [join(packageRoot, "components/http/throughput-reader.mjs"), action, path, out],
            { timeout, maxBuffer: 8 * 1024 * 1024, killSignal: "SIGKILL" },
        );
        return JSON.parse(stdout);
    }

    let sourceDeadline = 0;
    async function stageEffect(step: StageEffect) {
        switch (step.action) {
            case "publish-profile": {
                const p = httpAnyProfileSchema.parse(step.candidate);
                validateHttpProfile(p.schemaVersion === 2 ? goBaseProfile(p) : p);
                await writeFile(step.file, JSON.stringify(p, null, 2) + "\n", { flag: "wx", mode: 0o600 });
                return {};
            }
            case "submit": {
                sourceDeadline = performance.now() + (step.limits.deadlineMs - Date.now());
                const run = await runHttpProfile(step.file, {
                    out: step.directory,
                    root,
                    budgetMs: step.limits.timeoutMs,
                    executionDeadlineMs: sourceDeadline,
                    signal: options.signal,
                });
                if (!("taskId" in run)) throw new Error("Missing child task identity");
                activeTask = run.taskId;
                return { taskId: activeTask, rawDirectory: run.rawDirectory };
            }
            case "follow":
                return followSourceTask(
                    step.taskId,
                    sourceDeadline || performance.now() + (step.limits.deadlineMs - Date.now()),
                );
            case "read-evidence": {
                activeTask = null;
                sourceDeadline = 0;
                const { analysis, traceBytes } = await component(
                    "analyze-stage",
                    step.directory,
                    "",
                    step.limits.timeoutMs,
                );
                return {
                    rows: analysis.runs,
                    verdict: analysis.verdict,
                    execution: analysis.execution,
                    serviceChecks: analysis.serviceChecks,
                    traceBytes,
                };
            }
        }
    }
    const traceBudget = targetInitialization?.maxTraceBytes;
    const rawDirectory = join(directory, "initialization/evidence");
    const profileFile = join(directory, "initialization.json");
    let profile: HttpGoProfile | undefined;
    const sourceProfile = () => (profile ??= graphInitializationProfile(base as HttpGoProfile, traceBudget!));
    async function initializationEffect(step: InitializationEffect) {
        switch (step.action) {
            case "prepare-initialization": {
                const prepared =
                    (await completeHttpPreparation(step.preparation, true)) ??
                    (await prepareHttpExecution({ profile: sourceProfile(), suite: null }, profileFile, rawDirectory, {
                        inPlace: true,
                        probeTraceBytes: traceBudget,
                        timeoutMs: targetInitialization!.budgetMs,
                        terminateGraceMs: 5000,
                    }));
                return { frozen: prepared.frozen };
            }
            case "follow":
                return followSourceTask(step.taskId, performance.now() + (step.limits.deadlineMs - Date.now()));
            case "verify-initialization":
                return { verified: await component("initialize", step.directory, "", step.limits.timeoutMs) };
        }
    }
    const cachedFile = join(cache, key + ".json");
    // Keep V8-specific input diagnostics and locale collation available to
    // the native calibration reader for source-defined metadata.
    async function calibrationSource(step: any, timeout?: number) {
        switch (step.action) {
            case "analyze": {
                if (timeout === undefined) throw new Error("Missing calibration reader budget");
                const { profile, runs } = await component("analyze", step.directory, "", timeout);
                return {
                    warmupMs: profile.warmupMs,
                    durationMs: profile.durationMs,
                    rate: profile.loads[0]?.ratePerSecond,
                    caseIds: profile.cases.map((c: { id: string }) => c.id),
                    graph: profile.graph,
                    traversalSource: profile.benchmark?.traversalSource,
                    runs,
                };
            }
            case "cache-directory":
                await mkdir(step.file, { recursive: true, mode: 0o700 });
                return {};
            case "read-cache":
                return readJson(cachedFile, z.record(z.string(), z.any()), 1024 * 1024);
            case "record-id":
                return step.record.caseId;
            case "provider-path":
                return join(step.root);
            case "digest":
                return hash(step.value);
            case "digest-text":
                return hash(Buffer.from(step.bytes, "base64").toString());
            case "file-error":
                throw nativeFileError(step.fault);
            case "parse-summary":
                JSON.parse(Buffer.from(step.bytes, "base64").toString());
                return {};
            case "provider-source": {
                const summary = JSON.parse(Buffer.from(step.summary, "base64").toString());
                const rows = Buffer.from(step.samples, "base64")
                    .toString()
                    .trim()
                    .split("\n")
                    .map((s) => JSON.parse(s));
                const errorFree = summary.status === "completed" && Object.values(summary.errors).every((v) => v === 0);
                const numeric = (v: unknown) => Math.max(-Number.MAX_VALUE, Math.min(Number.MAX_VALUE, Number(v)));
                return {
                    summary,
                    errorFree,
                    samples: errorFree
                        ? rows.map((s) => ({
                              index: numeric(s.index),
                              elapsedMs: numeric(s.elapsedMs),
                              averageCpuCores: numeric(s.averageCpuCores),
                              eventLoopUtilization: numeric(s.eventLoopUtilization),
                          }))
                        : [],
                };
            }
            default:
                throw new Error("Unknown calibration source action");
        }
    }
    options.signal?.addEventListener("abort", onAbort);
    if (options.signal?.aborted) onAbort();
    async function release() {
        try {
            if (activeTask) {
                await cancelTask(root, activeTask);
                await followTask(root, activeTask);
                activeTask = null;
            }
        } finally {
            options.signal?.removeEventListener("abort", onAbort);
        }
    }
    return {
        component,
        stageEffect,
        sourceProfile,
        initializationEffect,
        calibrationSource,
        release,
        childReleased: () => activeTask === null,
    };
}

// A native attempt requests domain-specific facts over a single pipe. A source
// exception is returned to that attempt so it can still clean up and report.
export function throughputDomain(file: string, opts: HttpThroughputOptions) {
    const plan = planFact(file, opts);
    let facts: ReturnType<typeof workloadFacts> | undefined;
    const handle = async (step: any) => {
        switch (step.action) {
            case "bind":
                if (facts) throw new Error("Workload facts already bound");
                facts = workloadFacts(opts, step.profile, step.preview);
                return {};
            case "diagnose":
                checkProgressReply(step.reply, opts.signal);
                requireComplete(step.reply.completedStage);
                throw new Error("Missing throughput outcome");
            case "release":
                await facts?.release();
                return {};
        }
        if (!facts) return plan(step);
        switch (step.action) {
            case "calibration-source":
                return calibrationFact(step, facts.calibrationSource);
            case "initialization-profile":
                return { value: facts.sourceProfile() };
            case "prepare-initialization":
            case "verify-initialization":
                return facts.initializationEffect(step);
            case "publish-profile":
            case "submit":
            case "follow":
            case "read-evidence":
                return facts.stageEffect(step);
            case "publish-report":
                try {
                    await facts.component("report", step.directory, step.output, step.limits.timeoutMs);
                    return { published: true };
                } catch (e) {
                    return { reportFailure: String(e) };
                }
            default:
                throw new Error("Unknown throughput fact");
        }
    };
    return {
        release: async () => facts?.release(),
        handle,
        childReleased: () => facts?.childReleased() ?? true,
    };
}

function throughputFacts(file: string, opts: HttpThroughputOptions) {
    const domain = throughputDomain(file, opts);
    return { release: domain.release, ...workflowFacts(domain.handle, "THROUGHPUT_FAILURE", domain.childReleased) };
}

if (process.argv[2] === "--throughput-facts" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await serveWorkflow(async ({ file, options }, signal, exchange) => {
        const facts = throughputFacts(file, { ...options, signal });
        try {
            await exchange({ node: process.execPath, version: process.version }, facts.respond);
        } finally {
            await facts.release();
        }
    });
}

if (process.argv[2] === "--throughput-adapter" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await serveWorkflow(
        ({ file, options }, signal) =>
            runHttpThroughput(file, {
                ...options,
                budgetMs: options.budgetMs === undefined ? undefined : Number(options.budgetMs),
                signal,
            }),
        { throughputWorker: true },
    );
}
