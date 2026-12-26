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

export type PeerException = {
    name: string;
    message: string;
    code?: string;
    errno?: number;
    syscall?: string;
    path?: string;
    dest?: string;
    issues?: z.core.$ZodIssue[];
};
export function peerException(error: unknown) {
    const e = error as NodeJS.ErrnoException & { dest?: string };
    return {
        $jsError: {
            name: e.name,
            message: e.message,
            text: String(error),
            code: e.code,
            errno: e.errno,
            syscall: e.syscall,
            path: e.path,
            dest: e.dest,
            ...(error instanceof z.ZodError ? { issues: error.issues } : {}),
        },
    };
}

export function throwPeerException(info: PeerException): never {
    const { name, message, issues, ...fields } = info;
    if (issues) throw new z.ZodError(issues);
    const error =
        name === "SyntaxError"
            ? new SyntaxError(message)
            : name === "TypeError"
              ? new TypeError(message)
              : new Error(message);
    if (error.name !== name) Object.defineProperty(error, "name", { value: name, configurable: true });
    throw Object.assign(error, Object.fromEntries(Object.entries(fields).filter(([key]) => key !== "text")));
}
