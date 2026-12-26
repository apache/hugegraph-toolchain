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
import { createInterface } from "node:readline";
import { BenchError, errorInfo, nativeFileError } from "./io.js";
import type { ThroughputPoint } from "./throughput.js";
import type { NativeHTTPPreparation } from "./http-plan.js";
import { controllerPath } from "./native-controller.js";

// Each action is acknowledged only after the adapter returns. Disconnects and
// exceptions close the pipe without advancing the native schedule.
export async function runNativeSchedule<T = void>(
    command:
        | "__schedule"
        | "__import-schedule"
        | "__graph-schema"
        | "__graph-import-binding"
        | "__throughput-plan"
        | "__calibration-cache"
        | "__calibration-record"
        | "__calibration-provider"
        | "__graph-project-schedule"
        | "__comparison-publish"
        | "__protocol-read"
        | "__protocol-checkpoint"
        | "__protocol-artifacts"
        | "__loader-installation",
    settings: unknown,
    handle: (step: any) => Promise<unknown>,
    signal?: AbortSignal,
): Promise<T> {
    return withNativePipe(command, (lines, reply) => exchangeSchedule<T>(settings, lines, reply, handle), signal);
}

export type PrepareThroughputStage = (spec: Record<string, unknown>) => Promise<{
    entry: { label: string; profileFile: string };
    candidate?: unknown;
}>;
export type ReadThroughputBudget = {
    (purpose: "child" | "init-submit"): Promise<{ timeoutMs: number; deadlineMs: number }>;
    (purpose: "provider"): Promise<{ timeoutMs: number; startupMs: number }>;
    (purpose: "reader" | "report"): Promise<{ timeoutMs: number }>;
};
export type StageEffect =
    | { action: "publish-profile"; file: string; candidate: unknown }
    | { action: "submit"; file: string; directory: string; limits: { deadlineMs: number; timeoutMs: number } }
    | { action: "follow"; taskId: string; limits: { deadlineMs: number } }
    | { action: "read-evidence"; directory: string; limits: { timeoutMs: number } };
export type InitializationEffect =
    | { action: "prepare-initialization"; preparation: NativeHTTPPreparation }
    | Extract<StageEffect, { action: "follow" }>
    | { action: "verify-initialization"; directory: string; limits: { timeoutMs: number } };
export type CompletedStage = {
    label: string;
    rawDirectory: string;
    runs: unknown[];
    points: ThroughputPoint[];
    partial: boolean;
    execution?: { reason?: string };
};
type CalibrationSource = (fact: any, timeout?: number) => Promise<unknown>;
type CalibrationEffect = {
    action: "calibration-source";
    operation: "check-calibration" | "finish-calibration";
    fact: { action: string };
    limits?: { timeoutMs: number };
};
export async function calibrationFact(step: CalibrationEffect, source: CalibrationSource) {
    try {
        return { value: await source(step.fact, step.limits?.timeoutMs) };
    } catch (e) {
        if (step.operation !== "check-calibration" || step.fact.action === "cache-directory") throw e;
        const code = (e as NodeJS.ErrnoException)?.code;
        return { diagnostic: { text: String(e), code: typeof code === "string" ? code : undefined } };
    }
}

export type ThroughputRuntime = {
    finish: (
        failure: { code: string; message: string } | undefined,
        elapsedMs: number,
        publish: (directory: string, output: string, timeout: number) => Promise<unknown>,
    ) => Promise<void>;
    runCalibration: (
        cases: unknown[],
        source: CalibrationSource,
        effect: (step: StageEffect) => Promise<Record<string, unknown>>,
    ) => Promise<CompletedStage | undefined>;
    calibration: (action: "check-calibration" | "finish-calibration", source: CalibrationSource) => Promise<boolean>;
    startProvider: (representativeIds?: string[]) => Promise<string>;
    stopProvider: () => Promise<void>;
    runInitialization: (
        effect: (step: InitializationEffect) => Promise<Record<string, unknown>>,
    ) => Promise<Record<string, unknown>>;
    runStage: (
        spec: Record<string, unknown>,
        effect: (step: StageEffect) => Promise<Record<string, unknown>>,
    ) => Promise<CompletedStage>;
    freezeInitialization: () => Promise<NativeHTTPPreparation>;
    verifyInitialization: () => Promise<Record<string, unknown> | undefined>;
    prepareInitialization: (source: () => unknown) => Promise<void>;
    budget: ReadThroughputBudget;
    followChild: () => Promise<string | undefined>;
};
type ProgressUpdate = (action: string, fields?: Record<string, unknown>) => Promise<number>;

