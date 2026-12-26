/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import { chmod, copyFile, mkdtemp, rename, rm, stat } from "node:fs/promises";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));

// The archive always carries the Node shebang expected by npm's Windows
// command shims and hook-free installs. Only replace our own bin target.
export async function writeLauncher(source) {
    const dist = join(root, "dist");
    const tmp = await mkdtemp(join(dist, ".hgbench-launcher-"));
    try {
        const entry = join(tmp, "hgbench");
        await copyFile(source, entry);
        await chmod(entry, 0o755);
        await rename(entry, join(dist, "hgbench"));
    } finally {
        await rm(tmp, { recursive: true, force: true });
    }
}

async function activateInstalledLauncher() {
    if (!["linux", "darwin"].includes(process.platform)) return;
    // The source lock is deliberately omitted from npm tarballs. A checkout
    // keeps the same portable bin during npm ci, builds and packaging.
    try {
        await stat(join(root, "package-lock.json"));
        return;
    } catch (err) {
        if (err.code !== "ENOENT") throw err;
    }
    try {
        await writeLauncher(join(root, "tools", "hgbench.sh"));
    } catch (err) {
        // A read-only store can continue to use the shipped portable entry.
        if (!["EACCES", "EPERM", "EROFS"].includes(err.code)) throw err;
    }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await activateInstalledLauncher();
