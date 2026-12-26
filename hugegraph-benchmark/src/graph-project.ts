/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */
import { execFile } from "node:child_process";
import { promisify, isDeepStrictEqual } from "node:util";
import { controllerJson } from "./native-task-plan.js";
import {
    serveWorkflow,
    runNativeSchedule,
    runNativeWorkflow,
    workflowFacts,
    type ScheduleExchange,
} from "./native-schedule.js";
import { controllerPath } from "./native-controller.js";
import { mkdir, readFile, open, unlink, lstat } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { hostname } from "node:os";
import * as tls from "node:tls";
import { fileURLToPath, pathToFileURL } from "node:url";
import { z } from "zod";
import { packageRoot } from "./plans.js";
import {
    nativeFileError,
    type NativeFileFault,
    BenchError,
    fileHash,
    hash,
    readJson,
    readJsonWithDigest,
    writeJson,
    writeComponentResult,
} from "./io.js";
import { durableJson } from "./tasks.js";
import { checkLoaderReply, planLoaderJobs, runLoaderJob, runImportShard, preparedSchema } from "./sf100-loader.js";
import { prepareGraphProfile, graphReferenceSchema } from "./graph.js";
import { graphImportSnapshotSchema } from "./http-contracts.js";
import { inspectHttpInput } from "./http.js";
import { runHttpThroughput, throughputDomain } from "./http-throughput.js";

import { graphProjectSchema } from "./graph-project-contracts.js";
const positive = z.number().int().positive().safe();
const sha = z.string().regex(/^[a-f0-9]{64}$/);
const datasetSchema = z.object({
    schemaVersion: z.literal(1),
    kind: z.literal("graph-dataset"),
    scaleFactor: z.union([z.literal(1), z.literal(10), z.literal(100)]),
    prepared: z.literal("prepared/prepare-manifest.json"),
    reference: z.literal("reference.json"),
    vertices: positive,
    edges: positive,
    artifacts: z.record(z.string(), sha),
});
export async function graphDatasets() {
    return JSON.parse(await readFile(join(packageRoot, "benchmarks/graph-query-v0.1/datasets.json"), "utf8"));
}
export async function prepareGraphDataset(
    options: {
        out: string;
        scale?: number;
        cache?: string;
        python?: string;
        resume?: boolean;
        dryRun?: boolean;
        maxSeconds?: number;
        maxBytes?: number;
        maxDownloadBytes?: number;
        reserveFreeBytes?: number;
    },
    signal?: AbortSignal,
) {
    const args = ["--out", resolve(options.out)];
    for (const [name, value] of Object.entries(options)) {
        if (value === undefined || ["out", "python"].includes(name)) continue;
        const flag = "--" + name.replace(/[A-Z]/g, (c) => "-" + c.toLowerCase());
        if (typeof value === "boolean") {
            if (value) args.push(flag);
        } else args.push(flag, String(value));
    }
    const timeout =
        ((options.maxSeconds ?? { 1: 7200, 10: 21600, 100: 172800 }[options.scale ?? 1] ?? 7200) + 10) * 1000;
    // Keep Node's execFile validation for unusual library inputs. Unix graph
    // projects use the same native supervisor as the public prepare command.
    if (!Number.isInteger(timeout) || timeout <= 0 || timeout > 2147483647 || options.python === "") {
        const result = await promisify(execFile)(
            options.python ?? "python3",
            [join(packageRoot, "tools/graph-dataset.py"), ...args],
            { signal, timeout, maxBuffer: 8 * 1024 ** 2 },
        );
        return JSON.parse(result.stdout);
    }
    try {
        const result = await promisify(execFile)(
            controllerPath,
            ["__graph-dataset", String(timeout), options.python ?? "python3", ...args],
            { signal, maxBuffer: 16 * 1024 ** 2 },
        );
        return JSON.parse(result.stdout).data;
    } catch (error) {
        const raw = (error as { stdout?: string }).stdout;
        if (!raw) throw error;
        const failure = JSON.parse(raw);
        if (failure.ok === false && typeof failure.error?.message === "string")
            throw new BenchError(failure.error.code, failure.error.message, 6);
        throw error;
    }
}

