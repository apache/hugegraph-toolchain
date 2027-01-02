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
export const sha = z.string().regex(/^[a-f0-9]{64}$/);
export const positive = z.number().int().positive().max(Number.MAX_SAFE_INTEGER);
const assetSchema = z.strictObject({
    id: z.string(),
    role: z.enum(["initial", "parameters", "updates"]),
    scale: z.literal("100"),
    url: z.string().url(),
    sha256: sha.nullable(),
    bytes: positive.nullable(),
    checksumAuthority: z.string(),
    updatePartitions: positive.optional(),
});
export const catalogSchema = z.strictObject({
    schemaVersion: z.literal(1),
    id: z.literal("ldbc-snb-interactive-v1-official"),
    sourcePage: z.string().url(),
    workload: z.literal("SNB Interactive v1"),
    serializer: z.literal("CsvBasic"),
    dateFormatter: z.literal("LongDateFormatter"),
    driver: z.strictObject({ repository: z.string(), commit: z.string().regex(/^[a-f0-9]{40}$/) }),
    reference: z.strictObject({ repository: z.string(), commit: z.string().regex(/^[a-f0-9]{40}$/) }),
    assets: z.array(assetSchema).length(3),
    validationPolicy: z.string(),
});
export const coverageSchema = z.object({
    operations: z.array(
        z.object({
            id: z.string(),
            adapterStatus: z.string(),
            fullDriverValidation: z.string(),
        }),
    ),
});

export const sf100Stages = [
    {
        id: "assets",
        dependsOn: [],
        requires: ["frozen-catalog", "byte-budgets"],
        produces: ["verified-archive-inventory"],
        effect: "network-and-cache-write",
    },
    {
        id: "convert",
        dependsOn: ["assets"],
        requires: ["converter"],
        produces: ["schema", "immutable-shards", "counts-and-endpoint-checks"],
        effect: "workspace-write",
    },
    {
        id: "load",
        dependsOn: ["convert"],
        requires: ["loader", "isolated-target"],
        produces: ["import-receipts", "reconciled-counts"],
        effect: "database-write",
    },
    {
        id: "validate",
        dependsOn: ["load"],
        requires: ["driver", "reference-bundle"],
        produces: ["ordered-replay-validation"],
        effect: "database-read-write",
    },
    {
        id: "restore",
        dependsOn: ["validate"],
        requires: ["restore-proof"],
        produces: ["initial-state-identity", "update-offset-zero"],
        effect: "database-restore",
    },
    {
        id: "measure",
        dependsOn: ["restore"],
        requires: ["cache-procedure", "driver-settings", "environment-observations"],
        produces: ["raw-results", "schedule-and-resource-logs"],
        effect: "database-read-write",
    },
    {
        id: "report",
        dependsOn: ["measure"],
        requires: ["complete-evidence"],
        produces: ["validity-verdict", "per-operation-metrics"],
        effect: "report-write",
    },
];

export const sf100Metrics = [
    "throughput",
    "latency-per-operation",
    "scheduled-start",
    "actual-start",
    "completion",
    "errors",
    "timeouts",
    "late-operations",
    "driver-saturation",
    "server-store-resources",
    "partition-and-replica-placement",
];
