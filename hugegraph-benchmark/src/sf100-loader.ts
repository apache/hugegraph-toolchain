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

import { z } from "zod";
import { execFile, execFileSync } from "node:child_process";
import { promisify } from "node:util";
import { controllerPath } from "./native-controller.js";
import { lstat, realpath } from "node:fs/promises";
import { dirname, isAbsolute, join, resolve } from "node:path";
import { controllerJson } from "./native-task-plan.js";
import {
    canonicalJson,
    BenchError,
    fileHash,
    hash,
    nativeFileError,
    type NativeFileFault,
    readJson,
    readJsonWithDigest,
} from "./io.js";
import { sf100ComponentManifestSchema, sf100SuiteId } from "./sf100.js";
import { sf100RequestSchema, validateSf100Request, verifyProtocolArtifacts } from "./sf100-protocol.js";

const sha = z.string().regex(/^[a-f0-9]{64}$/);
const positive = z.number().int().positive().max(Number.MAX_SAFE_INTEGER);
const count = z.string().regex(/^(0|[1-9][0-9]*)$/);
const input = z.strictObject({
    type: z.literal("file"),
    path: z.string(),
    format: z.literal("JSON"),
    compression: z.enum(["NONE", "GZIP"]).optional(),
});
const encoding = z.strictObject({
    compression: z.literal("gzip"),
    uncompressedBytes: count,
    uncompressedSha256: sha,
});
const mapping = z.object({ label: z.string(), input }).passthrough();
const artifact = z.object({ sha256: sha, bytes: z.union([count, z.number().int().nonnegative().safe()]) });
export const preparedSchema = z
    .object({
        schemaVersion: z.union([z.literal(1), z.literal(2)]),
        scope: z.literal("sharded-loader-input"),
        sourceConverterSha256: sha,
        sourceAsset: z.object({ scale: z.enum(["1", "10", "100"]), role: z.literal("initial"), sha256: sha }),
        files: z.record(z.string(), artifact),
        shards: z
            .array(
                z.object({
                    id: z.string(),
                    category: z.enum(["vertices", "edges"]),
                    label: z.string(),
                    path: z.string(),
                    records: count,
                    bytes: count,
                    sha256: sha,
                    encoding: encoding.optional(),
                }),
            )
            .min(1),
    })
    .refine(
        (value) => value.schemaVersion === 2 || !value.shards.some((shard) => shard.encoding),
        "Compressed shards require prepared schemaVersion 2",
    );
export const loaderConfigSchema = z.strictObject({
    schemaVersion: z.literal(1),
    planDigest: sha,
    datasetDigest: sha,
    mappingDigest: sha,
    componentManifest: z.string().min(1),
    componentSha256: sha,
    target: z.strictObject({
        host: z.string().regex(/^https?:\/\/[a-zA-Z0-9.-]+$/),
        port: positive.max(65535),
        graph: z.string().regex(/^[a-zA-Z][a-zA-Z0-9_-]*$/),
        graphSpace: z
            .string()
            .regex(/^[a-zA-Z][a-zA-Z0-9_-]*$/)
            .optional(),
        epoch: z.string().min(1),
        topologyDigest: sha,
    }),
    schemaAlreadyApplied: z.literal(true),
    batchSize: positive,
    batchThreads: positive,
    parserThreads: positive,
    // Disable only when endpoint vertices and label mappings have already been validated.
    checkVertex: z.boolean().optional(),
    heapMiB: positive,
    timeoutSeconds: positive,
    processTimeoutMs: positive.max(86400000),
    maxLogBytes: positive.max(64 * 1024 * 1024),
    tokenEnv: z
        .string()
        .regex(/^[A-Z][A-Z0-9_]{0,63}$/)
        .optional(),
});
const runtimeSchema = z.strictObject({
    command: z.array(z.string()).min(1),
    files: z.array(z.strictObject({ path: z.string(), sha256: sha })).min(1),
});
export const loaderJobSchema = z
    .strictObject({
        schemaVersion: z.union([z.literal(1), z.literal(2)]),
        kind: z.literal("sf100-loader-job"),
        request: sf100RequestSchema,
        config: loaderConfigSchema,
        runtime: runtimeSchema,
        inputRoot: z.string(),
        mapping: z.strictObject({ vertices: z.array(mapping), edges: z.array(mapping) }),
        encoding: encoding.optional(),
        prerequisites: z.array(z.string()),
        digest: sha,
    })
    .refine((value) => value.schemaVersion === 2 || !value.encoding, "Compressed jobs require schemaVersion 2");
