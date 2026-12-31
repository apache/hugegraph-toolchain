/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import { z } from "zod";

const sourceSchema = z.strictObject({
    path: z.string().min(1).max(4096),
    bytes: z
        .number()
        .int()
        .nonnegative()
        .max(8 * 1024 ** 2),
    sha256: z.string().regex(/^[a-f0-9]{64}$/),
});
const snapshotsSchema = z.strictObject({
    build: sourceSchema,
    settings: sourceSchema,
    environment: sourceSchema,
    runtime: sourceSchema,
});
export const bindingSchema = z.strictObject({
    schemaVersion: z.literal(1),
    kind: z.literal("http-capacity-binding"),
    projectId: z.string(),
    projectSha256: z.string().regex(/^[a-f0-9]{64}$/),
    policySha256: z.string().regex(/^[a-f0-9]{64}$/),
    sourceSnapshots: snapshotsSchema,
    planningToolSourceRoot: z.string().min(1),
    planningDirectory: z.string().min(1),
    suite: z.strictObject({
        suiteId: z.literal("hgbench-http-serving-v0.1"),
        version: z.enum(["0.1.0-draft.1", "0.1.0-draft.2"]),
        bundleSha256: z.string().regex(/^[a-f0-9]{64}$/),
        caseIds: z.array(z.string()).length(11),
    }),
});

export const lockSchema = z.strictObject({
    schemaVersion: z.literal(1),
    kind: z.literal("http-capacity-plan-lock"),
    contentDigest: z.string().regex(/^[a-f0-9]{64}$/),
    files: z.array(sourceSchema).max(20000),
});