export function checkProgressReply(r: any, signal?: AbortSignal) {
    if (r.providerFailure) throw new Error(r.providerFailure);
    if (r.file) throw nativeFileError(r.file);
    if (r.aborted) {
        signal?.throwIfAborted();
        throw new BenchError("THROUGHPUT_CANCELLED", "Stopped before submission");
    }
    if (r.error)
        throw new BenchError(r.error.code, r.error.message, r.error.exitCode, r.retryable ?? false, r.error.details);
}

// A live attempt has one writer. Keep the exchange open across workload calls,
// including cancellation cleanup and report failures, until the final readback.
export async function withThroughputProgress(
    start: unknown,
    run: (update: ProgressUpdate, prepare: PrepareThroughputStage, runtime: ThroughputRuntime) => Promise<void>,
    signal?: AbortSignal,
): Promise<any> {
    return withNativePipe("__throughput-progress", async (lines, send) => {
        const frames = lines[Symbol.asyncIterator]();
        const request = async (value: unknown) => {
            await send(value);
            const line = await frames.next();
            if (line.done) throw new Error("Throughput state writer disconnected");
            const r = JSON.parse(line.value);
            checkProgressReply(r, signal);
            return r;
        };
        async function runEffects<T>(command: object, effect: (step: T) => Promise<Record<string, unknown>>) {
            let frame = await request({ ...command, cancelled: signal?.aborted });
            while (frame.stageEffect) {
                let ack: Record<string, unknown>;
                try {
                    ack = await effect(frame.stageEffect);
                } catch (error) {
                    await request({ action: frame.stageEffect.action, failed: true });
                    throw error;
                }
                frame = await request({
                    ...ack,
                    action: frame.stageEffect.action,
                    cancelled: signal?.aborted,
                });
            }

            return frame;
        }
        await request(start);
        const abortWork = () => {
            void send("abort-work").catch(() => {});
        };
        signal?.addEventListener("abort", abortWork, { once: true });
        if (signal?.aborted) abortWork();
        try {
            await run(
                async (action, fields) =>
                    (await request({ action, ...fields, cancelled: signal?.aborted })).usedTraceBytes,
                async (prepare) =>
                    (await request({ action: "prepare-stage", prepare, cancelled: signal?.aborted })).stage,
                {
                    finish: async (failure, elapsedMs, publish) => {
                        await runEffects(
                            { action: "finish-run", failure, elapsedMs },
                            async (step: {
                                action: string;
                                directory: string;
                                output: string;
                                limits: { timeoutMs: number };
                            }) => {
                                if (step.action !== "publish-report") throw new Error("Unknown report operation");
                                try {
                                    await publish(step.directory, step.output, step.limits.timeoutMs);
                                    return { published: true };
                                } catch (error) {
                                    return { reportFailure: String(error) };
                                }
                            },
                        );
                    },
                    runCalibration: async (cases, source, effect) => {
                        const frame = await runEffects(
                            { action: "run-calibration", cases, node: process.execPath },
                            (step: StageEffect | CalibrationEffect) =>
                                step.action === "calibration-source" ? calibrationFact(step, source) : effect(step),
                        );
                        if (!frame.calibrationReady && !frame.completedStage?.partial)
                            throw new Error("Missing throughput calibration acknowledgement");
                        return frame.completedStage;
                    },
                    calibration: async (action, source) => {
                        const result = await runEffects({ action }, (step: CalibrationEffect) =>
                            calibrationFact(step, source),
                        );
                        return result.cacheHit === true;
                    },
                    startProvider: async (representativeIDs) => {
                        const ready = await request({
                            action: "start-provider",
                            node: process.execPath,
                            representativeIDs,
                            cancelled: signal?.aborted,
                        });
                        return JSON.parse(ready.providerLine).endpoint;
                    },
                    stopProvider: async () => {
                        await request({ action: "stop-provider" });
                    },
                    runStage: async (prepare, effect) => {
                        const frame = await runEffects({ action: "run-stage", prepare }, effect);
                        if (!frame.completedStage) throw new Error("Missing throughput stage acknowledgement");
                        return frame.completedStage;
                    },
                    runInitialization: async (effect) => {
                        const frame = await runEffects(
                            { action: "run-initialization", node: process.execPath },
                            effect,
                        );
                        if (!frame.verifiedInitialization) throw new Error("Missing initialization verification");
                        return frame.verifiedInitialization;
                    },
                    verifyInitialization: async () =>
                        (await request({ action: "verify-initialization" })).verifiedInitialization,
                    freezeInitialization: async () =>
                        (await request({ action: "freeze-initialization", node: process.execPath })).preparation,
                    prepareInitialization: async (source) => {
                        const action = "prepare-initialization";
                        const r = await request({ action, cancelled: signal?.aborted });
                        if (r.needsSource) await request({ action, sourceProfile: source() });
                    },
                    budget: async (purpose) =>
                        (await request({ action: "time-budget", purpose, cancelled: signal?.aborted })).limits,
                    followChild: async () =>
                        (await request({ action: "follow-child", cancelled: signal?.aborted })).childState,
                },
            );
            return (await request({ action: "result" })).state;
        } finally {
            signal?.removeEventListener("abort", abortWork);
        }
    });
}

