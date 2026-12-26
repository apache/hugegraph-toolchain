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

// Process acknowledgement permits deferring content verification, never dataset acceptance or replay.
import { controllerJson } from "../dist/native-task-plan.js";
import { lstat, readFile } from "node:fs/promises";
import { join } from "node:path";
import { createHash } from "node:crypto";
import { hash, nativeFileError } from "../dist/io.js";
import { validateSf100Request, validateSf100Receipt } from "../dist/sf100-protocol.js";

export async function acknowledgeLoad(job, attempt) {
    if (Array.isArray(job?.mapping?.vertices) && Array.isArray(job?.mapping?.edges)) {
        const n = job.mapping.vertices.length,
            m = job.mapping.edges.length;
        const category = n === 1 && m === 0 ? "vertex" : n === 0 && m === 1 ? "edge" : "";
        try {
            const ack = await controllerJson(["__loader-ack", attempt], {
                request: job.request,
                category,
                maxLogBytes: job.config?.maxLogBytes,
            });
            if (ack.issue) throw Error(ack.issue);
            if (ack.file) throw nativeFileError(ack.file);
            return ack;
        } catch (error) {
            if (error.code !== 78) throw error;
        }
    }
    // Preserve v1 parser diagnostics and the Windows change-time check supplied by Node.
    const frozen = validateSf100Request(job.request);
    if (frozen.stage !== "load") throw Error("A Loader request is required");
    if (
        !Number.isSafeInteger(job.config?.maxLogBytes) ||
        job.config.maxLogBytes < 1 ||
        job.config.maxLogBytes > 64 * 1024 ** 2
    )
        throw Error("Invalid Loader log budget");
    const evidence = [];
    async function metadata(name, limit) {
        const info = await lstat(join(attempt, name));
        if (!info.isFile() || info.size > limit) throw Error("Unbounded Loader evidence");
        return info;
    }
    async function unchanged(name, before) {
        const after = await lstat(join(attempt, name));
        if (
            before.ino !== after.ino ||
            before.size !== after.size ||
            before.mtimeMs !== after.mtimeMs ||
            before.ctimeMs !== after.ctimeMs
        )
            throw Error("Loader evidence changed");
    }
    async function json(name) {
        const before = await metadata(name, 65536);
        const raw = await readFile(join(attempt, name));
        await unchanged(name, before);
        if (raw.length !== before.size) throw Error("Loader evidence changed");
        const fact = { path: name, bytes: String(raw.length), sha256: createHash("sha256").update(raw).digest("hex") };
        evidence.push(fact);
        return JSON.parse(raw);
    }
    const process = await json("process-result.json");
    const request = await json("request.json");
    const receipt = validateSf100Receipt(job.request, await json("receipt.json"));
    if (
        process.executed !== true ||
        process.processExitCode !== 0 ||
        process.loadVerified !== false ||
        process.reason !== "RECONCILIATION_REQUIRED" ||
        process.nextAction !== "reconcile" ||
        hash(request) !== hash(job.request) ||
        receipt.effect !== "unknown" ||
        receipt.error?.code !== "RECONCILIATION_REQUIRED"
    )
        throw Error("Loader acknowledgement or request differs");
    if (
        receipt.artifacts.length !== 2 ||
        new Set(receipt.artifacts.map((x) => x.path)).size !== 2 ||
        receipt.artifacts.some((x) => !["stdout.log", "stderr.log"].includes(x.path))
    )
        throw Error("Unexpected Loader logs");
    const before = await Promise.all(receipt.artifacts.map((a) => metadata(a.path, 64 * 1024 ** 2)));
    const vertex = job.mapping.vertices.length === 1 && job.mapping.edges.length === 0;
    const edge = job.mapping.vertices.length === 0 && job.mapping.edges.length === 1;
    const ack = await controllerJson(["__loader-ack"], {
        directory: attempt,
        category: vertex ? "vertex" : edge ? "edge" : "",
        records: frozen.shard.records,
        requestDigest: hash(job.request),
        target: job.request.target,
        shardId: frozen.shard.id,
        maxLogBytes: job.config.maxLogBytes,
        evidence,
        artifacts: receipt.artifacts,
    });
    if (ack.issue) throw Error(ack.issue);
    await Promise.all(receipt.artifacts.map((a, i) => unchanged(a.path, before[i])));
    return ack;
}
