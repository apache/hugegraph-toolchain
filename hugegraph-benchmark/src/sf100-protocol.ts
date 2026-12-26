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

import { fileURLToPath } from "node:url";
import { text } from "node:stream/consumers";
import { z } from "zod";
import { realpath } from "node:fs/promises";
import { isAbsolute, resolve } from "node:path";
import { nativeFileError, type NativeFileFault, BenchError, hash, readJson, writeComponentResult } from "./io.js";
import { runNativeSchedule } from "./native-schedule.js";
import { controllerJson } from "./native-task-plan.js";
import { sf100SuiteId } from "./sf100.js";

const sha = z.string().regex(/^[a-f0-9]{64}$/);
const id = z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/);
const count = z.string().regex(/^(0|[1-9][0-9]{0,19})$/);
const nonzero = z.string().regex(/^[1-9][0-9]{0,19}$/);
const localPath = z
    .string()
    .regex(/^[^\\:]+$/)
    .min(1);
export const protocolArtifactSchema = z.strictObject({ path: localPath, sha256: sha, bytes: count });
const namedArtifact = protocolArtifactSchema.extend({ name: id });
export const sf100IdentitySchema = z.strictObject({
    planDigest: sha,
    datasetDigest: sha,
    mappingDigest: sha,
    componentDigest: sha,
});
const targetSchema = z.strictObject({ targetDigest: sha, epoch: id });
export const sf100RequestSchema = z.strictObject({
    protocolVersion: z.literal(1),
    kind: z.literal("sf100-request"),
    suite: z.union([z.literal(sf100SuiteId), z.literal("hgbench-graph-query-v0.1")]),
    requestId: id,
    attemptId: id,
    identity: sf100IdentitySchema,
    stage: z.enum(["convert", "load", "validate", "restore", "measure"]),
    target: targetSchema.nullable(),
    shard: z.strictObject({ id, records: count }).nullable(),
    repetition: z.number().int().nonnegative().max(99).nullable(),
    inputs: z.array(namedArtifact).min(1).max(32),
    outputBudgetBytes: nonzero,
});
export type Sf100Request = z.infer<typeof sf100RequestSchema>;
export const sf100ReceiptSchema = z.strictObject({
    protocolVersion: z.literal(1),
    kind: z.literal("sf100-receipt"),
    requestId: id,
    attemptId: id,
    requestDigest: sha,
    status: z.enum(["completed", "failed", "cancelled"]),
    effect: z.enum(["none", "committed", "unknown"]),
    records: count.nullable(),
    artifacts: z.array(namedArtifact).max(32),
    error: z.strictObject({ code: id, message: z.string().min(1).max(4096) }).nullable(),
});
export type Sf100Receipt = z.infer<typeof sf100ReceiptSchema>;
export const sf100ObservationSchema = z.strictObject({
    protocolVersion: z.literal(1),
    kind: z.literal("sf100-load-observation"),
    requestDigest: sha,
    target: targetSchema,
    shardId: id,
    disposition: z.enum(["committed", "absent", "partial", "unknown"]),
    records: count.nullable(),
    scope: z.literal("entire-shard-identities-and-content"),
    writerQuiesced: z.boolean(),
    evidence: z.array(protocolArtifactSchema).min(1).max(16),
});
export type Sf100Observation = z.infer<typeof sf100ObservationSchema>;