export function workflowFacts(
    handle: (step: any) => Promise<unknown>,
    fallbackCode: string,
    childReleased = () => true,
) {
    let lastException: { error: unknown } | undefined;
    return {
        lastException: () => lastException,
        respond: async (step: any) => {
            try {
                return { value: await handle(step), childReleased: childReleased() };
            } catch (e) {
                lastException = { error: e };
                const fault = errorInfo(e);
                return {
                    fault: {
                        code: fault.code,
                        message: fault.message,
                        exitCode: fault.exitCode,
                        retryable: fault.retryable,
                        details: fault.details,
                        runCode: e instanceof BenchError ? e.code : fallbackCode,
                        text: String(e),
                    },
                    childReleased: childReleased(),
                };
            }
        },
    };
}

// Send cancellation independently of domain replies. A caller can still read
// the terminal state and keep the exact source exception on planning failures.
export function runNativeWorkflow<T>(
    command:
        | "__throughput-sdk"
        | "__graph-project-sdk"
        | "__graph-import-sdk"
        | "__freeze-fixture-plan"
        | "__throughput-report-sdk"
        | "__offline-report-sdk",
    request: unknown,
    facts: { respond(step: any): Promise<unknown>; lastException(): { error: unknown } | undefined },
    signal?: AbortSignal,
): Promise<T> {
    return withNativePipe(command, async (lines, send) => {
        await send(request);
        const abort = () => {
            void send("abort-work").catch(() => {});
        };
        signal?.addEventListener("abort", abort, { once: true });
        if (signal?.aborted) abort();
        try {
            for await (const line of lines) {
                const step = JSON.parse(line);
                if (step.$result) return step.$result;
                if (step.$failure) {
                    const f = step.$failure;
                    const source = f.source && facts.lastException();
                    if (source) throw source.error;
                    throw new BenchError(f.code, f.message, f.exitCode, f.retryable, f.details);
                }
                await send(await facts.respond(step));
            }
            const owner = {
                "__offline-report-sdk": "Offline report controller",
                "__throughput-report-sdk": "Throughput evidence reader",
                "__freeze-fixture-plan": "Fixture planner",
                "__throughput-sdk": "Throughput worker",
                "__graph-import-sdk": "Graph import worker",
                "__graph-project-sdk": "Graph project worker",
            }[command];
            throw new Error(`${owner} disconnected before returning its result`);
        } finally {
            signal?.removeEventListener("abort", abort);
        }
    });
}