function target(graphUrl: string) {
    const url = new URL(graphUrl);
    const match = /^(?:\/graphspaces\/([a-zA-Z][a-zA-Z0-9_-]*))?\/graphs\/([a-zA-Z][a-zA-Z0-9_-]*)\/?$/.exec(
        url.pathname,
    );
    if (!match || !/^https?:$/.test(url.protocol) || url.username || url.password || url.search || url.hash)
        throw new BenchError("GRAPH_TARGET", "Use an explicit /graphs/NAME or /graphspaces/SPACE/graphs/NAME URL");
    return {
        origin: url.origin,
        host: `${url.protocol}//${url.hostname}`,
        port: Number(url.port || (url.protocol === "https:" ? 443 : 80)),
        graph: match[2]!,
        graphSpace: match[1] ?? "DEFAULT",
    };
}
async function inspectLoaderInstallation(home: string, out: string) {
    const result = await runNativeSchedule<{
        data: { command: string[]; trackedFiles: { path: string; sha256: string }[] };
        fault: NativeFileFault | null;
    }>(
        "__loader-installation",
        { home, out, configURL: pathToFileURL(join(out, "loader-log4j2.xml")).href },
        async () => {
            throw new Error("Unexpected Loader inventory action");
        },
    );
    if (result.fault) {
        if (result.fault.op) throw nativeFileError(result.fault);
        throw new BenchError(result.fault.code ?? "GRAPH_LOADER", result.fault.message);
    }
    return result.data;
}
// mkdir determines which caller owns a fresh output even when both started
// before the directory existed. A resume reopens the original state.
async function reserveGraphOutput(out: string, resume: boolean | undefined, existsCode: string, message: string) {
    await mkdir(dirname(out), { recursive: true, mode: 0o700 });
    try {
        await mkdir(out, { mode: 0o700 });
        return false;
    } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
        if (!resume) throw new BenchError(existsCode, message);
        return true;
    }
}

async function acquireLock(directory: string): Promise<{ id?: string; release: () => Promise<void> }> {
    if (process.platform === "linux" || process.platform === "darwin") {
        const lease = await controllerJson<{ handled: boolean; id: string }>(
            ["__import-lock", "acquire", directory],
            {},
        );
        if (lease.handled)
            return {
                id: lease.id,
                release: async () => {
                    await controllerJson(["__import-lock", "release", directory, lease.id], {});
                },
            };
    }
    // Filesystems without directory locking retain the original v1 owner check.
    const path = join(directory, ".import.lock");
    try {
        const old = JSON.parse(await readFile(path, "utf8"));
        if (old.hostname !== hostname())
            throw new BenchError("GRAPH_IMPORT_LOCK", "Import lock belongs to another host");
        let alive = true;
        try {
            process.kill(old.pid, 0);
        } catch (e) {
            if ((e as NodeJS.ErrnoException).code === "ESRCH") alive = false;
        }
        if (alive)
            throw new BenchError("GRAPH_IMPORT_LOCK", "The original importer is still running; inspect state.json");
        await unlink(path);
    } catch (e) {
        if ((e as NodeJS.ErrnoException).code !== "ENOENT") throw e;
    }
    const handle = await open(path, "wx", 0o600);
    await handle.writeFile(JSON.stringify({ pid: process.pid, hostname: hostname() }));
    return {
        release: async () => {
            await handle.close();
            await unlink(path);
        },
    };
}
type GraphImportOptions = {
    out: string;
    loaderHome: string;
    graphUrl: string;
    traversalSource: string;
    minimumEdgeCoverage?: number;
    loader?: z.infer<typeof graphProjectSchema>["loader"];
    authorizationEnv?: string | null;
    budgetMs?: number;
    signal?: AbortSignal;
    resume?: boolean;
    dryRun?: boolean;
};
async function graphImportSource(directory: string) {
    try {
        return await controllerJson<{
            scaleFactor: number;
            vertices: number;
            edges: number;
            preparedFile: string;
            sourceDigest: string;
            mappingDigest: string;
            schemaDigest?: string;
        }>(["__graph-import-source", directory], {});
    } catch (error) {
        if ((error as { code?: number }).code !== 78) throw error;
    }
    const meta = await readJson(join(directory, "dataset.json"), datasetSchema);
    const preparedFile = join(directory, meta.prepared),
        { value: prepared, digest } = await readJsonWithDigest(preparedFile, preparedSchema, 32 * 1024 ** 2);
    const referenceFile = join(directory, meta.reference),
        { value: reference, digest: referenceDigest } = await readJsonWithDigest(
            referenceFile,
            graphReferenceSchema,
            3 * 1024 ** 2,
        );
    if (
        digest !== meta.artifacts[meta.prepared] ||
        referenceDigest !== meta.artifacts[meta.reference] ||
        Number(prepared.sourceAsset.scale) !== meta.scaleFactor ||
        reference.dataset.manifestSha256 !== meta.artifacts[meta.prepared] ||
        reference.dataset.scaleFactor !== meta.scaleFactor ||
        reference.dataset.vertices !== meta.vertices ||
        reference.dataset.edges !== meta.edges
    )
        throw new BenchError("GRAPH_DATASET", "Prepared manifest/reference identity, scale or counts differ");
    for (const category of ["vertices", "edges"] as const)
        if (
            prepared.shards.filter((s) => s.category === category).reduce((sum, s) => sum + BigInt(s.records), 0n) !==
            BigInt(meta[category])
        )
            throw new BenchError("GRAPH_DATASET", "Source shard counts differ from the dataset totals");
    return {
        scaleFactor: meta.scaleFactor,
        vertices: meta.vertices,
        edges: meta.edges,
        preparedFile,
        sourceDigest: meta.artifacts[meta.prepared]!,
        mappingDigest: hash({ schema: prepared.files["schema.groovy"], converter: prepared.sourceConverterSha256 }),
        schemaDigest: prepared.files["schema.groovy"]?.sha256,
    };
}

