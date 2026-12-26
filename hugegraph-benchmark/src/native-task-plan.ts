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

import { promisify } from "node:util";
import { execFile } from "node:child_process";
import { BenchError, nativeFileError, type NativeFileFault } from "./io.js";
import { controllerPath } from "./native-controller.js";

export async function nativeTaskPlan<T>(
    action: "__freeze" | "__verify" | "__submit" | "__experiment-submit",
    value: unknown,
    relativeTo = ".",
    key = "",
    parent = "",
    foreground?: { pid: number; start: string },
) {
    type Reply = {
        handled: boolean;
        file?: NativeFileFault;
        data?: T;
        exitCode?: number;
        retryable?: boolean;
        error?: { code: string; message: string };
    };
    // The SDK accepts in-memory task plans larger than the public file reader.
    // Frame their exact serialized size before the controller reserves the task.
    const body = JSON.stringify(
        action === "__experiment-submit"
            ? { plan: value, requestId: key, parentExperimentId: parent }
            : action === "__submit"
              ? { frozen: value, foreground }
              : value,
    );
    const size = Buffer.byteLength(body);
    if (action !== "__submit" && action !== "__experiment-submit" && size > 8 * 1024 * 1024)
        return { handled: false } as Reply;
    const raw = await new Promise<string>((accept, reject) => {
        const proc = execFile(
            controllerPath,
            action === "__experiment-submit"
                ? [action, relativeTo, String(size)]
                : action === "__submit"
                  ? [action, relativeTo, key, String(size)]
                  : [action, relativeTo],
            {
                env: { ...process.env, HGBENCH_NODE: process.execPath, HGBENCH_LAUNCHER_NODE_VERSION: process.version },
                encoding: "utf8",
                maxBuffer: 16 * 1024 * 1024,
            },
            (err, stdout) => (err ? reject(err) : accept(stdout)),
        );
        proc.stdin!.on("error", () => {}); // execFile reports an early process exit.
        proc.stdin!.end(body);
    });
    const result: Reply = JSON.parse(raw);
    if (result.file) throw nativeFileError(result.file);
    if (result.error)
        throw new BenchError(result.error.code, result.error.message, result.exitCode ?? 5, result.retryable ?? false);
    return result;
}

// A live control pipe lets the Go task owner see an abort or parent exit before
// dispatch. Once submitted, return its acknowledgement so the caller can cancel it.
export async function ownedControllerTask<T>(args: string[], input: unknown, signal?: AbortSignal): Promise<T> {
    const reply = await controllerJson<{ data: T }>(
        args,
        input,
        16 * 1024 ** 2,
        signal ?? new AbortController().signal,
        { ...process.env, HGBENCH_NODE: process.execPath, HGBENCH_LAUNCHER_NODE_VERSION: process.version },
    );
    return reply.data;
}

// Pass structured data via stdin so graph parameter pools never use argv space.
export async function controllerJson<T>(
    args: string[],
    input: unknown,
    maxBuffer = 16 * 1024 ** 2,
    lifetime?: AbortSignal | "process-signals" | { processSignals: true; signal?: AbortSignal },
    env?: NodeJS.ProcessEnv,
): Promise<T> {
    const forwarded = lifetime === "process-signals" || (typeof lifetime === "object" && "processSignals" in lifetime);
    const signal = typeof lifetime !== "object" ? undefined : "processSignals" in lifetime ? lifetime.signal : lifetime;
    signal?.throwIfAborted();
    const command = promisify(execFile)(controllerPath, args, { maxBuffer, env });
    command.child.stdin!.on("error", () => {}); // execFile reports early process exits.
    const pipe = command.child.stdin!;
    const forward = (name: string) => {
        if (!pipe.destroyed && !pipe.writableEnded) pipe.end(JSON.stringify(name) + "\n");
    };
    const interrupt = () => forward("SIGINT");
    const terminate = () => forward("SIGTERM");
    if (forwarded) {
        process.on("SIGINT", interrupt);
        process.on("SIGTERM", terminate);
    }
    const close = forwarded ? interrupt : () => pipe.end();
    if (lifetime) {
        // EOF cancels this operation. Wait for it to release its lease before returning.
        pipe.write(JSON.stringify(input) + "\n");
        signal?.addEventListener("abort", close, { once: true });
        if (signal?.aborted) close();
    } else pipe.end(JSON.stringify(input) + "\n");
    try {
        return JSON.parse((await command).stdout);
    } catch (error) {
        const result = error as { stdout?: string; code?: number };
        if (result.stdout && typeof result.code === "number") {
            const { error: info } = JSON.parse(result.stdout);
            if (info) throw new BenchError(info.code, info.message, result.code, info.retryable, info.details);
        }
        throw error;
    } finally {
        signal?.removeEventListener("abort", close);
        if (forwarded) {
            process.removeListener("SIGINT", interrupt);
            process.removeListener("SIGTERM", terminate);
        }
        pipe.destroy();
    }
}

// Capacity and calibration use the installed Python or JS scientific component.
// Go owns its deadline, process group, bounded output, and cleanup.
export function runGroupedHTTPComponent(
    family: "capacity" | "calibration",
    component: string,
    args: string[],
    timeoutMs: number,
    cleanupMs: number,
    signal?: AbortSignal,
    task?: { directory: string; budgets: Record<string, number> },
) {
    if (
        !["linux", "darwin"].includes(process.platform) ||
        args.some((arg) => arg.includes("\0")) ||
        (component.endsWith(".py") && process.env.HGBENCH_PYTHON === "")
    )
        return undefined;
    return controllerJson<{ data: Record<string, unknown> }>(
        ["__http-component"],
        {
            task,
            family,
            component,
            node: process.execPath,
            args,
            timeoutMs,
            cleanupMs,
        },
        32 * 1024 ** 2,
        { processSignals: true, signal },
    ).then((reply) => reply.data);
}
