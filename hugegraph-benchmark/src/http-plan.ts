/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import { mkdir, realpath, stat, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { BenchError, fileHash, nativeFileError, writeJson, type NativeFileFault } from "./io.js";
import { packageRoot } from "./plans.js";
import { freezeTaskPlanV1 } from "./tasks.js";
import { taskPlanSchema, type FrozenTask } from "./task-contracts.js";
import { controllerJson } from "./native-task-plan.js";
import { controllerPath } from "./native-controller.js";
import { httpSuitePath, verifyHttpSuiteProfile } from "./http-suite.js";
import type { HttpProfile, HttpGoProfile } from "./http-contracts.js";

export type HttpInput = {
    profile: HttpProfile | HttpGoProfile;
    suite: Awaited<ReturnType<typeof verifyHttpSuiteProfile>>;
};
export type HttpExecutionOptions = {
    inPlace?: boolean;
    timeoutMs?: number;
    terminateGraceMs?: number;
    probeTraceBytes?: number;
};

export async function finishHTTPSnapshot(
    directory: string,
    task: unknown,
    inPlace: boolean,
    expected?: Record<string, string>,
) {
    const frozen = await freezeTaskPlanV1(taskPlanSchema.parse(task));
    if (expected) {
        const files = new Map(frozen.files.map((f) => [f.path, f.sha256]));
        for (const [path, sha] of Object.entries(expected))
            if (files.get(path) !== sha)
                throw new BenchError("HTTP_SNAPSHOT_CHANGED", "Input changed during snapshot preparation: " + path);
    }
    if (!inPlace) {
        await writeJson(join(directory, "task.source.json"), task);
        await writeJson(join(directory, "task.json"), frozen);
        await writeFile(
            join(directory, "README.txt"),
            "One execution per plan. Use hgbench task run/status/cancel. Never remove output/ to replay.\n",
            { mode: 0o600 },
        );
    }
    return frozen;
}

type PreparedHTTP = {
    directory: string;
    taskPlan: string;
    planDigest: string;
    frozen: FrozenTask;
    outputDirectory: string;
    engine?: string;
    executed: boolean;
    performanceAccepted: boolean;
};

type GoRegistration = { registration: unknown; trackedFiles: string[] };

// The SDK and the public CLI bind the same runner and snapshot. A declined
// preparation has neither invoked the binary nor reserved the output directory.
export async function tryFreezeHttpExecution(
    input: HttpInput,
    file: string,
    directory: string,
    defaultTimeoutMs: number,
    options: HttpExecutionOptions = {},
    go?: GoRegistration | "inspect",
) {
    const { profile, suite } = input;
    const reply = await controllerJson<NativeHTTPPreparation>(["__http-prepare"], {
        profile,
        file,
        directory,
        node: process.execPath,
        suiteFiles: suite?.files,
        bundleSHA: suite?.bundleSha256,
        timeoutMs: options.timeoutMs ?? defaultTimeoutMs,
        terminateGraceMs: options.terminateGraceMs ?? 5000,
        inPlace: options.inPlace === true,
        go: go === "inspect" ? undefined : go,
        inspectGo: go === "inspect",
        probeTraceBytes: options.probeTraceBytes,
    });
    return completeHttpPreparation(reply, options.inPlace === true);
}

export type NativeHTTPPreparation = {
    handled: boolean;
    data?: PreparedHTTP;
    finishTask?: unknown;
    expected?: Record<string, string>;
    file?: NativeFileFault;
    error?: { code: string; message: string; exitCode: number; details?: unknown };
    message?: string;
};

export async function completeHttpPreparation(reply: NativeHTTPPreparation, inPlace: boolean) {
    if (reply.file) throw nativeFileError(reply.file);
    if (reply.error?.code === "INTERNAL_ERROR" && reply.error.message.startsWith("Error: HTTP_GO: "))
        throw new Error(reply.error.message.slice("Error: ".length));
    if (reply.error)
        throw new BenchError(reply.error.code, reply.error.message, reply.error.exitCode, false, reply.error.details);
    if (reply.message) throw new Error(reply.message);
    if (reply.handled) {
        const data = reply.data!;
        if (reply.finishTask) {
            data.frozen = await finishHTTPSnapshot(data.directory, reply.finishTask, inPlace, reply.expected);
            data.planDigest = data.frozen.digest;
        }
        return data;
    }
    return undefined;
}

export async function freezeHttpExecution(
    input: HttpInput,
    file: string,
    directory: string,
    defaultTimeoutMs: number,
    options: HttpExecutionOptions = {},
    go?: GoRegistration,
) {
    const prepared = await tryFreezeHttpExecution(input, file, directory, defaultTimeoutMs, options, go);
    if (prepared) return prepared;
    const { profile, suite } = input;
    if (
        options.probeTraceBytes !== undefined &&
        (!options.inPlace || !profile.graph || !go || options.probeTraceBytes !== profile.maxTraceBytes)
    )
        throw new BenchError("GRAPH_INITIALIZATION", "Initialization trace budget or registered graph profile differs");
    // A source-only string or path spelling was declined before reservation.
    const component = join(packageRoot, "components/http");
    const programs = [
        "workflow.mjs",
        "runner.mjs",
        "trace-writer.mjs",
        "direct-phase-clock.mjs",
        "runner-sanity.mjs",
        "phase-clock-reference.py",
        "clock-correlation.mjs",
        "analyzer.mjs",
        "graph-validation.mjs",
        "report-view.mjs",
        "build-info.mjs",
        "common.mjs",
        "suite-evidence.mjs",
        "probe.mjs",
        ...(go ? ["go-engine.mjs"] : []),
    ].map((name) => join(component, name));
    const attachments = await Promise.all(
        profile.target.evidenceFiles.map(async (name) => {
            const path = await realpath(resolve(dirname(resolve(file)), name));
            const info = await stat(path);
            if (!info.isFile() || info.size > 8 * 1024 * 1024)
                throw new BenchError("HTTP_TARGET_EVIDENCE", "Target evidence must be a regular file <=8 MiB");
            return { path, sha256: await fileHash(path), bytes: info.size };
        }),
    );
    if (profile.graph && !attachments.some((f) => f.sha256 === profile.graph!.reference.artifactSha256))
        throw new BenchError(
            "GRAPH_REFERENCE_CHANGED",
            "Original independent reference export is missing or changed; no task was dispatched",
        );
    if (attachments.reduce((sum, f) => sum + f.bytes, 0) > 32 * 1024 * 1024)
        throw new BenchError("HTTP_TARGET_EVIDENCE", "Combined target evidence exceeds 32 MiB");
    const dir = resolve(directory);
    await mkdir(dirname(dir), { recursive: true, mode: 0o700 });
    await mkdir(dir, { mode: 0o700 });
    const suiteFiles = (suite?.files ?? []).map((name) => join(dir, "benchmark", name));
    const task = {
        schemaVersion: 1,
        kind: "component-task",
        name: profile.name,
        command:
            options.probeTraceBytes === undefined
                ? [
                      process.execPath,
                      join(component, "workflow.mjs"),
                      "--plan",
                      dir,
                      ...(options.inPlace ? ["--layout", "in-place"] : []),
                  ]
                : [
                      process.execPath,
                      join(component, "probe.mjs"),
                      "--profile",
                      join(dir, "profile.json"),
                      "--phase",
                      "preflight",
                      "--output",
                      join(dir, "preflight"),
                      "--trace-budget",
                      String(options.probeTraceBytes),
                  ],
        cwd: packageRoot,
        trackedFiles: [
            ...programs,
            ...(options.probeTraceBytes === undefined
                ? [join(packageRoot, "dist/native-controller.js"), controllerPath]
                : []),
            ...suiteFiles,
            join(dir, "profile.json"),
            join(dir, "target-evidence.json"),
            ...attachments.map((f) => f.path),
            ...(go ? [join(dir, "executor.json"), ...go.trackedFiles] : []),
        ],
        effect: "database",
        timeoutMs: options.timeoutMs ?? defaultTimeoutMs,
        terminateGraceMs: options.terminateGraceMs ?? 5000,
        maxLogBytes: 1048576,
    };
    const snapshot = await controllerJson<FrozenTask | null>(["__http-snapshot", dir], {
        profile: { ...profile, target: { ...profile.target, evidenceFiles: attachments.map((f) => f.path) } },
        targetEvidence: {
            schemaVersion: 1,
            kind: "operator-supplied-target-evidence",
            files: attachments,
            attestation: "File identity only; deployment and measurement-window verification remain required",
        },
        registration: go?.registration,
        suiteDir: httpSuitePath(suite?.version),
        suiteFiles: suite?.files,
        inPlace: options.inPlace === true,
        task,
    });
    const frozen = snapshot ?? (await finishHTTPSnapshot(dir, task, options.inPlace === true));
    return {
        directory: dir,
        taskPlan: join(dir, "task.json"),
        planDigest: frozen.digest,
        frozen,
        outputDirectory: options.inPlace ? dir : join(dir, "output"),
        ...(go ? { engine: "go-http-v1" } : {}),
        executed: false,
        performanceAccepted: false,
    };
}