// CLI adapters run in their own process. Embedded SDK callers may install a
// custom fetch/dispatcher, and preloaded Node options may configure one too.
function graphPreparationTransport(origin: string, alias: string, authorizationEnv?: string | null) {
    const standalone =
        ["--import-adapter", "--project-adapter"].includes(process.argv[2] ?? "") &&
        resolve(process.argv[1] ?? "") === fileURLToPath(import.meta.url);
    if (!standalone || process.env.NODE_OPTIONS || process.execArgv.length || process.env.NODE_USE_ENV_PROXY === "1")
        return undefined;
    const token = authorizationEnv ? process.env[authorizationEnv] : undefined;
    if (token && /[^ -~]/.test(token)) return undefined;
    let roots: string | undefined;
    if (origin.startsWith("https:")) {
        if (
            process.env.NODE_TLS_REJECT_UNAUTHORIZED ||
            process.env.OPENSSL_CONF ||
            typeof tls.getCACertificates !== "function"
        )
            return undefined;
        roots = tls.getCACertificates("default").join("\n");
        if (!roots) return undefined;
    }
    return { origin, alias, authorizationEnv: authorizationEnv ?? "", roots, userAgent: "node" };
}

function confirmPreparationReply(body: Buffer, expected: string) {
    const result = JSON.parse(body.toString("utf8"));
    if (
        (result.status?.code !== undefined && result.status.code !== 200) ||
        JSON.stringify(result.result?.data) !== JSON.stringify([expected])
    ) {
        throw new BenchError("GRAPH_TARGET", "Unexpected preparation response; target state requires inspection");
    }
}