function fail(message: string): never {
    throw new BenchError("SF100_PROTOCOL_INVALID", message);
}
function paths(artifacts: { path: string; name?: string }[]) {
    for (const a of artifacts) {
        if (isAbsolute(a.path) || a.path.split("/").some((p) => p === ".." || p === "." || p === "")) {
            fail("Artifact paths must be normalized relative paths without dot segments");
        }
    }
    if (new Set(artifacts.map((a) => a.path)).size !== artifacts.length) fail("Artifact paths must be unique");
    const names = artifacts.filter((a) => a.name !== undefined).map((a) => a.name);
    if (new Set(names).size !== names.length) fail("Artifact names must be unique");
}
export function validateSf100Request(input: unknown): Sf100Request {
    const r = sf100RequestSchema.parse(input);
    if (r.suite === "hgbench-graph-query-v0.1" && r.stage !== "load")
        fail("The graph-query Loader protocol only dispatches load requests");
    paths(r.inputs);
    if ((r.stage === "convert" || r.stage === "load") !== (r.shard !== null))
        fail("Only convert/load requests must name a shard");
    if ((r.stage === "convert") !== (r.target === null))
        fail("Convert has no target; database stages require target identity and epoch");
    if ((r.stage === "measure" || r.stage === "restore") !== (r.repetition !== null))
        fail("Restore/measure require a repetition; other stages must use null");
    const required = {
        convert: ["source"],
        load: ["shard"],
        validate: ["reference", "driver-config"],
        restore: ["restore-config"],
        measure: ["driver-config", "restoration"],
    };
    for (const name of required[r.stage]) if (!r.inputs.some((a) => a.name === name)) fail(`Missing input: ${name}`);
    return r;
}
export function validateSf100Receipt(request: Sf100Request, input: unknown): Sf100Receipt {
    const r = validateSf100Request(request);
    const receipt = sf100ReceiptSchema.parse(input);
    paths(receipt.artifacts);
    if (receipt.requestDigest !== hash(r) || receipt.requestId !== r.requestId || receipt.attemptId !== r.attemptId)
        fail("Receipt belongs to another immutable request/attempt");
    if ((receipt.status === "completed") !== (receipt.error === null))
        fail("Completed receipts must have no error; failed/cancelled receipts require an error");
    if (receipt.status === "completed") {
        if (receipt.effect !== "committed") fail("Completed operation must declare its outputs/effects committed");
        const required = {
            convert: "shard",
            load: "commit-proof",
            validate: "validation",
            restore: "restoration",
            measure: "measurements",
        };
        if (!receipt.artifacts.some((a) => a.name === required[r.stage]))
            fail(`Completed receipt requires ${required[r.stage]}`);
        if (r.shard && receipt.records !== r.shard.records)
            fail("Completed shard record count differs from the request");
    }
    if (receipt.effect === "none" && receipt.records !== null && receipt.records !== "0")
        fail("No-effect receipt cannot declare applied records");
    const total = receipt.artifacts.reduce((n, a) => n + BigInt(a.bytes), 0n);
    if (total > BigInt(r.outputBudgetBytes)) fail("Receipt artifacts exceed the output byte budget");
    return receipt;
}
export async function verifyProtocolArtifacts(root: string, artifacts: z.infer<typeof protocolArtifactSchema>[]) {
    paths(artifacts);
    const fault = await runNativeSchedule<NativeFileFault | null>(
        "__protocol-artifacts",
        { root: await realpath(root), artifacts },
        async () => {
            throw new Error("Unexpected artifact verification action");
        },
    );
    if (!fault) return;
    if (!fault.code) fail(fault.message);
    throw nativeFileError(fault);
}
export function validateLoadObservation(request: Sf100Request, input: unknown): Sf100Observation {
    const r = validateSf100Request(request);
    if (r.stage !== "load") fail("Reconciliation observations apply only to load requests");
    const o = sf100ObservationSchema.parse(input);
    paths(o.evidence);
    if (o.disposition !== "unknown" && !o.writerQuiesced)
        fail("A decisive observation requires quiesced writers throughout the scan");
    if (o.requestDigest !== hash(r) || hash(o.target) !== hash(r.target) || o.shardId !== r.shard!.id)
        fail("Observation belongs to another request, target epoch or shard");
    if (o.disposition === "committed" && o.records !== r.shard!.records)
        fail("Committed observation requires the complete shard count");
    if (o.disposition === "absent" && o.records !== "0") fail("Absent observation must prove zero records");
    if (o.disposition === "partial" && (o.records === null || BigInt(o.records) > BigInt(r.shard!.records)))
        fail("Invalid partial-shard count");
    return o;
}