export function runNativeThroughput(
    request: unknown,
    facts: Parameters<typeof runNativeWorkflow>[2],
    signal?: AbortSignal,
) {
    return runNativeWorkflow<any>("__throughput-sdk", request, facts, signal);
}
async function withNativePipe<T>(
    command: string,
    work: (lines: AsyncIterable<string>, send: (value: unknown) => Promise<void>) => Promise<T>,
    signal?: AbortSignal,
): Promise<T> {
    signal?.throwIfAborted();
    const ownsWorkflow =
        command === "__throughput-progress" ||
        command === "__throughput-sdk" ||
        command === "__graph-project-sdk" ||
        command === "__graph-import-sdk";
    const child = spawn(controllerPath, [command], {
        stdio: ["pipe", "pipe", "inherit"],
        ...(command === "__graph-schema" || command === "__freeze-fixture-plan" || ownsWorkflow
            ? {
                  env: {
                      ...process.env,
                      HGBENCH_NODE: process.execPath,
                      ...(ownsWorkflow && command !== "__graph-import-sdk"
                          ? { HGBENCH_LAUNCHER_NODE_VERSION: process.version }
                          : {}),
                  },
              }
            : {}),
    });
    const closed = new Promise<number | null>((resolve, reject) => {
        child.once("error", reject);
        child.once("close", resolve);
    });
    // A spawn failure may arrive while readline is still waiting for EOF.
    void closed.catch(() => {});
    const lines = createInterface({ input: child.stdout, crlfDelay: Infinity });
    const reply = (value: unknown) =>
        new Promise<void>((resolve, reject) => {
            child.stdin.write(JSON.stringify(value) + "\n", (err) => (err ? reject(err) : resolve()));
        });
    child.stdin.on("error", () => {}); // write callbacks and the child exit carry pipe failures.
    const abort = () => {
        child.stdin.destroy();
    };
    signal?.addEventListener("abort", abort, { once: true });
    if (signal?.aborted) abort();
    try {
        const result = await work(lines, reply);
        child.stdin.end();
        if ((await closed) !== 0) throw new Error("Shared scheduler failed");
        return result;
    } catch (error) {
        signal?.throwIfAborted();
        throw error;
    } finally {
        signal?.removeEventListener("abort", abort);
        lines.close();
        child.stdin.destroy();
        // The provider owner observes EOF and reaps its child before exiting.
        if (command !== "__calibration-provider" && !ownsWorkflow) child.kill();
        await closed;
    }
}

// The npm library starts a controller child. In the native CLI the controller
// is already running and uses this same exchange with its workload adapter.
export async function exchangeSchedule<T>(
    settings: unknown,
    lines: AsyncIterable<string>,
    reply: (value: unknown) => Promise<void>,
    handle: (step: any) => Promise<unknown>,
): Promise<T> {
    await reply(settings);
    const input = lines[Symbol.asyncIterator]();
    for (;;) {
        const line = await input.next();
        if (line.done) throw new Error("Shared scheduler exited before completion");
        const step = JSON.parse(line.value);
        if (step.action === "done") return step.result as T;
        if (step.action === "error") throw new BenchError(step.code, step.message, step.exitCode, false, step.details);
        await reply(await handle(step));
    }
}

export type ScheduleExchange<T = void> = (settings: unknown, handle: (step: any) => Promise<unknown>) => Promise<T>;

// The foreground controller forwards signals after the ready handshake. EOF
// also aborts an in-flight operation when the controller itself disappears.
export async function serveWorkflow(
    run: (
        request: { file: string; options: any; controllerPlan?: boolean },
        signal: AbortSignal,
        schedule: ScheduleExchange<any>,
    ) => Promise<unknown>,
    capabilities: { throughputWorker?: true } = {},
) {
    const abort = new AbortController();
    const stop = () => abort.abort();
    process.on("SIGINT", stop);
    process.on("SIGTERM", stop);
    const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
    let disconnected = false;
    const disconnect = () => {
        disconnected = true;
        stop();
    };
    lines.once("close", disconnect);
    process.stdout.on("error", disconnect);
    const input = lines[Symbol.asyncIterator]();
    const send = (value: unknown) =>
        new Promise<void>((yes, no) =>
            process.stdout.write(JSON.stringify(value) + "\n", (err) => (err ? no(err) : yes())),
        );
    try {
        await send({ ready: true, ...capabilities });
        const first = await input.next();
        if (first.done) throw new Error("Workload controller disconnected");
        const result = await run(JSON.parse(first.value), abort.signal, (plan, handle) =>
            exchangeSchedule(plan, input, send, handle),
        );
        if (!disconnected) await send(result === undefined ? { released: true } : { $result: result });
    } catch (error) {
        const info = errorInfo(error);
        if (!disconnected)
            await send({
                $failure: {
                    code: info.code,
                    message: info.message,
                    exitCode: info.exitCode,
                    retryable: info.retryable,
                    details: info.details,
                },
            });
    } finally {
        process.stdout.off("error", disconnect);
        process.off("SIGINT", stop);
        process.off("SIGTERM", stop);
        lines.close();
    }
}
