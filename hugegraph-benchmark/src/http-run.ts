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

import { mkdir, stat } from "node:fs/promises";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { text } from "node:stream/consumers";
import { ownedControllerTask } from "./native-task-plan.js";
import { controllerPath } from "./native-controller.js";
import { fileURLToPath } from "node:url";
import { randomUUID } from "node:crypto";
import { dirname, join, resolve } from "node:path";
import { inspectHttpInput, planHttp, profileTiming, prepareHttpExecution } from "./http.js";
import { goBaseProfile } from "./http-go.js";
import { BenchError, writeComponentResult, fileHash, readJson, hash } from "./io.js";
import { z } from "zod";
import { submitTask, submitTaskWithOwner, taskRequestId, durableJson } from "./tasks.js";

type HttpRunOptions = {
    out: string;
    root: string;
    requestId?: string;
    dryRun?: boolean;
    budgetMs?: number;
    budgetMode?: "total" | "stage-sum";
    executionDeadlineMs?: number;
    signal?: AbortSignal;
};

async function inspectRun(file: string, options: HttpRunOptions) {
    if (options.requestId !== undefined) taskRequestId(options.requestId);
    const profileFile = resolve(file),
        info = await stat(profileFile);
    if (!info.isFile() || info.size > 4 * 1024 * 1024)
        throw new BenchError("HTTP_RUN_PROFILE_FILE", "Use a regular profile file no larger than 4 MiB");
    const before = await fileHash(profileFile),
        input = await inspectHttpInput(profileFile),
        profile = input.profile;
    if (profile.schemaVersion === 2 && profile.executor.hostIdentityGate)
        throw new BenchError(
            "HTTP_RUN_HOST_OBSERVER_REQUIRED",
            "This profile enables host identity handshakes; use its controlled comparison task with the host observer. No settings were changed.",
        );
    const base = profile.schemaVersion === 2 ? goBaseProfile(profile) : profile;
    const { units, fixedWindowMs, maxExecutionMs: budgetMs, cleanupReserveMs } = profileTiming(base, options);
    const directory = resolve(options.out),
        root = resolve(options.root);
    const preview = {
        directory,
        root,
        profileFile,
        engine: profile.schemaVersion === 2 ? "go-http-v1" : "node-http-v1",
        units,
        fixedWindowMs,
        maxExecutionMs: budgetMs,
        budgetMode: options.budgetMode ?? "total",
        cleanupReserveMs,
        scope: "Descriptive HTTP run against the configured endpoint; deployment provenance and performance qualification are separate.",
        budgetSemantics:
            "One execution deadline covers probes, warmup, measurement, drain, report and reserved termination. Offline input preparation and task submission have separate bounds. No windows or questions are shortened.",
        performanceAccepted: false,
    };
    return { input, preview, profileSha256: before };
}

export async function runHttpProfile(
    file: string,
    options: HttpRunOptions,
): Promise<Awaited<ReturnType<typeof legacyRunHttpProfile>>> {
    if (
        !["linux", "darwin"].includes(process.platform) ||
        (options.executionDeadlineMs !== undefined && !Number.isFinite(options.executionDeadlineMs))
    )
        return legacyRunHttpProfile(file, options);
    const { executionDeadlineMs, budgetMs, signal, ...opts } = options;
    return ownedControllerTask(
        ["__http-profile"],
        {
            file,
            options: { ...opts, budgetMs: budgetMs == null || Number.isSafeInteger(budgetMs) ? budgetMs : -1 },
            cancelAtMs:
                executionDeadlineMs === undefined
                    ? undefined
                    : Math.floor(Date.now() + executionDeadlineMs - performance.now()),
        },
        signal,
    );
}

// Compatibility path for platforms without the native POSIX task store.
async function legacyRunHttpProfile(file: string, options: HttpRunOptions) {
    options.signal?.throwIfAborted();
    const { input, preview, profileSha256: before } = await inspectRun(file, options);
    const { directory, root, profileFile, maxExecutionMs: budgetMs, cleanupReserveMs } = preview;
    if (options.dryRun) return { ...preview, written: false, dispatched: false };
    await mkdir(dirname(directory), { recursive: true, mode: 0o700 });
    try {
        await mkdir(directory, { mode: 0o700 });
    } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "EEXIST")
            throw new BenchError(
                "HTTP_RUN_EXISTS",
                "Run directory already exists. Inspect run.json or intent.json and query its original task; choose a new directory for a new run.",
                4,
            );
        throw error;
    }
    const requestId = options.requestId ?? "http-" + randomUUID();
    const paths = {
        rawDirectory: join(directory, "evidence"),
        reportJson: join(directory, "evidence/analysis/report.json"),
        reportHtml: join(directory, "evidence/analysis/report.html"),
    };
    const pointer = {
        schemaVersion: 1,
        kind: "http-run",
        ...preview,
        ...paths,
        written: true,
        requestId,
        taskId: taskRequestId(requestId),
        profileSha256: before,
    };
    await durableJson(join(directory, "run.json"), { ...pointer, submissionAcknowledged: false });
    const planned = await prepareHttpExecution(input, profileFile, paths.rawDirectory, {
        inPlace: true,
        timeoutMs: budgetMs - cleanupReserveMs,
        terminateGraceMs: cleanupReserveMs,
    });
    if ((await fileHash(profileFile)) !== before)
        throw new BenchError(
            "HTTP_RUN_PROFILE_CHANGED",
            "Profile changed during preparation; no task was submitted. Keep this attempt and use a new directory.",
            5,
        );
    if (options.executionDeadlineMs !== undefined) {
        const timeoutMs = Math.floor(options.executionDeadlineMs - performance.now() - cleanupReserveMs);
        if (timeoutMs < 1)
            throw new BenchError(
                "HTTP_RUN_DEADLINE",
                "Whole-run deadline expired during preparation; no task submitted",
            );
        const { digest: _, ...content } = planned.frozen;
        content.plan = { ...content.plan, timeoutMs };
        planned.frozen = { ...content, digest: hash(content) };
        planned.planDigest = planned.frozen.digest;
    }
    options.signal?.throwIfAborted();
    const task = await submitTask(root, planned.frozen, requestId);
    const run = {
        ...pointer,
        submissionAcknowledged: true,
        taskId: task.taskId,
        planDigest: planned.planDigest,
        taskPlan: join(root, "tasks", task.taskId, "plan.json"),
    };
    await durableJson(join(directory, "run.json"), run);
    return { ...run, task };
}