type LoaderJob = z.infer<typeof loaderJobSchema>;

export async function planLoaderJobs(preparedFile: string, configFile: string, expectedDigest?: string) {
    try {
        // Installation inventories can contain thousands of JARs. Transfer the
        // common fields once, then restore a separately owned v1 job per shard.
        const { jobs, common, order } = await controllerJson<{
            jobs: Omit<LoaderJob, "config" | "runtime" | "inputRoot">[];
            common: Pick<LoaderJob, "config" | "runtime" | "inputRoot">;
            order: string;
        }>(["__loader-jobs", preparedFile, configFile, ...(expectedDigest ? [expectedDigest] : [])], {}, Infinity);
        return {
            jobs: jobs.map((job) => loaderJobSchema.parse({ ...job, ...common })),
            executed: false,
            liveVerified: false,
            order,
        };
    } catch (error) {
        if ((error as { code?: number }).code !== 78) throw error;
    }
    const { value: prepared, digest: preparedDigest } = await readJsonWithDigest(
        preparedFile,
        preparedSchema,
        32 * 1024 * 1024,
    );
    if (expectedDigest !== undefined && preparedDigest !== expectedDigest)
        throw new BenchError("GRAPH_DATASET", "Prepared manifest/reference identity, scale or counts differ");
    const config = await readJson(configFile, loaderConfigSchema);
    const manifestPath = resolve(dirname(resolve(configFile)), config.componentManifest);
    const manifest = await readJson(manifestPath, sf100ComponentManifestSchema);
    if (
        manifest.role !== "loader" ||
        manifest.capabilities.scale !== prepared.sourceAsset.scale ||
        manifest.capabilities.checkpoint !== "reconcile-before-retry" ||
        (await fileHash(manifestPath)) !== config.componentSha256
    ) {
        throw new BenchError("LOADER_COMPONENT_INVALID", "Loader manifest role, recovery policy or identity mismatch");
    }
    if (
        config.mappingDigest !==
        hash({
            schema: prepared.files["schema.groovy"],
            converter: prepared.sourceConverterSha256,
        })
    ) {
        throw new BenchError(
            "LOADER_MAPPING_MISMATCH",
            "mappingDigest must bind prepared schema metadata and sourceConverterSha256",
        );
    }
    const inputRoot = dirname(resolve(preparedFile));
    const struct = await readJson(
        join(inputRoot, "struct.json"),
        z.object({ vertices: z.array(mapping), edges: z.array(mapping) }),
        32 * 1024 * 1024,
    );
    const fact = prepared.files["struct.json"];
    if (!fact) throw new BenchError("LOADER_INPUT_INVALID", "Missing frozen struct.json identity");
    await verifyProtocolArtifacts(inputRoot, [{ path: "struct.json", sha256: fact.sha256, bytes: String(fact.bytes) }]);
    if (
        new Set(prepared.shards.map((s) => s.id)).size !== prepared.shards.length ||
        new Set(prepared.shards.map((s) => s.path)).size !== prepared.shards.length
    ) {
        throw new BenchError("LOADER_INPUT_INVALID", "Duplicate shard ID/path");
    }
    const base = dirname(manifestPath);
    const runtime = {
        command: manifest.command.map((arg, i) => (i === 0 || arg.startsWith("./") ? resolve(base, arg) : arg)),
        files: [
            { path: manifestPath, sha256: config.componentSha256 },
            ...manifest.trackedFiles.map((f) => ({ path: resolve(base, f.path), sha256: f.sha256 })),
        ],
    };
    if (!manifest.command[0]!.startsWith("./") && !isAbsolute(manifest.command[0]!)) {
        throw new BenchError(
            "LOADER_COMPONENT_INVALID",
            "Launcher must use an explicit absolute or ./ path, not PATH lookup",
        );
    }
    if (!runtime.files.some((f) => f.path === runtime.command[0]))
        throw new BenchError("LOADER_COMPONENT_INVALID", "Launcher must be tracked by SHA-256");
    const bindings = await controllerJson<{ index: number; requestId: string; error?: string }[]>(
        ["__loader-plan-shards"],
        {
            // v1 digests use the original locale ordering of JSON keys.
            configJSON: canonicalJson(config),
            prepared: preparedDigest,
            mappings: Object.fromEntries(
                Object.entries(struct).map(([category, rows]) => [
                    category,
                    rows.map(({ label, input }) => ({ label, path: input.path, compression: input.compression })),
                ]),
            ),
            shards: prepared.shards.map(({ id, category, label, path, encoding, sha256, bytes }) => {
                const file = prepared.files[path];
                return {
                    id,
                    category,
                    label,
                    path,
                    sha256,
                    bytes,
                    compressed: Boolean(encoding),
                    file: file ? { sha256: file.sha256, bytes: String(file.bytes) } : null,
                };
            }),
        },
        Infinity,
    );
    const targetDigest = hash(config.target);
    const jobs: LoaderJob[] = [];
    for (const [index, shard] of prepared.shards.entries()) {
        const binding = bindings[index]!;
        if (binding.error) throw new BenchError("LOADER_INPUT_INVALID", binding.error);
        const row = struct[shard.category][binding.index]!;
        const request = validateSf100Request({
            protocolVersion: 1,
            kind: "sf100-request",
            suite: prepared.sourceAsset.scale === "100" ? sf100SuiteId : "hgbench-graph-query-v0.1",
            requestId: binding.requestId,
            attemptId: "initial",
            identity: {
                planDigest: config.planDigest,
                datasetDigest: config.datasetDigest,
                mappingDigest: config.mappingDigest,
                componentDigest: config.componentSha256,
            },
            stage: "load",
            target: { targetDigest, epoch: config.target.epoch },
            shard: { id: shard.id, records: shard.records },
            repetition: null,
            inputs: [{ name: "shard", path: shard.path, sha256: shard.sha256, bytes: shard.bytes }],
            outputBudgetBytes: String(config.maxLogBytes),
        });
        const content = {
            schemaVersion: shard.encoding ? (2 as const) : (1 as const),
            kind: "sf100-loader-job" as const,
            request,
            config,
            runtime,
            inputRoot,
            ...(shard.encoding ? { encoding: shard.encoding } : {}),
            mapping: {
                vertices: shard.category === "vertices" ? [row] : [],
                edges: shard.category === "edges" ? [row] : [],
            },
            prerequisites:
                shard.category === "edges"
                    ? ["all-vertices-reconciled", "schema-applied", "target-epoch-confirmed"]
                    : ["schema-applied", "target-epoch-confirmed"],
        };
        jobs.push(loaderJobSchema.parse({ ...content, digest: hash(content) }));
    }
    return {
        jobs,
        executed: false,
        liveVerified: false,
        order: "vertices-before-edges; reconcile each submitted shard",
    };
}