export function importGraphDataset(datasetDirectory: string, options: GraphImportOptions) {
    return executeGraphImport(datasetDirectory, options);
}
async function importProjectDataset(dataset: string, options: GraphImportOptions & { signal: AbortSignal }) {
    // Embedded callers may install their own transport. Stock project adapters
    // can let the Go importer own the complete workspace and Loader lifecycle.
    if (
        process.argv[2] === "--project-adapter" &&
        options.graphUrl.startsWith("http://") &&
        graphPreparationTransport(options.graphUrl, options.traversalSource, options.authorizationEnv)
    ) {
        const { signal, ...request } = options;
        type ImportResult = Awaited<ReturnType<typeof executeGraphImport>>;
        const result = await controllerJson<{ handled: false } | { ok: true; data: ImportResult }>(
            ["__graph-project-import"],
            { ...request, dataset },
            undefined,
            signal,
        );
        if ("data" in result && result.ok === true) return result.data;
        if (!("handled" in result) || result.handled !== false) throw new Error("Unexpected graph import result");
        signal.throwIfAborted();
    }
    return importGraphDataset(dataset, options);
}
type ReservedImport = { existing: boolean; leaseId?: string; ownerPID: number; deadlineUnixMs?: number };
async function executeGraphImport(
    datasetDirectory: string,
    options: GraphImportOptions,
    exchange?: ScheduleExchange,
    reserved?: ReservedImport,
) {
    const directory = resolve(datasetDirectory),
        out = resolve(options.out);
    const meta = await graphImportSource(directory);
    const { preparedFile } = meta;
    const destination = target(options.graphUrl),
        minimum = options.minimumEdgeCoverage ?? 0.95;
    if (!Number.isFinite(minimum) || minimum <= 0 || minimum > 1)
        throw new BenchError("GRAPH_IMPORT", "minimum-edge-coverage must be greater than zero and at most one");
    const home = resolve(options.loaderHome),
        launcher = join(home, "bin/hugegraph-loader.sh");
    if (!(await lstat(launcher)).isFile()) throw new BenchError("GRAPH_LOADER", "Missing bin/hugegraph-loader.sh");
    const tuning = options.loader ?? graphProjectSchema.shape.loader.parse({});
    const budget = options.budgetMs ?? 6 * 3600000;
    if (!Number.isSafeInteger(budget) || budget < 1000 || budget > 7 * 86400000)
        throw new BenchError("GRAPH_IMPORT_BUDGET", "Import budget must be 1000..604800000 ms");
    const preview = {
        scaleFactor: meta.scaleFactor,
        vertices: meta.vertices,
        edges: meta.edges,
        graphUrl: options.graphUrl,
        minimumEdgeCoverage: minimum,
        verification: "loader-acknowledgements",
        fullContentScan: false,
        requiredCompleteRelation: "person_knows_person",
        budgetMs: budget,
        out,
        prerequisites: [
            "exclusive benchmark graph",
            "empty data and user schema on first import",
            "Loader supporting --retry-times 0",
        ],
    };
    if (options.dryRun) return { ...preview, dispatched: false, written: false };
    const existed =
        reserved?.existing ??
        (await reserveGraphOutput(
            out,
            options.resume,
            "GRAPH_IMPORT_EXISTS",
            "Use --resume for this import or choose a new output",
        ));
    const lease = reserved?.leaseId ? { id: reserved.leaseId, release: async () => {} } : await acquireLock(out);
    const ownerPID = reserved?.leaseId ? reserved.ownerPID : process.pid;
    const remaining =
        reserved?.deadlineUnixMs === undefined
            ? budget
            : Math.max(0, Math.min(budget, reserved.deadlineUnixMs - Date.now()));
    const signal = AbortSignal.any([...(options.signal ? [options.signal] : []), AbortSignal.timeout(remaining)]);
    const end = performance.now() + remaining;
    const { acknowledgeLoad } = await import(pathToFileURL(join(packageRoot, "tools/ldbc-load-ack.mjs")).href);
    const runtimeCache = new Map<string, string>();
    try {
        const runtime = await inspectLoaderInstallation(home, out);
        const stateFile = join(out, "state.json");
        const state = await runNativeSchedule<any>(
            "__graph-import-binding",
            {
                out,
                existing: existed,
                leaseId: lease.id,
                ownerPID,
                sourceDigest: meta.sourceDigest,
                mappingDigest: meta.mappingDigest,
                scale: meta.scaleFactor,
                target: destination,
                alias: options.traversalSource,
                tuning,
                ...(typeof tuning === "object" && !Array.isArray(tuning) ? {} : { tuningFields: { ...tuning } }),
                minimum,
                authorizationEnv: options.authorizationEnv ?? null,
                runtime,
            },
            async (step) => {
                if (step.action === "digest") return hash(step.value);
                if (step.action === "read-state") {
                    const prior = JSON.parse(await readFile(stateFile, "utf8"));
                    return { state: prior, identityDigest: hash(prior.identity) };
                }
                if (step.action === "publish") {
                    if (lease.id || (step.name !== "component.json" && step.name !== "loader.json"))
                        throw Error("Invalid graph configuration publication");
                    await writeJson(join(out, step.name), step.value);
                    return { published: true };
                }
                if (step.action === "file-error") throw nativeFileError(step.fault);
                throw new Error("Unexpected graph import identity action");
            },
        );
        const save = async () => durableJson(stateFile, state);
        const query = async (gremlin: string, expected: string) => {
            signal.throwIfAborted();
            const authorization = options.authorizationEnv ? process.env[options.authorizationEnv] : undefined;
            if (options.authorizationEnv && (!authorization || !/^Bearer [^\s]+$/.test(authorization)))
                throw new BenchError("GRAPH_AUTH", "Use an environment variable containing Bearer authorization");
            const response = await fetch(destination.origin + "/gremlin", {
                method: "POST",
                redirect: "manual",
                headers: {
                    "Content-Type": "application/json",
                    ...(authorization ? { Authorization: authorization } : {}),
                },
                body: JSON.stringify({ gremlin, aliases: { g: options.traversalSource } }),
                signal: AbortSignal.any([
                    signal,
                    AbortSignal.timeout(Math.min(180000, Math.max(1, Math.floor(end - performance.now())))),
                ]),
            });
            if (response.status !== 200) {
                await response.body?.cancel();
                throw new BenchError(
                    "GRAPH_TARGET",
                    `Preparation request failed, HTTP ${response.status}; import stopped`,
                );
            }
            const reader = response.body!.getReader(),
                chunks: Uint8Array[] = [];
            let bytes = 0;
            try {
                for (;;) {
                    const chunk = await reader.read();
                    if (chunk.done) break;
                    bytes += chunk.value.length;
                    if (bytes > 1024 ** 2) throw new BenchError("GRAPH_TARGET", "Preparation response exceeds 1 MiB");
                    chunks.push(chunk.value);
                }
            } finally {
                await reader.cancel();
            }
            confirmPreparationReply(Buffer.concat(chunks), expected);
        };
        type Job = Awaited<ReturnType<typeof planLoaderJobs>>["jobs"][number];
        const loadShard = async (job: Job, index: number, prior?: Parameters<typeof checkLoaderReply>[0]) => {
            const attempt = join(out, `shard-${String(index).padStart(6, "0")}`);
            const jobFile = join(out, `job-${String(index).padStart(6, "0")}.json`);
            const options = { signal, runtimeCache };
            const native = prior
                ? await checkLoaderReply(prior, job.runtime.files, options)
                : await runImportShard(job, out, index, options);
            let ack = native.ack;
            if (!ack) {
                if (native.compatibility === "job") {
                    const existing = await lstat(attempt).then(
                        () => true,
                        (e) => {
                            if (e.code === "ENOENT") return false;
                            throw e;
                        },
                    );
                    if (!existing) {
                        await writeJson(jobFile, job);
                        const process = await runLoaderJob(jobFile, attempt, true, { signal, runtimeCache });
                        await writeJson(join(attempt, "process-result.json"), process);
                    }
                } else if (native.compatibility !== "ack") {
                    throw new Error("Missing graph shard acknowledgement");
                }
                try {
                    ack = await acknowledgeLoad(job, attempt);
                } catch {
                    throw new BenchError(
                        "GRAPH_IMPORT_UNKNOWN",
                        `Shard ${index} has an unconfirmed write outcome. Inspect ${attempt}; automatic replay is disabled`,
                        4,
                    );
                }
                await writeJson(join(attempt, "ack.json"), ack);
            }
            return ack;
        };
        const completed = (snapshot: string, coverage: any) => ({
            ...preview,
            status: "completed",
            snapshot,
            coverage,
            datasetVerified: false,
            performanceAccepted: false,
        });
        if (!exchange && lease.id && process.platform !== "win32") {
            const inherited = { ...process.env },
                cwd = process.cwd();
            const facts = workflowFacts(async (step) => {
                switch (step.action) {
                    case "schema-ready":
                        signal.throwIfAborted();
                        break;
                    case "query":
                        await query(Buffer.from(step.gremlin, "base64").toString("utf8"), step.expected);
                        break;
                    case "snapshot":
                        graphImportSnapshotSchema.parse(step.body);
                        break;
                    case "file-error":
                        throw nativeFileError(step.fault);
                    case "loader-environment":
                        signal.throwIfAborted();
                        return { inherited: cwd === process.cwd() && isDeepStrictEqual(inherited, { ...process.env }) };
                    case "resolve-shard":
                        return loadShard(step.job, step.index, step.reply);
                    default:
                        throw new Error("Unexpected graph import action");
                }
                return {};
            }, "INTERNAL_ERROR");
            const result = await runNativeWorkflow<{ handled: false } | { snapshot: string; coverage: unknown }>(
                "__graph-import-sdk",
                {
                    source: meta,
                    state,
                    directory: out,
                    leaseId: lease.id,
                    ownerPID,
                    minimum,
                },
                facts,
                signal,
            );
            if ("snapshot" in result) return completed(result.snapshot, result.coverage);
            if (result.handled !== false) throw new Error("Invalid graph import result");
        }
        const planned = await planLoaderJobs(preparedFile, join(out, "loader.json"), meta.sourceDigest);
        const rank = (job: any) =>
            job.mapping.vertices.length ? 0 : job.mapping.edges[0].label === "person_knows_person" ? 1 : 2;
        const jobs = planned.jobs.sort((a, b) => rank(a) - rank(b));
        if (state.completedShards !== state.acknowledgements.length || state.completedShards > jobs.length)
            throw new BenchError("GRAPH_IMPORT_STATE", "Acknowledged prefix differs; inspect the original evidence");
        const prefix = state.acknowledgements;
        const checked =
            Array.isArray(prefix) && prefix.length > 0 && prefix.every((f) => typeof f === "string")
                ? await controllerJson<number>(
                      ["__graph-import-prefix", out],
                      prefix.map((digest, i) => ({ digest, request: jobs[i]!.request })),
                  )
                : 0;
        const suffix = Array.isArray(prefix) ? prefix.slice(checked) : prefix;
        for (const [offset, fact] of suffix.entries()) {
            const i = checked + offset;
            const ack = JSON.parse(await readFile(join(out, `shard-${String(i).padStart(6, "0")}/ack.json`), "utf8"));
            if (
                hash(ack) !== fact ||
                ack.requestDigest !== hash(jobs[i]!.request) ||
                ack.records !== jobs[i]!.request.shard!.records
            )
                throw new BenchError(
                    "GRAPH_IMPORT_STATE",
                    "A committed acknowledgement changed; no write was replayed",
                );
        }
        if (state.stage === "new") {
            const http = graphPreparationTransport(
                destination.origin,
                options.traversalSource,
                options.authorizationEnv,
            );
            await runNativeSchedule(
                "__graph-schema",
                {
                    stage: state.stage,
                    schemaPath: join(dirname(preparedFile), "schema.groovy"),
                    schemaDigest: meta.schemaDigest,
                    http,
                },
                async (step) => {
                    if (step.action === "persist") {
                        state.stage = step.stage;
                        await save();
                        return {
                            ok: true,
                            timeoutMs: Math.min(180000, Math.max(1, Math.floor(end - performance.now()))),
                        };
                    } else if (step.action === "invalid-response") {
                        confirmPreparationReply(Buffer.from(step.body, "base64"), step.expected);
                    } else if (step.action === "query") {
                        await query(Buffer.from(step.gremlin, "base64").toString("utf8"), step.expected);
                    } else if (step.action === "file-error") {
                        throw nativeFileError(step.fault);
                    } else throw new Error("Unexpected graph preparation action");
                    return { ok: true };
                },
                signal,
            );
        }
        const schedule = exchange ?? ((plan, handle) => runNativeSchedule("__import-schedule", plan, handle));
        const result: any = await schedule(
            {
                graphWrites: {
                    directory: out,
                    leaseId: lease.id,
                    ownerPID,
                    state,
                    sourceDigest: meta.sourceDigest,
                    vertices: meta.vertices,
                    edges: meta.edges,
                    minimum,
                    target: jobs[0]!.request.target,
                    shards: jobs.map((job) => {
                        const category = job.mapping.vertices.length ? "vertices" : "edges";
                        return {
                            category,
                            label: job.mapping[category][0]!.label,
                            records: job.request.shard!.records,
                            id: job.request.shard!.id,
                            requestDigest: hash(job.request),
                        };
                    }),
                },
            },
            async (step) => {
                if (step.action === "checkpoint") {
                    if (step.name !== "state.json" && step.name !== "snapshot.json")
                        throw Error("Invalid import checkpoint");
                    if (step.name === "snapshot.json") graphImportSnapshotSchema.parse(step.body);
                    if (step.persist) {
                        if (lease.id) throw Error("Unexpected delegated checkpoint");
                        await durableJson(join(out, step.name), step.body);
                    }
                    return { ready: true };
                }
                if (step.action === "ready") return { ready: !signal.aborted };
                if (step.action !== "load" || !Number.isSafeInteger(step.index) || !jobs[step.index])
                    throw Error("Invalid Loader shard index");
                if (signal.aborted) throw Error("Cancelled/deadline reached; do not retry writes");
                return loadShard(jobs[step.index]!, step.index);
            },
        );
        return completed(result.snapshot, result.coverage);
    } finally {
        await lease.release();
    }
}

