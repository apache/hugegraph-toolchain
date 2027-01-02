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
import { readFile, writeFile, mkdir } from "node:fs/promises";
import { createHash } from "node:crypto";
import { controllerJson } from "./native-task-plan.js";
import { execFileSync } from "node:child_process";
import { controllerPath } from "./native-controller.js";
import { dirname, resolve } from "node:path";
import { z } from "zod";
import {
    graphBindingSchema,
    graphImportSnapshotSchema,
    graphRuleSchema,
    httpGoProfileSchema,
    type HttpGoProfile,
} from "./http-contracts.js";
import { inspectHttpInput, validateHttpProfile } from "./http.js";
import { goBaseProfile } from "./http-go.js";
import { BenchError, hash, nativeFileError, type NativeFileFault } from "./io.js";
export const graphCases = ["point", "neighbors", "common", "shortest", "gremlin-neighbors"] as const;
export const legacyGraphInitializationPolicy = {
    policy: "graph-gremlin-once-v1",
    caseId: "gremlin-neighbors",
    parameterIndex: 0,
    requests: 1,
    requestTimeoutMs: 30000,
    budgetMs: 60000,
    maxTraceBytes: 1048576,
} as const;
export const graphInitializationPolicy = {
    policy: "graph-cases-once-v1",
    caseIds: graphCases,
    parameterIndex: 0,
    requests: graphCases.length,
    requestTimeoutMs: 30000,
    budgetMs: 180000,
    maxTraceBytes: 1048576,
} as const;

type QueryProfile = Pick<HttpGoProfile, "graph" | "cases">;
type InitializationPolicy = typeof graphInitializationPolicy | typeof legacyGraphInitializationPolicy;

function nativeGraphProfile(
    action: "bind" | "verify" | "initialize",
    profile: QueryProfile,
    options?: { policy: InitializationPolicy; maxTraceBytes: number },
): { digest?: string; profile?: HttpGoProfile } | undefined {
    let input: string;
    try {
        let jsonOnly = true;
        input = JSON.stringify({ profile, ...options }, function (key, value) {
            const original = this[key];
            if (
                original === undefined ||
                typeof original === "function" ||
                typeof original === "symbol" ||
                (typeof original === "number" && !Number.isFinite(original)) ||
                (original && typeof original === "object" && typeof original.toJSON === "function")
            )
                jsonOnly = false;
            return value;
        });
        if (!jsonOnly) return undefined;
    } catch {
        return undefined;
    }
    if (Buffer.byteLength(input) > 8 * 1024 * 1024) return undefined;
    let result;
    try {
        result = JSON.parse(
            execFileSync(controllerPath, ["__graph-query-profile", action], {
                input,
                encoding: "utf8",
                maxBuffer: 16 * 1024 * 1024,
            }),
        );
    } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
        throw error;
    }
    if (!result.handled) return undefined;
    if (result.error) throw new BenchError(result.error.code, result.error.message, result.error.exitCode);
    return result;
}

export function graphInitializationProfile(
    profile: HttpGoProfile,
    maxTraceBytes: number,
    policy: InitializationPolicy = graphInitializationPolicy,
) {
    const compiled = nativeGraphProfile("initialize", profile, { policy, maxTraceBytes });
    if (compiled?.profile) return compiled.profile;
    verifySourceGraphProfile(profile);
    const legacy = policy.policy === legacyGraphInitializationPolicy.policy;
    return httpGoProfileSchema.parse({
        ...profile,
        name: legacy ? "initialize-gremlin-neighbors" : "initialize-graph-cases",
        cases: legacy ? [profile.cases.find((c) => c.id === policy.caseId)!] : profile.cases,
        loads: [{ id: "probe-one", model: "closed", concurrency: 1 }],
        requestTimeoutMs: policy.requestTimeoutMs,
        warmupMs: 0,
        durationMs: 1000,
        repeats: 1,
        maxRequestsPerPhase: 1,
        maxTraceBytes,
    });
}
const parameterSchema = z.strictObject({
    id: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/),
    stratum: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/),
    source: z.string().min(1).max(1024),
    target: z.string().min(1).max(1024).optional(),
    rule: graphRuleSchema,
});
export const graphReferenceSchema = z.strictObject({
    schemaVersion: z.literal(1),
    kind: z.literal("graph-query-reference"),
    dataset: graphBindingSchema.shape.dataset,
    origin: z.literal("independent-csv"),
    provenance: z.record(z.string(), z.json()),
    pools: z.strictObject(
        Object.fromEntries(graphCases.map((id) => [id, z.array(parameterSchema).min(1).max(100000)])) as Record<
            (typeof graphCases)[number],
            z.ZodArray<typeof parameterSchema>
        >,
    ),
});
function sourceBundle(profile: QueryProfile) {
    const { bundleSha256: _, ...binding } = profile.graph!;
    return hash({ binding, cases: profile.cases });
}
export function verifyGraphProfile(p: QueryProfile) {
    if (!nativeGraphProfile("verify", { graph: p.graph, cases: p.cases })) verifySourceGraphProfile(p);
}

