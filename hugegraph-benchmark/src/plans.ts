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

import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { controllerPath } from "./native-controller.js";
import { runNativeWorkflow, workflowFacts } from "./native-schedule.js";
import { controllerJson } from "./native-task-plan.js";
import { access, readFile, realpath } from "node:fs/promises";
import { constants } from "node:fs";
import { delimiter, dirname, isAbsolute, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { componentSchema, manifestSchema, planSchema, resolvedSchema, TOOL_VERSION } from "./contracts.js";
import type { Component, Resolved } from "./contracts.js";
import {
    BenchError,
    errorInfo,
    canonicalJson,
    fileHash,
    hash,
    readJson,
    readJsonWithDigest,
    nativeFileError,
    type NativeFileFault,
    writeComponentResult,
} from "./io.js";

export const packageRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
export const builtins: Record<string, string> = {
    "builtin:fixture": join(packageRoot, "components", "fixture", "component.json"),
    "builtin:descriptive": join(packageRoot, "components", "descriptive", "component.json"),
};

export async function executable(value: string, base: string): Promise<string> {
    if (value === "$NODE") return realpath(process.execPath);
    const candidates =
        isAbsolute(value) || value.includes("/")
            ? [resolve(base, value)]
            : (process.env.PATH ?? "")
                  .split(delimiter)
                  .filter(Boolean)
                  .map((dir) => join(dir, value));
    for (const candidate of candidates) {
        try {
            await access(candidate, constants.X_OK);
            return await realpath(candidate);
        } catch {
            /* Try the next PATH entry. */
        }
    }
    throw new BenchError("COMPONENT_UNAVAILABLE", `Executable not found: ${value}`, 3);
}

export async function resolveComponent(ref: string, base: string): Promise<Component> {
    const selected = builtins[ref] ?? resolve(base, ref);
    if (
        ["linux", "darwin"].includes(process.platform) &&
        typeof selected === "string" &&
        isAbsolute(selected) &&
        !selected.includes("\0") &&
        Buffer.from(selected).toString("utf8") === selected
    ) {
        const { data } = await controllerJson<{
            data: { component: Component } | { file: NativeFileFault } | { compatibility: true };
        }>(["__resolve-fixture-component"], { path: selected }, 64 * 1024 ** 2, new AbortController().signal, {
            ...process.env,
            HGBENCH_NODE: process.execPath,
        });
        if ("component" in data) return data.component;
        if ("file" in data) throw nativeFileError(data.file);
    }
    return resolveComponentWithSDK(selected);
}

async function resolveComponentWithSDK(selected: string): Promise<Component> {
    const manifestPath = await realpath(selected);
    const { value: manifest, digest } = await readJsonWithDigest(manifestPath, manifestSchema, 8 * 1024 ** 2);
    const dir = dirname(manifestPath);
    const program = await executable(manifest.command[0]!, dir);
    const tracked = await Promise.all(manifest.trackedFiles.map((path) => realpath(resolve(dir, path))));
    const command = [
        program,
        ...manifest.command.slice(1).map((arg) => (arg.startsWith("./") ? resolve(dir, arg) : arg)),
    ];
    const paths = [...new Set([manifestPath, program, ...tracked])].sort();
    const files = await Promise.all(
        paths.map(async (path) => ({ path, sha256: path === manifestPath ? digest : await fileHash(path) })),
    );
    return componentSchema.parse({ manifest, manifestPath, command, files });
}

export async function freezePlan(path: string): Promise<Resolved> {
    const plan = await readJson(path, planSchema);
    const base = dirname(resolve(path));
    const result = await runNativeWorkflow<Resolved>(
        "__freeze-fixture-plan",
        { plan, version: TOOL_VERSION },
        workflowFacts((step) => fixtureFact(step, base), "INTERNAL_ERROR"),
    );
    // Retain JS-only numeric details (such as -0) in the in-memory SDK result.
    return { ...result, plan };
}

export async function verifyPlan(plan: Resolved): Promise<void> {
    const { digest, ...content } = plan;
    // v1 orders JS keys with localeCompare. Keep that encoding at the SDK
    // boundary; Go verifies the digest and reads files from those same bytes.
    const canonical = canonicalJson(content);
    const { data } = await controllerJson<{ data: { verified?: boolean; compatibility?: boolean } }>(
        ["__verify-fixture-plan"],
        { canonical, digest: typeof digest === "string" ? digest : null },
        Math.max(65536, Buffer.byteLength(canonical) + 4096),
        new AbortController().signal,
    );
    if (data.verified) return;
    if (!data.compatibility) throw new Error("Invalid fixture verification response");
    // JS callers can also pass non-JSON filesystem arguments (e.g. Buffer).
    for (const component of [plan.executor, plan.analyzer]) {
        for (const file of component.files) {
            let current: string;
            try {
                current = await fileHash(file.path);
            } catch {
                throw new BenchError("COMPONENT_UNAVAILABLE", `Tracked file is unavailable: ${file.path}`, 3);
            }
            if (current !== file.sha256) {
                throw new BenchError("COMPONENT_CHANGED", `Tracked file changed: ${file.path}; compile a new plan`, 5);
            }
        }
    }
}

export async function loadPlan(path: string): Promise<Resolved> {
    const plan = await readJson(path, resolvedSchema);
    await verifyPlan(plan);
    return plan;
}

export async function controllerIdentity(): Promise<{ path: string; sha256: string }[]> {
    const { stdout } = await promisify(execFile)(controllerPath, ["__controller-identity"], { maxBuffer: 1024 * 1024 });
    return JSON.parse(stdout);
}

// Read-only adapter for old fixture plans requiring the v1 JS collation or UTF-16 encoding.
if (
    process.argv[1] &&
    resolve(process.argv[1]) === fileURLToPath(import.meta.url) &&
    ["--check-v1-fixture", "--check-sdk-fixture"].includes(process.argv[2] ?? "")
) {
    const limit = process.argv[3] === undefined ? 8 * 1024 * 1024 : Number(process.argv[3]);
    if (!Number.isSafeInteger(limit) || limit < 1) throw new Error("Invalid fixture plan size");
    let bytes = 0;
    const chunks: Buffer[] = [];
    for await (const chunk of process.stdin) {
        bytes += chunk.length;
        if (bytes > limit) throw new Error("Fixture plan exceeds input budget");
        chunks.push(chunk);
    }
    if (process.argv[3] !== undefined && bytes !== limit) throw new Error("Incomplete fixture plan");
    const raw = JSON.parse(Buffer.concat(chunks).toString("utf8"));
    const sdk = process.argv[2] === "--check-sdk-fixture";
    const parsed = resolvedSchema.safeParse(raw);
    if (parsed.success) {
        // Only the JS key ordering is needed here. Go verifies tracked files before reservation.
        const plan = sdk ? raw : parsed.data;
        const { digest, ...content } = plan;
        process.stdout.write(JSON.stringify(hash(content) === digest ? { plan } : { code: "PLAN_DIGEST_MISMATCH" }));
    } else if (sdk) {
        // Direct SDK callers can supply JS shapes that the public plan-file schema rejects.
        try {
            await verifyPlan(raw);
            process.stdout.write(JSON.stringify({ plan: raw }));
        } catch (e) {
            const error = errorInfo(e);
            process.stdout.write(
                JSON.stringify({ error: { code: error.code, message: error.message, exitCode: error.exitCode } }),
            );
        }
    } else process.stdout.write("{}");
}

// Only exceptional JS path/manifest representations reach this adapter. The
// caller has not dispatched a probe, and this action invokes it exactly once.
if (process.argv[2] === "--describe-v1-component" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await writeComponentResult(async () => {
        const ref = process.argv[3]!;
        const component = await resolveComponentWithSDK(builtins[ref] ?? resolve(ref));
        const { describe } = await import("./components.js");
        return { component, capabilities: await describe(component) };
    });
}

type FixtureFact =
    | { action: "read-plan"; value: string }
    | { action: "component"; value: string }
    | { action: "path"; value: string }
    | { action: "cli-path"; value: { ref: string; base: string } }
    | { action: "file-error"; value: NativeFileFault }
    | { action: "digest"; value: unknown };

async function fixtureFact(step: FixtureFact, base?: string) {
    switch (step.action) {
        case "read-plan":
            return readJson(step.value, planSchema);
        case "cli-path":
        case "path": {
            const ref: string = step.action === "path" ? step.value : step.value.ref;
            const selected = builtins[ref] ?? resolve(step.action === "path" ? base! : step.value.base, ref);
            // Relative aliases and non-string JS properties retain realpath's own errors.
            return typeof selected === "string" && isAbsolute(selected) ? selected : realpath(selected);
        }
        case "component":
            return resolveComponentWithSDK(step.value);
        case "file-error":
            throw nativeFileError(step.value);
        case "digest":
            return hash(step.value);
        default:
            throw new Error("Invalid fixture plan fact");
    }
}

if (process.argv[2] === "--fixture-fact" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await writeComponentResult(async () => {
        const chunks: Buffer[] = [];
        for await (const chunk of process.stdin) chunks.push(chunk);
        return { value: await fixtureFact(JSON.parse(Buffer.concat(chunks).toString("utf8"))) };
    });
}