async function exists(path: string) {
    try {
        await lstat(path);
        return true;
    } catch (e) {
        if ((e as NodeJS.ErrnoException).code === "ENOENT") return false;
        throw e;
    }
}

type GraphProjectOptions = {
    out: string;
    root: string;
    preset?: string;
    budgetMs?: number;
    dryRun?: boolean;
    resume?: boolean;
    signal?: AbortSignal;
};
type GraphProjectPreview = {
    scaleFactor: 1 | 10 | 100;
    dataset: string;
    out: string;
    preset: string;
    budgetMs: number;
    stages: string[];
    verification: string;
    dispatched: boolean;
    written: boolean;
};
type ProjectImport = Extract<Awaited<ReturnType<typeof importGraphDataset>>, { snapshot: unknown }>;
type GraphProjectResult = {
    status: string;
    scaleFactor: 1 | 10 | 100;
    graphProfile: string;
    imported: ProjectImport;
    reports: any[];
    performanceAccepted: boolean;
};
type ProjectSchedule = ScheduleExchange<GraphProjectPreview | GraphProjectResult | void>;

export async function runGraphProject(file: string, options: GraphProjectOptions) {
    let inputs: Awaited<ReturnType<typeof readProjectInputsWithSDK>> | undefined;
    let domain: ReturnType<typeof projectFacts> | undefined;
    let measurement: ReturnType<typeof throughputDomain> | undefined;
    const facts = workflowFacts(
        async (step) => {
            if (step.action === "project-inputs") {
                inputs = await readProjectInputsWithSDK(file, options);
                return inputs;
            }
            if (step.action === "project-bind") {
                inputs ??= step.inputs;
                if (!inputs || domain) throw new Error("Invalid graph project binding");
                domain = projectFacts(inputs, options, step.budgetMs);
                return { bound: true };
            }
            if (!domain) throw new Error("Missing graph project binding");
            if (step.action === "measurement-bind") {
                domain.signal.throwIfAborted();
                await measurement?.release();
                const root = resolve(options.root);
                measurement = throughputDomain(step.file, {
                    ...step.options,
                    root,
                    track: "graph",
                    signal: domain.signal,
                });
                return { root };
            }
            if (step.action === "measurement-fact") {
                if (!measurement) throw new Error("Missing graph measurement binding");
                return measurement.handle(step.fact);
            }
            return domain.perform(step);
        },
        "THROUGHPUT_FAILURE",
        () => measurement?.childReleased() ?? true,
    );
    // SDK-only values such as NaN must reach their original validator intact.
    const nativeInput =
        typeof file === "string" &&
        typeof options.out === "string" &&
        (options.budgetMs == null || Number.isSafeInteger(options.budgetMs)) &&
        (options.preset == null || typeof options.preset === "string");
    try {
        return await runNativeWorkflow<GraphProjectPreview | GraphProjectResult>(
            "__graph-project-sdk",
            {
                root: typeof options.root === "string" ? options.root : undefined,
                node: process.execPath,
                input: nativeInput
                    ? {
                          file,
                          out: options.out,
                          preset: options.preset ?? "both",
                          budgetMs: options.budgetMs ?? 21600000,
                          dryRun: Boolean(options.dryRun),
                          resume: Boolean(options.resume),
                      }
                    : undefined,
            },
            facts,
            options.signal,
        );
    } finally {
        try {
            await measurement?.release();
        } finally {
            await domain?.release();
        }
    }
}