async function inspectLegacyExchange(requestFile: string, receiptFile?: string, artifactRoot?: string) {
    const request = validateSf100Request(await readJson(requestFile, sf100RequestSchema));
    const receipt = receiptFile ? validateSf100Receipt(request, await readJson(receiptFile, sf100ReceiptSchema)) : null;
    if (artifactRoot) {
        if (!receipt) fail("Artifact verification requires a receipt");
        await verifyProtocolArtifacts(artifactRoot, receipt.artifacts);
    }
    return {
        requestDigest: hash(request),
        stage: request.stage,
        requestValid: true,
        receiptValid: receipt ? true : null,
        receiptStatus: receipt?.status ?? null,
        artifactBytesVerified: Boolean(artifactRoot),
        executed: false,
        liveDatabaseVerified: false,
        benchmarkValid: false,
        scope: artifactRoot ? "request-receipt-and-local-artifact-integrity" : "request-and-receipt-metadata-only",
    };
}

async function readProtocolFiles<T>(
    mode: "exchange" | "recover",
    request: string,
    receipt?: string,
    artifactRoot?: string,
    observation?: string,
) {
    return runNativeSchedule<T | null>(
        "__protocol-read",
        { mode, request, receipt, artifactRoot, observation },
        async () => {
            throw new Error("Unexpected protocol reader action");
        },
    );
}

export async function inspectSf100Exchange(...args: Parameters<typeof inspectLegacyExchange>) {
    return (
        (await readProtocolFiles<Awaited<ReturnType<typeof inspectLegacyExchange>>>("exchange", ...args)) ??
        inspectLegacyExchange(...args)
    );
}

async function prepareRecovery(
    requestFile: string,
    receiptFile?: string,
    artifactRoot?: string,
    observationFile?: string,
) {
    const request = validateSf100Request(await readJson(requestFile, sf100RequestSchema));
    const receipt = receiptFile ? validateSf100Receipt(request, await readJson(receiptFile, sf100ReceiptSchema)) : null;
    const completed = receipt?.status === "completed";
    let disposition: Sf100Observation["disposition"] | null = null;
    let verifiedOutput = false;
    if (observationFile && request.stage !== "load") fail("Only load recovery accepts a reconciliation observation");
    if (request.stage === "load") {
        let observation: Sf100Observation | null = null;
        if (observationFile)
            observation = validateLoadObservation(request, await readJson(observationFile, sf100ObservationSchema));
        else if (receipt && completed && artifactRoot) {
            await verifyProtocolArtifacts(artifactRoot, receipt.artifacts);
            const proof = receipt.artifacts.find((a) => a.name === "commit-proof")!;
            observation = validateLoadObservation(
                request,
                await readJson(resolve(artifactRoot, proof.path), sf100ObservationSchema),
            );
            if (observation.disposition !== "committed") fail("Commit receipt contains a non-committed proof");
        }
        if (observation && artifactRoot) {
            await verifyProtocolArtifacts(artifactRoot, observation.evidence);
            disposition = observation.disposition;
        }
    } else if (request.stage === "convert" && receipt && completed && artifactRoot) {
        await verifyProtocolArtifacts(artifactRoot, receipt.artifacts);
        verifiedOutput = true;
    }
    return { requestDigest: hash(request), stage: request.stage, completed, disposition, verifiedOutput };
}

export async function assessSf100Recovery(...args: Parameters<typeof prepareRecovery>) {
    type Recovery = {
        requestDigest: string;
        action: string;
        reason: string;
        executed: boolean;
        liveDatabaseVerified: boolean;
        evidenceTrust: string;
    };
    return (
        (await readProtocolFiles<Recovery>("recover", ...args)) ??
        controllerJson<Recovery>(["__sf100-recover"], await prepareRecovery(...args))
    );
}

if (process.argv[2] === "--recovery-input" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await writeComponentResult(async () => {
        const { request, receipt, artifactRoot, observation } = JSON.parse(await text(process.stdin));
        return prepareRecovery(request, receipt, artifactRoot, observation);
    });
}
