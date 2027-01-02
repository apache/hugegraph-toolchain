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
import { resolve } from "node:path";
import { nativeFileError, type NativeFileFault, writeComponentResult } from "./io.js";

export type WorkflowBinding = { directory: string; budgets: Record<string, number> };
type Receipt = { data?: Record<string, unknown>; pending?: "plan" | "freeze" | "file-error"; file?: NativeFileFault };

// A compatibility read can only finish the attempt that already exists.
export function workflowTaskReader<T, B extends { directory: string } = WorkflowBinding>(
    finish: (data: Record<string, unknown>, binding: B) => Promise<T>,
    freeze: (data: Record<string, unknown>, dir: string) => Promise<T>,
) {
    return async (receipt: Receipt, binding: B): Promise<T> => {
        switch (receipt.pending) {
            case "plan":
                return finish(receipt.data!, binding);
            case "freeze":
                return freeze(receipt.data!, binding.directory);
            case "file-error":
                throw nativeFileError(receipt.file!);
            case undefined:
                if (receipt.data && typeof receipt.data === "object") return receipt.data as T;
        }
        throw new Error("Invalid prepared workflow task receipt");
    };
}
export async function serveWorkflowTask<T, B extends { directory: string } = WorkflowBinding>(
    url: string,
    reader: (receipt: Receipt, binding: B) => Promise<T>,
) {
    if (process.argv[2] !== "--finish-workflow-task" || resolve(process.argv[1]!) !== fileURLToPath(url)) return;
    await writeComponentResult(async () => {
        const chunks: Buffer[] = [];
        for await (const chunk of process.stdin) chunks.push(chunk);
        const { reply, binding } = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        return reader(reply, binding);
    });
}