function verifySourceGraphProfile(p: QueryProfile) {
    if (
        !p.graph ||
        p.graph.bundleSha256 !== sourceBundle(p) ||
        hash(p.cases.map((c) => c.id)) !== hash(graphCases) ||
        p.cases.some((c) => !c.requestPool)
    )
        throw new BenchError(
            "GRAPH_BUNDLE",
            "Frozen five-case graph bundle changed; prepare a new profile from its independent reference",
        );
}
type GraphPrepareOptions = {
    out: string;
    graphUrl: string;
    traversalSource: string;
    importSnapshot?: string;
    minEdgeCoverage?: string | number;
    reuse?: boolean;
};

export async function prepareGraphProfile(reference: string, profile: string, options: GraphPrepareOptions) {
    if (typeof options.minEdgeCoverage === "number" && !Number.isFinite(options.minEdgeCoverage))
        return prepareGraphProfileWithSDK(reference, profile, options);
    const reply = await controllerJson<{
        handled: boolean;
        data?: Awaited<ReturnType<typeof prepareGraphProfileWithSDK>>;
        file?: NativeFileFault;
        error?: { code: string; message: string; exitCode: number; details?: unknown };
    }>(["__graph-prepare"], { reference, profile, options });
    if (reply.file) throw nativeFileError(reply.file);
    if (reply.error)
        throw new BenchError(reply.error.code, reply.error.message, reply.error.exitCode, false, reply.error.details);
    return reply.handled ? reply.data! : prepareGraphProfileWithSDK(reference, profile, options);
}

async function prepareGraphProfileWithSDK(reference: string, profile: string, options: GraphPrepareOptions) {
    const raw = await readFile(resolve(reference));
    if (raw.length > 3 * 1024 * 1024)
        throw new BenchError(
            "GRAPH_REFERENCE_SIZE",
            "Reference exceeds 3 MiB; reduce the declared pool or split a custom suite",
        );
    const source = graphReferenceSchema.parse(JSON.parse(raw.toString()));
    if (
        source.dataset.scaleFactor === 100 &&
        (source.dataset.vertices !== 282637871 || source.dataset.edges !== 1775513741)
    )
        throw new BenchError("GRAPH_SCALE", "Full SF100 counts must be declared in the independent reference");
    let imported: z.infer<typeof graphBindingSchema>["imported"];
    if (options.importSnapshot) {
        const raw = await readFile(resolve(options.importSnapshot));
        if (raw.length > 1048576) throw new BenchError("GRAPH_IMPORT", "Import snapshot exceeds 1 MiB");
        const snapshot = graphImportSnapshotSchema.parse(JSON.parse(raw.toString()));
        const minimumEdgeCoverage = Number(options.minEdgeCoverage ?? 0.95);
        validateGraphImport(snapshot, source.dataset, minimumEdgeCoverage);
        imported = { snapshot, minimumEdgeCoverage, artifactSha256: createHash("sha256").update(raw).digest("hex") };
    } else if (options.minEdgeCoverage !== undefined) {
        throw new BenchError("GRAPH_IMPORT", "--min-edge-coverage requires --import-snapshot");
    }
    const input = await inspectHttpInput(resolve(profile));
    if (input.profile.schemaVersion !== 2)
        throw new BenchError("GRAPH_EXECUTOR", "Register the current Go executor first");
    const base = input.profile;
    const root = new URL(options.graphUrl);
    if (
        !/^https?:$/.test(root.protocol) ||
        root.username ||
        root.password ||
        root.search ||
        root.hash ||
        !/\/graphs\/[^/]+\/?$/.test(root.pathname)
    )
        throw new BenchError("GRAPH_URL", "Use an explicit graph URL without credentials/query/fragment");
    if (!/^[a-zA-Z0-9_-]{1,128}$/.test(options.traversalSource))
        throw new BenchError("GRAPH_ALIAS", "Use an explicit traversal-source alias");
    const prefix = root.pathname.includes("/graphspaces/")
        ? root.pathname.split("/graphspaces/")[0]
        : root.pathname.split("/graphs/")[0];
    const graphRoot = root.href.replace(/\/$/, "") + "/";
    const cases = await controllerJson<HttpGoProfile["cases"]>(["__graph-query-cases"], {
        vertices: new URL("graph/vertices/", graphRoot).href,
        traversers: new URL("traversers/", graphRoot).href,
        gremlin: new URL(prefix + "/gremlin", root.origin).href,
        alias: options.traversalSource,
        pools: source.pools,
    });
    const result = httpGoProfileSchema.parse({
        ...base,
        name: "graph-query",
        benchmark: undefined,
        endpoint: root.origin + (prefix || ""),
        cases,
        serviceChecks: true,
        target: {
            ...base.target,
            evidenceFiles: [
                ...new Set([
                    ...base.target.evidenceFiles.map((f) => resolve(dirname(resolve(profile)), f)),
                    resolve(reference),
                    ...(options.importSnapshot ? [resolve(options.importSnapshot)] : []),
                ]),
            ],
        },
        executor: {
            ...base.executor,
            binary: { ...base.executor.binary, path: resolve(dirname(resolve(profile)), base.executor.binary.path) },
        },
        graph: {
            suiteId: "hgbench-graph-query-v0.1",
            version: "0.1.0",
            bundleSha256: "0".repeat(64),
            dataset: source.dataset,
            ...(imported ? { imported } : {}),
            reference: { origin: source.origin, artifactSha256: createHash("sha256").update(raw).digest("hex") },
            selection: "sequence-modulo-pool-v1",
        },
    });
    const bound = nativeGraphProfile("bind", { graph: result.graph, cases: result.cases });
    if (bound?.digest) result.graph!.bundleSha256 = bound.digest;
    else {
        result.graph!.bundleSha256 = sourceBundle(result);
        verifySourceGraphProfile(result);
    }
    validateHttpProfile(goBaseProfile(result));
    await mkdir(dirname(resolve(options.out)), { recursive: true });
    let reused = false;
    if (options.reuse) {
        try {
            const previous = JSON.parse(await readFile(resolve(options.out), "utf8"));
            if (hash(previous) !== hash(result))
                throw new BenchError("GRAPH_PROFILE_CHANGED", "Existing graph profile differs from the current inputs");
            reused = true;
        } catch (e) {
            if ((e as NodeJS.ErrnoException).code !== "ENOENT") throw e;
        }
    }
    if (!reused)
        await writeFile(resolve(options.out), JSON.stringify(result, null, 2) + "\n", { flag: "wx", mode: 0o600 });
    return {
        profile: resolve(options.out),
        graph: result.graph,
        pools: result.cases.map((c) => ({
            caseId: c.id,
            size: c.requestPool!.length,
            strata: [...new Set(c.requestPool!.map((r) => r.stratum))],
        })),
        dispatched: false,
        performanceAccepted: false,
    };
}

