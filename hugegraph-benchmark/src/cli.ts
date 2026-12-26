#!/usr/bin/env node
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

import { spawn } from "node:child_process";
import { controllerPath as binary } from "./native-controller.js";

const args = process.argv.slice(2);
const env = { ...process.env, HGBENCH_NODE: process.execPath, HGBENCH_LAUNCHER_NODE_VERSION: process.version };
// Keep the caller's PID and signal behavior on Node versions supporting execve.
if (process.execve && process.platform !== "win32") {
    process.execve(binary, [binary, ...args], env);
} else {
    const child = spawn(binary, args, { env, stdio: "inherit" });
    for (const sig of ["SIGINT", "SIGTERM"] as const) process.on(sig, () => child.kill(sig));
    child.once("error", (error) => {
        process.stderr.write(error.message + "\n");
        process.exitCode = 6;
    });
    child.once("exit", (code, signal) => {
        if (signal) {
            process.removeAllListeners(signal);
            process.kill(process.pid, signal);
        } else process.exitCode = code ?? 6;
    });
}