async function readProjectInputsWithSDK(file: string, options: GraphProjectOptions) {
    const config = await readJson(file, graphProjectSchema),
        base = dirname(resolve(file));
    target(config.graphUrl);
    const preset = options.preset ?? "both";
    if (!["quick", "standard", "both"].includes(preset))
        throw new BenchError("GRAPH_PRESET", "Use quick, standard or both");
    const budget = options.budgetMs ?? 6 * 3600000;
    if (!Number.isSafeInteger(budget) || budget < 1000 || budget > 7 * 86400000)
        throw new BenchError("GRAPH_PROJECT_BUDGET", "budget-ms must be 1000..604800000");
    const out = resolve(options.out),
        dataset = config.dataset ? resolve(base, config.dataset) : join(out, "dataset");
    const profile = resolve(base, config.profile),
        loaderHome = resolve(base, config.loaderHome);
    const input = await inspectHttpInput(profile);
    if (input.profile.schemaVersion !== 2) throw new BenchError("GRAPH_EXECUTOR", "Use a registered Go profile");
    const plan = {
        scaleFactor: config.scaleFactor,
        dataset,
        out,
        preset,
        budgetMs: budget,
        prepared: Boolean(config.dataset),
        dryRun: Boolean(options.dryRun),
        resume: Boolean(options.resume),
    };
    return {
        config,
        plan,
        profile,
        loaderHome,
        settings: config.settings ? resolve(base, config.settings) : undefined,
        authorizationEnv: input.profile.authorizationEnv,
    };
}

