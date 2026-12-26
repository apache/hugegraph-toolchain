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
import { join } from "node:path";

export const phaseWindowReplySchema = z.strictObject({
    kind: z.literal("http-phase-window-diagnostics"),
    rawManifestSha256: z.string().regex(/^[a-f0-9]{64}$/),
    runs: z.number().int().min(1).max(5120),
    performanceAccepted: z.literal(false),
    warmupStable: z.null(),
});
export const driverCostReplySchema = z.strictObject({
    kind: z.literal("http-driver-self-cost"),
    rawManifestSha256: z.string().regex(/^[a-f0-9]{64}$/),
    runs: z.number().int().min(1).max(5120),
    performanceAccepted: z.literal(false),
    overheadAccepted: z.literal(false),
});
export const completionWindowReplySchema = z.strictObject({
    kind: z.literal("http-completion-window-diagnostics"),
    rawManifestSha256: z.string().regex(/^[a-f0-9]{64}$/),
    runs: z.number().int().min(1).max(5120),
    warmupStable: z.null(),
    engineeringAccepted: z.literal(false),
    performanceAccepted: z.literal(false),
});

export function diagnosticGateSchemas(directory: string) {
    return {
        acceptance: z
            .object({
                kind: z.literal("http-engineering-acceptance-report"),
                directory: z.literal(directory),
                reportJson: z.literal(join(directory, "report.json")),
                reportHtml: z.literal(join(directory, "report.html")),
                reportLock: z.literal(join(directory, "report.lock.json")),
                calibrationIndex: z.literal(join(directory, "calibration-evidence-index.json")),
                engineeringAccepted: z.boolean(),
                performanceAccepted: z.literal(false),
                qualificationAccepted: z.literal(false),
            })
            .passthrough(),
        "known-regression": z
            .object({
                kind: z.literal("http-known-regression-evidence"),
                directory: z.literal(directory),
                reportJson: z.literal(join(directory, "report.json")),
                reportLock: z.literal(join(directory, "report.lock.json")),
                gateId: z.literal("known-regression-detection"),
                status: z.enum(["passed", "failed", "unknown"]),
                inferenceAccepted: z.literal(false),
                performanceAccepted: z.literal(false),
            })
            .passthrough(),
        "driver-headroom": z
            .object({
                kind: z.literal("http-driver-headroom-evidence"),
                directory: z.literal(directory),
                reportJson: z.literal(join(directory, "report.json")),
                reportLock: z.literal(join(directory, "report.lock.json")),
                status: z.enum(["passed", "failed", "unknown"]),
                limitedScopeEngineeringAccepted: z.boolean(),
                inferenceAccepted: z.literal(false),
                performanceAccepted: z.literal(false),
            })
            .passthrough(),
        "observer-cost": z
            .object({
                kind: z.literal("http-observer-cost-evidence"),
                directory: z.literal(directory),
                reportJson: z.literal(join(directory, "report.json")),
                reportLock: z.literal(join(directory, "report.lock.json")),
                status: z.enum(["passed", "failed", "unknown"]),
                scopedCostMeasured: z.boolean(),
                evidenceVerified: z.boolean(),
                inferenceAccepted: z.literal(false),
                performanceAccepted: z.literal(false),
            })
            .passthrough(),
    };
}
