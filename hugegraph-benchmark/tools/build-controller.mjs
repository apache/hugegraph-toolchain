/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import { writeLauncher } from "./install-launcher.mjs";
import { execFileSync } from "node:child_process";
import { mkdir, rename, rm, writeFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { join } from "node:path";

// npm archives are portable between the developer Mac and Linux test hosts.
// Cross-compile before packaging; consumers need no Go toolchain.
const platforms = { darwin: "darwin", linux: "linux", win32: "windows" };
const arches = { x64: "amd64", arm64: "arm64" };
const root = fileURLToPath(new URL("../", import.meta.url));
if (!process.argv.includes("--all")) {
    // tsc leaves obsolete outputs in existing checkouts; never include the retired workers in a release.
    for (const module of ["task-process", "task-worker"])
        for (const suffix of [".js", ".js.map", ".d.ts"])
            await rm(join(root, "dist", module + suffix), { force: true });
}
const targets = process.argv.includes("--all")
    ? Object.keys(platforms).flatMap((p) => Object.keys(arches).map((a) => [p, a]))
    : [[process.platform, process.arch]];
for (const [platform, arch] of targets) {
    const dir = join(root, "dist/native", platform + "-" + arch);
    const binary = join(dir, platform === "win32" ? "hgbench.exe" : "hgbench");
    await mkdir(dir, { recursive: true });
    const temp = binary + "." + process.pid;
    execFileSync(process.env.GO || "go", ["build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", temp, "."], {
        cwd: join(root, "components/controller-go"),
        env: { ...process.env, GOOS: platforms[platform] ?? platform, GOARCH: arches[arch] ?? arch, CGO_ENABLED: "0" },
        stdio: "inherit",
    });
    await rename(temp, binary);
}
if (!process.argv.includes("--all")) {
    const { buildCommandCatalog } = await import("../dist/command-catalog.js");
    const catalog = await buildCommandCatalog();
    const { throughputSettingsSchema } = await import("../dist/throughput.js");
    const { graphInitializationPolicy, legacyGraphInitializationPolicy } = await import("../dist/graph.js");
    const { z } = await import("zod");
    catalog.throughputPolicy = {
        settings: z.toJSONSchema(z.strictObject(throughputSettingsSchema.shape)),
        initialization: graphInitializationPolicy,
        legacyInitialization: legacyGraphInitializationPolicy,
    };
    const { catalogSchema, coverageSchema, sf100Stages, sf100Metrics } =
        await import("../dist/sf100-planning-contracts.js");
    const { operationIds } = await import("../dist/sf100.js");
    catalog.sf100Planning = {
        operations: operationIds,
        stages: sf100Stages,
        metrics: sf100Metrics,
        schemas: { catalog: z.toJSONSchema(catalogSchema), coverage: z.toJSONSchema(coverageSchema) },
    };
    const { bindingSchema, lockSchema } = await import("../dist/http-capacity-file-contracts.js");
    catalog.capacityFileContracts = { binding: z.toJSONSchema(bindingSchema), lock: z.toJSONSchema(lockSchema) };
    const { diagnosticGateSchemas, phaseWindowReplySchema, driverCostReplySchema, completionWindowReplySchema } =
        await import("../dist/http-diagnostic-contracts.js");
    // Path literals in the shared schemas are relative to the supplied report directory.
    // The controller binds them to the actual output when it reads a reply.
    const diagnosticSchemas = {
        ...diagnosticGateSchemas(""),
        "phase-windows": phaseWindowReplySchema,
        "driver-cost": driverCostReplySchema,
        "completion-windows": completionWindowReplySchema,
    };
    catalog.diagnosticReceipts = Object.fromEntries(
        Object.entries(diagnosticSchemas).map(([name, schema]) => [name, z.toJSONSchema(z.strictObject(schema.shape))]),
    );
    const { describeHttpCapacity } = await import("../dist/http-capacity.js");
    const { describe: describeCalibration } = await import("../components/http/calibration-plan.mjs");
    catalog.descriptions = {
        "http capacity planner": describeHttpCapacity(),
        "http calibration planner": describeCalibration(),
    };
    const { describeGraphQueries } = await import("../dist/graph.js");
    const { describeHttpThroughput } = await import("../dist/throughput.js");
    const { httpComparisonPlan } = await import("../dist/http-comparison.js");
    const { describeHttpGenerator } = await import("../dist/http-generator.js");
    Object.assign(catalog.descriptions, {
        "graph describe": await describeGraphQueries(),
        "http throughput describe": describeHttpThroughput(),
        "http comparison describe": await httpComparisonPlan(["--describe"], true),
        "http generator describe": describeHttpGenerator(),
    });
    await writeFile(join(root, "dist/command-catalog.json"), JSON.stringify(catalog));
}

// Keep the checkout and all archives portable, including concurrent pack calls.
await writeLauncher(join(root, "dist/cli.js"));