type LoaderLaunch = {
    executed: false;
    command: string[];
    environment: { JVM_OPTS: string };
    prerequisites: string[];
    outcomePolicy: string;
};

function loaderLaunch(job: LoaderJob, mappingPath: string): LoaderLaunch {
    const input = {
        job: { config: job.config, runtime: { command: job.runtime.command }, prerequisites: job.prerequisites },
        mappingPath,
    };
    return JSON.parse(
        execFileSync(controllerPath, ["__loader-launch"], {
            input: JSON.stringify(input),
            encoding: "utf8",
            maxBuffer: Infinity,
        }),
    );
}

export function loaderArguments(job: LoaderJob, mappingPath: string): string[] {
    return loaderLaunch(job, mappingPath).command.slice(1);
}

type LoaderResult = {
    executed: boolean;
    processExitCode: number | null;
    loadVerified: false;
    receiptPath: string;
    nextAction: "reconcile";
    reason:
        | "RECONCILIATION_REQUIRED"
        | "SPAWN_FAILED"
        | "LOADER_PROCESS_FAILED"
        | "PROCESS_TIMEOUT"
        | "LOG_BUDGET_EXCEEDED"
        | "LOG_STREAM_INCOMPLETE"
        | "CANCELLED";
};

export async function readLoaderJob(jobFile: string) {
    return (await inspectLoader(jobFile)).job;
}