async function executeGraphProject(
    inputs: Awaited<ReturnType<typeof readProjectInputsWithSDK>>,
    options: GraphProjectOptions,
    schedule: ProjectSchedule,
) {
    const { plan, config, profile, loaderHome, settings } = inputs;
    if (options.dryRun) {
        const preview = await schedule(plan, async () => {
            throw new Error("Unexpected graph project preview action");
        });
        if (!preview) throw new Error("Missing graph project preview");
        return preview;
    }
    const startedAtMs = Date.now();
    const facts = projectFacts(inputs, options, plan.budgetMs);
    try {
        const workspace = { config, profile, loaderHome, settings };
        return await schedule({ ...plan, startedAtMs, workspace }, facts.perform);
    } finally {
        await facts.release();
    }
}

function projectFacts(
    inputs: Awaited<ReturnType<typeof readProjectInputsWithSDK>>,
    options: GraphProjectOptions,
    budget: number,
) {
    const {
        config,
        plan: { out, dataset, preset },
        profile,
        loaderHome,
        settings,
        authorizationEnv,
    } = inputs;
    const signal = AbortSignal.any([...(options.signal ? [options.signal] : []), AbortSignal.timeout(budget)]);
    let lease: Awaited<ReturnType<typeof acquireLock>> | undefined;
    const graphProfile = join(out, "graph.json");
    return {
        signal,
        release: async () => {
            await lease?.release();
        },
        perform: async (step: any) => {
            switch (step.action) {
                case "workspace": {
                    const existing =
                        step.existing ??
                        (await reserveGraphOutput(
                            out,
                            options.resume,
                            "GRAPH_PROJECT_EXISTS",
                            "Choose a new output or --resume the original project",
                        ));
                    lease = await acquireLock(out);
                    return { existing, leaseId: lease.id, ownerPID: process.pid };
                }
                case "workspace-file-error":
                    throw nativeFileError(step.fault);
                case "workspace-identity":
                    return {
                        config,
                        profile: await fileHash(profile),
                        settings: settings ? await fileHash(settings) : null,
                        dataset,
                        loaderHome,
                        preset,
                    };

                case "prepare-dataset":
                    await prepareGraphDataset(
                        {
                            out: dataset,
                            scale: config.scaleFactor,
                            resume: (await exists(dataset)) && options.resume,
                        },
                        signal,
                    );
                    break;
                case "project-expired":
                    signal.throwIfAborted();
                    throw new DOMException("The operation was aborted due to timeout", "TimeoutError");
                case "dataset-metadata":
                    return {
                        scaleFactor: (await readJson(join(dataset, "dataset.json"), datasetSchema)).scaleFactor,
                    };
                case "import-by-acknowledgements": {
                    signal.throwIfAborted();
                    return importProjectDataset(dataset, {
                        out: join(out, "import"),
                        loaderHome,
                        graphUrl: config.graphUrl,
                        traversalSource: config.traversalSource,
                        loader: config.loader,
                        authorizationEnv,
                        minimumEdgeCoverage: config.minimumEdgeCoverage,
                        budgetMs: step.budgetMs,
                        signal,
                        resume: options.resume,
                    });
                }
                case "prepare-graph-profile":
                    await prepareGraphProfile(step.state.reference, profile, {
                        out: graphProfile,
                        graphUrl: config.graphUrl,
                        traversalSource: config.traversalSource,
                        importSnapshot: step.state.snapshot,
                        minEdgeCoverage: config.minimumEdgeCoverage,
                        reuse: options.resume,
                    });
                    break;
                case "verify-identity":
                    if (hash(JSON.parse(await readFile(join(out, "project.json"), "utf8"))) !== hash(step.state))
                        throw new BenchError(
                            "GRAPH_PROJECT_CHANGED",
                            "Project, profile or selected presets changed; use a new workspace",
                        );
                    break;
                case "read-state": {
                    const state = JSON.parse(await readFile(join(out, step.preset, "state.json"), "utf8"));
                    // Accessing status also preserves the historical error for JSON null.
                    void state.status;
                    return { state };
                }
                case "profile-digest":
                    return { digest: await fileHash(graphProfile) };
                case "reuse": {
                    const previous = join(out, step.preset);
                    return {
                        ...step.state,
                        reportJson: join(previous, "report/report.json"),
                        reportHtml: join(previous, "report/report.html"),
                        reused: true,
                    };
                }
                case "measure": {
                    signal.throwIfAborted();
                    return runHttpThroughput(graphProfile, {
                        out: join(out, step.preset),
                        root: options.root,
                        preset: step.preset,
                        track: "graph",
                        budgetMs: step.budgetMs,
                        signal,
                        settings,
                    });
                }
                case "finish":
                    return { status: step.status };
                default:
                    throw new Error("Unexpected graph project stage: " + step.action);
            }
            return {};
        },
    };
}

