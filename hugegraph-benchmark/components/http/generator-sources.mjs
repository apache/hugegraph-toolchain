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

import { lstat, readdir } from "node:fs/promises";
import { dirname, join } from "node:path";
import { BenchError, fileHash } from "../../dist/io.js";

const runtimeNames = ["commander", "zod"];
const releaseController =
    /^dist\/native\/(?:(?:darwin|linux)-(?:arm64|x64)\/hgbench|win32-(?:arm64|x64)\/hgbench\.exe)$/u;

// npm may hoist these dependencies. Retain the same logical inventory paths
// for unpacked source trees and installed packages.
export async function generatorDependencyRoots(root, paths) {
    const roots = new Map();
    for (const name of runtimeNames) {
        const prefix = "node_modules/" + name;
        if (!paths.some((path) => path === prefix || path.startsWith(prefix + "/"))) continue;
        let base = root;
        for (;;) {
            const candidate = join(base, "node_modules", name);
            try {
                const info = await lstat(candidate);
                if (!info.isDirectory())
                    throw new BenchError("GENERATOR_SOURCE_TYPE", "Frozen source must contain regular files only");
                roots.set(prefix, candidate);
                break;
            } catch (error) {
                if (error.code !== "ENOENT") throw error;
                const parent = dirname(base);
                if (parent === base) throw error;
                base = parent;
            }
        }
    }
    return roots;
}

export function generatorMemberPath(root, relative, roots) {
    for (const [prefix, path] of roots) {
        if (relative === prefix) return path;
        if (relative.startsWith(prefix + "/")) return join(path, relative.slice(prefix.length + 1));
    }
    return join(root, relative);
}

export async function inventoryGeneratorFiles(root, prefixes, source = false) {
    const result = [],
        deps = source ? await generatorDependencyRoots(root, prefixes) : new Map();
    async function visit(relative) {
        const path = generatorMemberPath(root, relative, deps),
            info = await lstat(path);
        if (info.isDirectory()) {
            for (const name of (await readdir(path)).sort())
                if (name !== "__pycache__" && !name.endsWith(".pyc")) await visit(relative + "/" + name);
        } else if (info.isFile() && !info.isSymbolicLink()) {
            const maxMiB = source && releaseController.test(relative) ? 32 : 8;
            if (info.size > maxMiB * 1024 ** 2)
                throw new BenchError("GENERATOR_SOURCE_BOUND", `Source member exceeds ${maxMiB} MiB`);
            result.push({ path: relative, bytes: info.size, sha256: await fileHash(path) });
        } else throw new BenchError("GENERATOR_SOURCE_TYPE", "Frozen source must contain regular files only");
    }
    for (const prefix of prefixes) await visit(prefix);
    return result.sort((a, b) => a.path.localeCompare(b.path, "en"));
}
