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
import { promisify, isDeepStrictEqual } from "node:util";
import { join, resolve, dirname } from "node:path";
import { writeFile } from "node:fs/promises";
import { BenchError, nativeFileError, readJson } from "./io.js";
import { packageRoot } from "./plans.js";
import { controllerPath } from "./native-controller.js";
import { httpProfileSchema, httpSuiteSettingsSchema } from "./http-contracts.js";
import type { HttpProfile } from "./http-contracts.js";

export const httpSuiteDirectory = join(packageRoot, "benchmarks/http-serving-v0.1");
export type HttpSuite = {
    suiteId: "hgbench-http-serving-v0.1";
    version: "0.1.0-draft.1" | "0.1.0-draft.2";
    bundleSha256: string;
    files: string[];
    cases: HttpProfile["cases"];
    questions: Array<{ id: string; shape: string; answer: { resultDataCanonicalBytes: number } }>;
    release: unknown;
};
// A declined input has had no file or target effects. Preserve the exact
// source SDK diagnostic for alternate URL spellings and schema errors.
export async function nativeHttpConfig<T>(action: string, ...args: string[]): Promise<T | undefined> {
    // A NUL is a parser/FS diagnostic in the original library. Such paths
    // cannot be carried in OS argv.
    if (args.some((arg) => typeof arg !== "string" || arg.includes("\0"))) return undefined;
    let stdout: string;
    try {
        ({ stdout } = await promisify(execFile)(controllerPath, ["__http-config", action, ...args], {
            maxBuffer: 16 * 1024 * 1024,
        }));
    } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
        throw error;
    }
    const reply = JSON.parse(stdout);
    if (!reply.handled) return undefined;
    if (reply.file) throw nativeFileError(reply.file);
    if (reply.error) {
        const { code, message, exitCode, details } = reply.error;
        if (action === "engine" && code === "INTERNAL_ERROR") throw new Error(message.replace(/^Error: /, ""));
        throw new BenchError(code, message, exitCode, false, details);
    }
    return reply.data as T;
}
export function httpSuitePath(version?: HttpSuite["version"]) {
    return version === "0.1.0-draft.1" ? httpSuiteDirectory + "-draft.1" : httpSuiteDirectory;
}
export async function inspectHttpSuite(version?: HttpSuite["version"]): Promise<HttpSuite> {
    if (version !== "0.1.0-draft.1")
        try {
            const { stdout } = await promisify(execFile)(controllerPath, ["__http-suite"], {
                timeout: 30000,
                maxBuffer: 2097152,
            });
            const native = JSON.parse(stdout);
            if (native.diagnostic)
                throw new BenchError(
                    "HTTP_SUITE_INVALID",
                    "HTTP suite integrity/answer verification failed",
                    2,
                    false,
                    {
                        diagnostic: native.diagnostic,
                    },
                );
            if (native.handled) return native.data;
        } catch (error) {
            if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
        }
    try {
        const { stdout } = await promisify(execFile)(
            process.execPath,
            [join(httpSuitePath(version), "reference.mjs"), "materialize"],
            { timeout: 30000, maxBuffer: 2097152 },
        );
        const result = JSON.parse(stdout);
        if (!result.ok || result.command !== "materialize") throw new Error("Invalid suite component response");
        return result.data;
    } catch (error) {
        const e = error as { stderr?: string; message?: string };
        throw new BenchError("HTTP_SUITE_INVALID", "HTTP suite integrity/answer verification failed", 2, false, {
            diagnostic: e.stderr?.slice(0, 2048) ?? e.message,
        });
    }
}
function boundCase(suite: HttpSuite, id: string, traversalSource?: string) {
    const item = suite.cases.find((c) => c.id === id);
    if (!item || !traversalSource) return item;
    return { ...item, body: { ...(item.body as object), aliases: { g: traversalSource } } };
}
export async function verifyHttpSuiteProfile(profile: HttpProfile): Promise<HttpSuite | null> {
    if (!profile.benchmark) return null;
    const suite = await inspectHttpSuite(profile.benchmark.version),
        binding = profile.benchmark;
    const selected = binding.caseIds.map((id) => boundCase(suite, id, binding.traversalSource));
    const full = suite.cases.every((c) => binding.caseIds.includes(c.id));
    if (
        binding.suiteId !== suite.suiteId ||
        binding.version !== suite.version ||
        binding.bundleSha256 !== suite.bundleSha256 ||
        new Set(binding.caseIds).size !== binding.caseIds.length ||
        selected.some((c) => !c) ||
        !isDeepStrictEqual(selected, profile.cases) ||
        binding.coverage !== (full ? "full" : "subset")
    )
        throw new BenchError(
            "HTTP_SUITE_PROFILE_MISMATCH",
            "Suite identity, coverage, request or exact answer changed",
        );
    if (new URL(profile.endpoint).pathname !== "/gremlin")
        throw new BenchError("HTTP_SUITE_ENDPOINT", "HTTP Serving v0.1 requires the /gremlin endpoint");
    const largest = Math.max(
        ...suite.questions.filter((q) => binding.caseIds.includes(q.id)).map((q) => q.answer.resultDataCanonicalBytes),
    );
    if (profile.maxResponseBytes < largest + 4096)
        throw new BenchError(
            "HTTP_SUITE_RESPONSE_BUDGET",
            "Response cap must cover result data plus 4096 envelope bytes",
        );
    return suite;
}
export async function generateHttpProfile(settingsFile: string, outputFile: string, dryRun: boolean) {
    const native = await nativeHttpConfig<{
        profile: HttpProfile;
        file: string;
        written: boolean;
        executed: boolean;
        performanceAccepted: boolean;
    }>(dryRun ? "generate-dry" : "generate", settingsFile, outputFile);
    if (native) return native;
    const settings = await readJson(settingsFile, httpSuiteSettingsSchema),
        suite = await inspectHttpSuite();
    if (new Set(settings.caseIds).size !== settings.caseIds.length)
        throw new BenchError("HTTP_DUPLICATE_ID", "Case IDs must be unique");
    const cases = settings.caseIds.map((id) => {
        const item = boundCase(suite, id, settings.traversalSource);
        if (!item) throw new BenchError("HTTP_SUITE_CASE_UNKNOWN", `Unknown HTTP case: ${id}`);
        return item;
    });
    const { caseIds, purpose, traversalSource, ...base } = settings;
    const profile = httpProfileSchema.parse({
        ...base,
        kind: "http-benchmark-profile",
        serviceChecks: true,
        cases,
        target: {
            ...base.target,
            evidenceFiles: base.target.evidenceFiles.map((p) => resolve(dirname(resolve(settingsFile)), p)),
        },
        benchmark: {
            suiteId: suite.suiteId,
            version: suite.version,
            bundleSha256: suite.bundleSha256,
            caseIds,
            coverage: suite.cases.every((c) => caseIds.includes(c.id)) ? "full" : "subset",
            purpose,
            ...(traversalSource && { traversalSource }),
        },
    });
    // Shared validation of actual execution bounds; import lazily to avoid a module initialization cycle.
    const { validateHttpProfile } = await import("./http.js");
    validateHttpProfile(profile);
    await verifyHttpSuiteProfile(profile);
    if (!dryRun) {
        try {
            await writeFile(resolve(outputFile), JSON.stringify(profile, null, 2) + "\n", { flag: "wx", mode: 0o600 });
        } catch (error) {
            if ((error as NodeJS.ErrnoException).code === "EEXIST")
                throw new BenchError("HTTP_PROFILE_EXISTS", "Output profile exists; choose a new path", 4);
            throw error;
        }
    }
    return { profile, file: resolve(outputFile), written: !dryRun, executed: false, performanceAccepted: false };
}