export function validateGraphImport(
    snapshot: z.infer<typeof graphImportSnapshotSchema>,
    source: z.infer<typeof graphBindingSchema>["dataset"],
    minimum: number,
) {
    if (
        !Number.isFinite(minimum) ||
        minimum <= 0 ||
        minimum > 1 ||
        snapshot.sourceManifestSha256 !== source.manifestSha256 ||
        snapshot.expectedVertices !== source.vertices ||
        snapshot.expectedEdges !== source.edges ||
        snapshot.vertices !== source.vertices ||
        snapshot.edges > source.edges ||
        snapshot.edges / source.edges < minimum
    )
        throw new BenchError("GRAPH_IMPORT", "Import snapshot identity, counts or minimum edge coverage differs");
    const seen = new Set<string>();
    const totals: Record<"vertices" | "edges", [bigint, bigint]> = { vertices: [0n, 0n], edges: [0n, 0n] };
    for (const row of snapshot.labels) {
        const key = row.category + ":" + row.label;
        const expected = BigInt(row.expected),
            actual = BigInt(row.acknowledged);
        if (seen.has(key) || actual > expected || expected - actual !== BigInt(row.missing))
            throw new BenchError("GRAPH_IMPORT", "Invalid per-label import counts");
        seen.add(key);
        totals[row.category][0] += expected;
        totals[row.category][1] += actual;
    }
    if (
        totals.vertices[0] !== BigInt(source.vertices) ||
        totals.vertices[1] !== BigInt(snapshot.vertices) ||
        totals.edges[0] !== BigInt(source.edges) ||
        totals.edges[1] !== BigInt(snapshot.edges)
    )
        throw new BenchError("GRAPH_IMPORT", "Per-label import totals differ");
    const knows = snapshot.labels.find((r) => r.category === "edges" && r.label === "person_knows_person");
    if (!knows || knows.expected !== knows.acknowledged)
        throw new BenchError("GRAPH_IMPORT", "The frozen query reference requires complete person_knows_person edges");
}

export async function describeGraphQueries() {
    const { graphThroughputPresets, throughputFixedMs } = await import("./throughput.js");
    return {
        track: "graph",
        suite: "hgbench-graph-query-v0.1",
        cases: graphCases,
        presets: graphThroughputPresets,
        fixedWindowMs: Object.fromEntries(
            Object.entries(graphThroughputPresets).map(([k, v]) => [k, throughputFixedMs(5, v)]),
        ),
        reference: "independent CSV adjacency; no SUT-derived answers",
        dataset: "SF1 by default; optional SF10/SF100; both presets use the same selected graph",
        defaultScaleFactor: 1,
        performanceAccepted: false,
    };
}