type InspectedLoader = { job: LoaderJob; requestDigest: string };
async function inspectLoader(jobFile: string): Promise<InspectedLoader>;
async function inspectLoader(jobFile: string, out: string): Promise<InspectedLoader & { launch: LoaderLaunch }>;
async function inspectLoader(jobFile: string, out?: string): Promise<InspectedLoader & { launch?: LoaderLaunch }> {
    try {
        const reply = await controllerJson<InspectedLoader & { launch?: LoaderLaunch }>(
            out === undefined ? ["__loader-inspect", jobFile] : ["__loader-inspect", jobFile, out],
            {},
            68 * 1024 ** 2,
        );
        // Normalize field order for consumers that serialize an existing job.
        return { ...reply, job: loaderJobSchema.parse(reply.job) };
    } catch (error) {
        // Uncommon JS key collation and schema diagnostics use the v1 reader.
        if ((error as { code?: number }).code !== 78) throw error;
    }
    const job = await readJson(jobFile, loaderJobSchema, 32 * 1024 ** 2);
    const { digest, ...content } = job;
    if (hash(content) !== digest) throw new BenchError("LOADER_JOB_CHANGED", "Loader job digest mismatch", 5);
    validateSf100Request(job.request);
    if (job.request.stage !== "load" || job.request.target?.targetDigest !== hash(job.config.target))
        throw new BenchError("LOADER_JOB_INVALID", "Load job target/request mismatch");
    if (
        job.request.identity.planDigest !== job.config.planDigest ||
        job.request.identity.datasetDigest !== job.config.datasetDigest ||
        job.request.identity.mappingDigest !== job.config.mappingDigest ||
        job.request.identity.componentDigest !== job.config.componentSha256 ||
        job.request.target?.epoch !== job.config.target.epoch
    )
        throw new BenchError("LOADER_JOB_INVALID", "Job identity differs from request");
    const entries = [...job.mapping.vertices, ...job.mapping.edges];
    if (
        entries.length !== 1 ||
        entries[0]?.input?.path !== job.request.inputs[0]?.path ||
        entries[0]?.input?.format !== "JSON"
    )
        throw new BenchError("LOADER_JOB_INVALID", "Job mapping must reference exactly the requested JSONL shard");
    if ((entries[0]!.input.compression === "GZIP") !== Boolean(job.encoding))
        throw new BenchError("LOADER_JOB_INVALID", "Compression and expanded content identity differ");
    return {
        job,
        requestDigest: hash(job.request),
        launch: out === undefined ? undefined : loaderLaunch(job, join(out, "struct.json")),
    };
}

type PreparedAttempt = Awaited<ReturnType<typeof legacyAttempt>> & { cached?: string[] };
async function prepareAttempt(jobFile: string, out: string): Promise<PreparedAttempt> {
    try {
        return await controllerJson<PreparedAttempt>(["__loader-prepare-attempt", jobFile, out], {}, Infinity);
    } catch (error) {
        if ((error as { code?: number }).code !== 78) throw error;
    }
    return legacyAttempt(jobFile, out);
}

async function legacyAttempt(jobFile: string, out: string) {
    // The v1 reader preserves ICU key ordering and lone UTF-16 code units.
    const { job, requestDigest, launch: preview } = await inspectLoader(jobFile, out);
    const files = job.runtime.files;
    const mapping = structuredClone(job.mapping);
    for (const entry of [...mapping.vertices, ...mapping.edges])
        entry.input.path = resolve(job.inputRoot, entry.input.path);
    return {
        root: await realpath(job.inputRoot),
        inputs: job.request.inputs,
        files,
        mapping,
        request: job.request,
        command: preview.command,
        jvmOpts: preview.environment.JVM_OPTS,
        tokenEnv: job.config.tokenEnv,
        timeoutMs: job.config.processTimeoutMs,
        maxLogBytes: job.config.maxLogBytes,
        intent: {
            requestId: job.request.requestId,
            attemptId: job.request.attemptId,
            requestDigest,
            outputBudgetBytes: job.request.outputBudgetBytes,
        },
    };
}