function statusFields(state: Record<string, any>) {
    return {
        kind: state.kind,
        stage: state.stage,
        status: state.status,
        scaleFactor: state.scaleFactor ?? state.identity?.scaleFactor,
        completedShards: state.completedShards,
        currentShard: state.current,
        coverage: state.coverage,
        activeTask: state.activeTask,
        failure: state.failure,
        incomplete: state.incomplete,
    };
}

export async function graphStatus(directory: string) {
    const out = resolve(directory);
    if (out.includes("\0")) await lstat(join(out, "prepare-state.json"));
    type Row = { name: string; state?: string; source?: string; file?: NativeFileFault; problem?: string };
    const { data } = await controllerJson<{ data: { rows: Row[]; scope: string } }>(
        ["__graph-status", out],
        {},
        160 * 1024 ** 2,
    );
    const states: Record<string, unknown> = {};
    for (const row of data.rows) {
        if (row.file) throw nativeFileError(row.file);
        if (row.problem) throw new BenchError("GRAPH_STATUS", row.problem);
        // The historical SDK includes undefined own properties, and gives JSON.parse
        // the original bytes for malformed or unusually deeply nested documents.
        states[row.name] =
            row.source !== undefined
                ? statusFields(JSON.parse(Buffer.from(row.source, "base64").toString("utf8")))
                : { ...statusFields({}), ...JSON.parse(row.state!) };
    }
    return { directory: out, states, scope: data.scope };
}

if (
    ["--project-status", "--format-status"].includes(process.argv[2]!) &&
    resolve(process.argv[1]!) === fileURLToPath(import.meta.url)
) {
    await writeComponentResult(async () => {
        const chunks: Buffer[] = [];
        for await (const chunk of process.stdin) chunks.push(chunk);
        const value = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        return process.argv[2] === "--project-status" ? statusFields(value) : value;
    });
}

if (process.argv[2] === "--project-adapter" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await serveWorkflow(async ({ file, options }, signal, schedule) => {
        const runOptions = { ...options, budgetMs: Number(options.budgetMs), signal };
        const inputs = options.projectInputs ?? (await readProjectInputsWithSDK(file, runOptions));
        await executeGraphProject(inputs, runOptions, schedule);
    });
}

if (process.argv[2] === "--import-adapter" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await serveWorkflow(({ file, options }, signal, exchange) =>
        executeGraphImport(
            file,
            {
                ...options,
                minimumEdgeCoverage: Number(options.minEdgeCoverage),
                budgetMs: Number(options.budgetMs),
                signal,
            },
            exchange,
            options.reservedImport,
        ),
    );
}