export async function httpRunSummary(file: string): Promise<Awaited<ReturnType<typeof legacyHttpRunSummary>>> {
    const { stdout } = await promisify(execFile)(controllerPath, ["__http-summary", file], {
        maxBuffer: 16 * 1024 ** 2,
    });
    const reply = JSON.parse(stdout);
    return reply.handled ? reply.data : legacyHttpRunSummary(file);
}

async function legacyHttpRunSummary(file: string) {
    try {
        const report = await readJson(
            file,
            z.object({
                verdict: z.string(),
                execution: z.unknown().optional(),
                gates: z.record(z.string(), z.unknown()),
                runs: z.array(
                    z.object({
                        caseId: z.string(),
                        loadId: z.string(),
                        repeat: z.number(),
                        scheduled: z.number(),
                        correct: z.number(),
                        failed: z.number(),
                        dropped: z.number(),
                        late: z.number(),
                        correctCompletedInWindowPerSecond: z.number(),
                        issues: z.array(z.string()),
                    }),
                ),
            }),
            8 * 1024 * 1024,
        );
        return {
            reportAvailable: true,
            verdict: report.verdict,
            ...(report.execution ? { execution: report.execution } : {}),
            gates: report.gates,
            runs: report.runs,
            performanceAccepted: false,
        };
    } catch (error) {
        return {
            reportAvailable: false,
            reason: error instanceof BenchError ? error.code : "REPORT_UNAVAILABLE",
            performanceAccepted: false,
        };
    }
}

// The controller sends the originally inspected input back over stdin when
// freezing. A profile or request pool can exceed the host's argv size limit.
if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url) && process.argv[2]) {
    await writeComponentResult(async () => {
        let data;
        switch (process.argv[2]) {
            case "--plan": {
                const { file, out } = JSON.parse(await text(process.stdin));
                data = await planHttp(file, out);
                break;
            }
            case "--inspect": {
                const { file, options } = JSON.parse(await text(process.stdin));
                const result = await inspectRun(file, {
                    ...options,
                    budgetMs: options.budgetMs == null ? options.budgetMs : Number(options.budgetMs),
                });
                data = options.dryRun ? { preview: result.preview, profileSha256: result.profileSha256 } : result;
                break;
            }
            case "--finish-registration": {
                const { profile, binary, output, limits } = JSON.parse(await text(process.stdin));
                const { finishHttpRegistration } = await import("./http-go.js");
                data = await finishHttpRegistration(profile, binary, output, limits);
                break;
            }
            case "--finish-snapshot": {
                const { directory, task, inPlace, expected } = JSON.parse(await text(process.stdin));
                const { finishHTTPSnapshot } = await import("./http-plan.js");
                data = { frozen: await finishHTTPSnapshot(directory, task, inPlace, expected) };
                break;
            }
            case "--freeze": {
                const { input, file, directory, timeoutMs, terminateGraceMs } = JSON.parse(await text(process.stdin));
                const planned = await prepareHttpExecution(input, file, directory, {
                    inPlace: true,
                    timeoutMs,
                    terminateGraceMs,
                });
                data = { frozen: planned.frozen };
                break;
            }
            case "--submit-compat": {
                const { frozen, root, requestId, timeoutMs, foreground } = JSON.parse(await text(process.stdin));
                if (timeoutMs !== undefined) {
                    const { digest, ...content } = frozen;
                    if (hash(content) !== digest)
                        throw new BenchError("PLAN_DIGEST_MISMATCH", "Frozen task changed", 5);
                    content.plan = { ...content.plan, timeoutMs };
                    frozen.plan = content.plan;
                    frozen.digest = hash(content);
                }
                data = { task: await submitTaskWithOwner(root, frozen, requestId, foreground), digest: frozen.digest };
                break;
            }
            case "--start": {
                const { file, root, options } = JSON.parse(process.argv[3]!);
                data = await runHttpProfile(file, {
                    ...options,
                    root,
                    budgetMs: options.budgetMs === undefined ? undefined : Number(options.budgetMs),
                });
                break;
            }
            case "--summary":
                data = await legacyHttpRunSummary(process.argv[3]!);
                break;
            default:
                throw new BenchError("CLI_USAGE", "Invalid HTTP run component action");
        }
        return data;
    });
}
