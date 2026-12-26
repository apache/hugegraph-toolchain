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

import { writeComponentResult } from "./io.js";

async function input() {
    const chunks: Buffer[] = [];
    for await (const chunk of process.stdin) chunks.push(chunk);
    return Buffer.concat(chunks).toString("utf8");
}
function document(encoded: string) {
    return JSON.parse(Buffer.from(encoded, "base64").toString("utf8"));
}
// The scientific verifier keeps its original private identities: only proofs
// and process observations independently read by that verifier can be paired.
if (process.argv[2] === "--read") {
    await writeComponentResult(async () => {
        const req = JSON.parse(await input());
        const reader = await import(new URL("../components/http/go-clock-evidence.mjs", import.meta.url).href);
        if (req.proofBytes !== undefined) {
            const proof = document(req.proofBytes);
            if (proof.sourceSha256 !== req.source || req.producer !== proof.sourceSha256)
                throw new Error("HTTP_GO_CLOCK: producer implementation differs");
            const { valueDigest } = await import(new URL("../components/http/common.mjs", import.meta.url).href);
            return {
                schemaVersion: 1,
                kind: "http-go-host-clock-verification",
                ...reader.validateGoHostClockProof(proof),
                hostSnapshotSourceSha256: proof.sourceSha256,
                hostPythonExecutableSha256: proof.host.executableSha256,
                rawLockSha256: req.lockSha256,
                proofDigest: valueDigest(proof),
            };
        }
        if (req.runBytes !== undefined) {
            const run = document(req.runBytes),
                request = document(req.requestBytes);
            if (request.schemaVersion !== 2 || request.id !== run.id)
                throw new Error("HTTP_GO_CLOCK: measurement request differs");
            const proof = await reader.readGoHostClockProof(
                req.association.clockProof,
                request.profile?.executor?.binary,
            );
            const observations = await reader.readGoProcessObservations(req.directory, req.association.markerDirectory);
            return reader.validateGoMeasurementAssociation(observations, run, request.profile, proof);
        }
        if (req.association) return reader.readGoMeasurementAssociation(req.directory, req.association);
        return reader.readGoHostClockProof(req.directory);
    });
}
if (process.argv[2] === "--parse") await writeComponentResult(async () => JSON.parse(await input()));

if (process.argv[2] === "--inspect-binary") {
    await writeComponentResult(async () => (await import("./http-go.js")).inspectHttpGoBinary(process.argv[3]!));
}