export async function runLoaderJob(
    jobFile: string,
    output: string,
    execute = false,
    options: { signal?: AbortSignal; runtimeCache?: Map<string, string> } = {},
) {
    const out = resolve(output);
    if (!execute || process.platform === "win32") {
        const { launch } = await inspectLoader(jobFile, out);
        if (!execute) return launch;
        throw new BenchError("UNSUPPORTED_PLATFORM", "Loader supervision requires POSIX process groups", 3);
    }
    const attempt = await prepareAttempt(jobFile, out);
    const files = attempt.files,
        cache = options.runtimeCache;
    if (cache) attempt.cached = files.map((f) => cache.get(f.path) ?? "");
    const reply = await loaderOperation(["__loader-attempt", out], attempt, files, options);
    if (!reply.result) throw new BenchError("INTERNAL_ERROR", "Loader supervisor returned no result", 6);
    return reply.result;
}

type LoaderOperationOptions = { signal?: AbortSignal; runtimeCache?: Map<string, string> };
type LoaderReply = {
    aborted?: boolean;
    signatures?: string[];
    fault?: { Code: string; Message: string; ExitCode: number; Retryable: boolean; Details?: unknown };
    file?: NativeFileFault;
    result?: LoaderResult;
    compatibility?: "job" | "ack";
    ack?: { requestDigest: string; records: string; [key: string]: unknown };
};

export async function runImportShard(
    job: LoaderJob,
    directory: string,
    index: number,
    options: LoaderOperationOptions,
) {
    const files = job.runtime.files;
    if (process.platform === "win32") return { compatibility: "job" as const };
    return loaderOperation(
        ["__graph-import-shard", directory],
        {
            job,
            index,
            cached: files.map((f) => options.runtimeCache?.get(f.path) ?? ""),
        },
        files,
        options,
    );
}

async function loaderOperation(
    args: string[],
    input: unknown,
    files: { path: string }[],
    options: LoaderOperationOptions,
): Promise<LoaderReply> {
    options.signal?.throwIfAborted();
    const worker = promisify(execFile)(controllerPath, args, {
        maxBuffer: Infinity,
        env: { ...process.env, HGBENCH_NODE: process.execPath },
    });
    const pipe = worker.child.stdin!;
    pipe.on("error", () => {}); // The child exit reports a failed exchange.
    pipe.write(JSON.stringify(input) + "\n");
    let sent = false;
    const cancel = () => {
        if (!sent) {
            sent = true;
            pipe.end("cancel\n");
        }
    };
    process.on("SIGINT", cancel);
    process.on("SIGTERM", cancel);
    options.signal?.addEventListener("abort", cancel, { once: true });
    if (options.signal?.aborted) cancel();
    try {
        const reply: LoaderReply = JSON.parse((await worker).stdout);
        return checkLoaderReply(reply, files, options);
    } finally {
        pipe.destroy();
        process.off("SIGINT", cancel);
        process.off("SIGTERM", cancel);
        options.signal?.removeEventListener("abort", cancel);
    }
}

export async function checkLoaderReply(reply: LoaderReply, files: { path: string }[], options: LoaderOperationOptions) {
    reply.signatures?.forEach((stamp, i) => {
        if (stamp) options.runtimeCache?.set(files[i]!.path, stamp);
    });
    if (reply.aborted) {
        options.signal?.throwIfAborted();
        throw new BenchError("CANCELLED", "Loader cancelled before dispatch", 4);
    }
    if (reply.fault) {
        const f = reply.fault;
        throw new BenchError(f.Code, f.Message, f.ExitCode, f.Retryable, f.Details ?? undefined);
    }
    if (reply.file) {
        if (reply.file.path?.includes("\0") && files.some((f) => f.path === reply.file?.path))
            await lstat(reply.file.path);
        throw nativeFileError(reply.file);
    }
    return reply;
}
