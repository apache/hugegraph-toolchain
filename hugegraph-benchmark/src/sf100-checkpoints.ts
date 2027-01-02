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

import { lstat } from "node:fs/promises";
import { join, resolve } from "node:path";
import { runNativeSchedule } from "./native-schedule.js";
import { controllerJson } from "./native-task-plan.js";
import { BenchError, hash, readJson } from "./io.js";
import {
    sf100RequestSchema,
    sf100ReceiptSchema,
    validateSf100Request,
    validateSf100Receipt,
    verifyProtocolArtifacts,
} from "./sf100-protocol.js";
import { z } from "zod";

// Go publishes the original v1 bytes with an exclusive link. Replays use the
// same logical digest as old checkpoints, including differently formatted JSON.
async function publish(path: string, value: unknown): Promise<boolean> {
    const created = await controllerJson<boolean>(["__checkpoint-publish", path], value);
    if (!created && hash(await readJson(path, z.json())) !== hash(value))
        throw new BenchError(
            "CHECKPOINT_CONFLICT",
            "Immutable request or receipt differs from the saved checkpoint",
            5,
        );
    return created;
}

async function legacyCheckpoint(root: string, requestFile: string, receiptFile?: string, artifactRoot?: string) {
    const request = validateSf100Request(await readJson(requestFile, sf100RequestSchema));
    const directory = resolve(root, "sf100-checkpoints", request.requestId);
    const requestPath = join(directory, "request.json");
    const receiptPath = join(directory, "receipt.json");
    if (receiptFile) {
        if (!artifactRoot) throw new BenchError("ARTIFACT_ROOT_REQUIRED", "Sealing a receipt requires --artifact-root");
        try {
            if ((await lstat(directory)).isSymbolicLink() || (await lstat(requestPath)).isSymbolicLink())
                throw new BenchError("CHECKPOINT_CONFLICT", "Saved intent must not be a symbolic link", 5);
        } catch (error) {
            if ((error as NodeJS.ErrnoException).code === "ENOENT")
                throw new BenchError("CHECKPOINT_MISSING", "Record the dispatch intent before sealing its receipt", 3);
            throw error;
        }
        // A dispatch intent must exist before accepting the completion record.
        const saved = validateSf100Request(await readJson(requestPath, sf100RequestSchema));
        if (hash(saved) !== hash(request))
            throw new BenchError("CHECKPOINT_CONFLICT", "Request differs from recorded dispatch intent", 5);
        const receipt = validateSf100Receipt(request, await readJson(receiptFile, sf100ReceiptSchema));
        await verifyProtocolArtifacts(artifactRoot, receipt.artifacts);
        const created = await publish(receiptPath, receipt);
        return {
            requestPath,
            receiptPath,
            reused: !created,
            requestDigest: hash(request),
            state: "receipt-sealed",
            componentStatus: receipt.status,
            effect: receipt.effect,
            executed: false,
            liveDatabaseVerified: false,
        };
    }
    if (artifactRoot) throw new BenchError("CLI_USAGE", "--artifact-root is only used when sealing a receipt");
    const created = await publish(requestPath, request);
    return {
        requestPath,
        receiptPath: null,
        reused: !created,
        requestDigest: hash(request),
        state: "dispatch-intent-recorded",
        executed: false,
        liveDatabaseVerified: false,
    };
}

export async function checkpointSf100(root: string, requestFile: string, receiptFile?: string, artifactRoot?: string) {
    const result = await runNativeSchedule<Awaited<ReturnType<typeof legacyCheckpoint>> | null>(
        "__protocol-checkpoint",
        { root, request: requestFile, receipt: receiptFile, artifactRoot },
        async () => {
            throw new Error("Unexpected checkpoint action");
        },
    );
    return result ?? legacyCheckpoint(root, requestFile, receiptFile, artifactRoot);
}
