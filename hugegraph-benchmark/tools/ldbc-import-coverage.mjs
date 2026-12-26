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

import { execFileSync } from "node:child_process";
import { controllerPath } from "../dist/native-controller.js";

// The returned coverage describes only the supplied receipt prefix. stopAt is
// the planned boundary for the writer and never qualifies an unacknowledged row.
export function planImportCoverage(jobs, acknowledged, minimumEdgeCoverage = 0.95, requiredEdgeLabels = []) {
    if (!Number.isFinite(minimumEdgeCoverage) || minimumEdgeCoverage <= 0 || minimumEdgeCoverage > 1)
        throw Error("minimumEdgeCoverage must be greater than 0 and at most 1");
    if (!Number.isSafeInteger(acknowledged) || acknowledged < 0 || acknowledged > jobs.length)
        throw Error("Invalid acknowledged prefix");
    const seen = new Set();
    const shards = jobs.map((job) => {
        const vertex = job.mapping.vertices.length === 1 && job.mapping.edges.length === 0;
        const edge = job.mapping.edges.length === 1 && job.mapping.vertices.length === 0;
        if ((!vertex && !edge) || seen.has(job.request.shard.id)) throw Error("Invalid or duplicate source shard");
        seen.add(job.request.shard.id);
        if (!/^(0|[1-9][0-9]*)$/.test(job.request.shard.records)) throw Error("Invalid source record count");
        const category = vertex ? "vertices" : "edges";
        return {
            category,
            label: job.mapping[category][0].label ?? "unknown",
            records: String(job.request.shard.records),
        };
    });
    const input = JSON.stringify({
        shards,
        prefix: acknowledged,
        minimum: minimumEdgeCoverage,
        required: requiredEdgeLabels,
    });
    const { stopAt, accepted, requiredLabelsComplete, fullImport, counts, labels } = JSON.parse(
        execFileSync(controllerPath, ["__import-coverage"], {
            input,
            encoding: "utf8",
            maxBuffer: Math.max(1048576, Buffer.byteLength(input) * 4),
        }),
    );
    for (const row of Object.values(counts))
        row.fraction = row.expected === "0" ? 0 : Number(row.acknowledged) / Number(row.expected);
    return {
        stopAt,
        coverage: {
            minimumEdgeCoverage,
            accepted,
            requiredEdgeLabels,
            requiredLabelsComplete,
            fullImport,
            basis: "acknowledged-source-records",
            contentVerified: false,
            datasetVerified: false,
            counts,
            labels,
            completedShards: acknowledged,
            remainingShards: jobs.length - acknowledged,
        },
    };
}
export function importCoverage(jobs, acknowledged, minimumEdgeCoverage = 0.95, requiredEdgeLabels = []) {
    return planImportCoverage(jobs, acknowledged, minimumEdgeCoverage, requiredEdgeLabels).coverage;
}
