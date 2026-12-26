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
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { hash, readJsonWithDigest, writeComponentResult, readJson } from "./io.js";

import { controllerJson } from "./native-task-plan.js";
import { catalogSchema, coverageSchema, positive, sf100Stages, sha } from "./sf100-planning-contracts.js";

export const sf100SuiteId = "hgbench-snb-interactive-v1-sf100";
export const operationIds = [
    ...Array.from({ length: 14 }, (_, i) => `IC${i + 1}`),
    ...Array.from({ length: 7 }, (_, i) => `IS${i + 1}`),
    ...Array.from({ length: 8 }, (_, i) => `IU${i + 1}`),
];
const bytes = z.string().regex(/^[1-9][0-9]{0,19}$/);
const artifact = z.strictObject({ path: z.string().min(1), sha256: sha });
const node = z.strictObject({
    id: z.string().min(1),
    role: z.enum(["server", "pd", "store", "driver"]),
    host: z.string().min(1),
    cpuCores: positive,
    memoryBytes: bytes,
    diskBudgetBytes: bytes,
    version: z.string().min(1),
    configSha256: sha,
});
export const sf100PlanSchema = z.strictObject({
    schemaVersion: z.literal(1),
    kind: z.literal("sf100-benchmark-plan"),
    suite: z.literal(sf100SuiteId),
    catalog: z.string().min(1),
    workload: z.strictObject({
        operations: z.array(z.string()).length(29),
        scheduler: z.literal("official-ldbc-driver"),
        parameterPolicy: z.literal("same-scale-official-parameters-and-driver-short-reads"),
        updatePolicy: z.literal("official-dependencies-and-timestamps"),
    }),
    target: z
        .strictObject({
            backend: z.literal("hstore"),
            graph: z.string().min(1),
            isolation: z.literal("dedicated-benchmark-graph"),
            deployment: z.enum(["multi-host", "single-host-multi-store"]).default("multi-host"),
            replicas: positive,
            partitions: positive,
            nodes: z.array(node).min(4),
        })
        .nullable(),
    budgets: z
        .strictObject({
            downloadPerAssetBytes: bytes,
            expandedBytes: bytes,
            workspaceBytes: bytes,
            reserveBytes: bytes,
            estimate: artifact,
        })
        .nullable(),
    execution: z.strictObject({
        timeCompressionRatio: z.number().finite().positive().nullable(),
        warmupSeconds: positive.nullable(),
        measurementSeconds: positive.nullable(),
        repetitions: z.number().int().min(3).max(100),
        seed: z.number().int().min(0).max(0xffffffff),
        cache: z.strictObject({ mode: z.enum(["warm", "cold"]), procedure: z.string().min(1) }).nullable(),
        restore: z.strictObject({
            method: z.enum(["reload-initial", "verified-snapshot"]),
            snapshot: artifact.nullable(),
            beforeEveryRepetition: z.literal(true),
            restartUpdateStream: z.literal(true),
        }),
    }),
    validation: z.strictObject({
        policy: z.literal("ordered-reference-replay-and-import-integrity"),
        referenceBundle: artifact.nullable(),
        onFailure: z.literal("invalidate-run"),
        missingOperations: z.literal("invalidate-run"),
    }),
    components: z.strictObject({
        converter: artifact.nullable(),
        loader: artifact.nullable(),
        driver: artifact.nullable(),
    }),
    evidence: z.strictObject({
        retainRawResults: z.literal(true),
        retainScheduledAndActualTimes: z.literal(true),
        retainTopologyAndResources: z.literal(true),
        resumeMeasurement: z.literal("new-attempt-from-restored-state"),
    }),
});
export type Sf100Plan = z.infer<typeof sf100PlanSchema>;
export const sf100ComponentManifestSchema = z.strictObject({
    protocolVersion: z.literal(1),
    kind: z.literal("sf100-component"),
    role: z.enum(["converter", "loader", "driver"]),
    id: z.string().min(1),
    version: z.string().min(1),
    command: z.array(z.string().min(1)).min(1),
    trackedFiles: z.array(artifact).min(1),
    capabilities: z.strictObject({
        scale: z.enum(["1", "10", "100"]),
        serializer: z.literal("CsvBasic"),
        operations: z.array(z.string()),
        checkpoint: z.enum(["immutable-shard", "reconcile-before-retry", "restart-from-restored-state"]),
    }),
});

type Deployment = NonNullable<Sf100Plan["target"]>["deployment"];
type Sf100Report = {
    schemaVersion: number;
    kind: string;
    suite: string;
    scale: string;
    contractValid: boolean;
    executionReady: boolean;
    executed: boolean;
    officialBenchmarkClaimAllowed: boolean;
    topology: {
        deployment: Deployment;
        declaredHosts: number;
        declaredStoreHosts: number;
        crossHostBehaviorVerified: boolean;
        driverSharesStoreHost: boolean;
        comparisonGroup: Deployment;
        scope: string;
    } | null;
    digest: string;
    identity: {
        plan: Sf100Plan;
        catalog: z.infer<typeof catalogSchema>;
        coverage: z.infer<typeof coverageSchema>;
        components: Record<string, unknown>;
    };
    blockers: { code: string; field: string; message: string }[];
    stages: typeof sf100Stages;
    repetitions: { count: number; repeatStages: string[]; failedAttempt: string };
    requiredMetrics: string[];
    resourceEstimate: {
        status: string;
        basis: z.infer<typeof artifact> | null;
        totalBytes: null;
        durationSeconds: null;
    };
    verificationScope: string;
};
export async function inspectSf100Plan(file: string): Promise<Sf100Report> {
    if (typeof file !== "string" || file.includes("\0")) {
        await readJson(file, sf100PlanSchema);
        resolve(file);
    }
    return (
        await controllerJson<{ data: Sf100Report }>(
            ["__sf100-study-plan"],
            { file, node: process.execPath },
            64 * 1024 ** 2,
            "process-signals",
        )
    ).data;
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
    await writeComponentResult(async () => {
        const [step, kind, path] = process.argv.slice(2);
        if (step === "--read-document") {
            const limit = 8 * 1024 ** 2;
            switch (kind) {
                case "sf100-plan":
                    return { value: await readJson(path!, sf100PlanSchema, limit) };
                case "sf100-component":
                    return readJsonWithDigest(path!, sf100ComponentManifestSchema, limit);
                case "coverage":
                    return { value: await readJson(path!, coverageSchema, limit) };
                case "catalog":
                    return { value: await readJson(path!, catalogSchema, limit) };
            }
        }
        if (step === "--identity") {
            const chunks: Buffer[] = [];
            for await (const chunk of process.stdin) chunks.push(chunk);
            return { digest: hash(JSON.parse(Buffer.concat(chunks).toString("utf8"))) };
        }
        if (step === "--resolve") return { path: resolve(kind!, path!) };
        throw new Error("Invalid SF100 plan component action");
    });
}
