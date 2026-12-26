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

import { type Command, CommanderError } from "commander";
import { describeGraphQueries } from "./graph.js";
import { describeHttpThroughput } from "./throughput.js";
import { buildCommandCatalog, commandGrammar, topics } from "./command-catalog.js";
import { loadProgram, actions } from "./command-registry.js";
import { readFile, readdir, stat } from "node:fs/promises";
import { join, resolve } from "node:path";
import { z } from "zod";
import { analysisResultSchema, schemas, TOOL_VERSION } from "./contracts.js";
import { describe } from "./components.js";
import { BenchError, errorInfo, experimentDir, readJson, writeJson } from "./io.js";
import { builtins, freezePlan, loadPlan, packageRoot, resolveComponent } from "./plans.js";
import { cancel, evidence, requestExperiment, resume, snapshot, submit, wait } from "./store.js";
import { work } from "./worker.js";
import { inspectSf100Plan } from "./sf100.js";
import { inspectSf100Exchange, assessSf100Recovery } from "./sf100-protocol.js";
import { checkpointSf100 } from "./sf100-checkpoints.js";
import { planLoaderJobs, runLoaderJob } from "./sf100-loader.js";
import { controllerJson } from "./native-task-plan.js";
import { inspectSpecification } from "./benchmark-spec.js";
import { frozenTaskSchema } from "./task-contracts.js";
import {
    freezeTask,
    verifyTask,
    submitTask,
    taskSnapshot,
    taskRequestId,
    waitTask,
    followTask,
    cancelTask,
    taskEvents,
    taskLogs,
    taskArtifacts,
} from "./tasks.js";
import { listTasks } from "./task-list.js";
import { httpReportAction } from "./http-reports.js";
import { runHttpProfile, httpRunSummary } from "./http-run.js";
import { inspectAnyHttpProfile, planHttp } from "./http.js";
import { generateHttpProfile, inspectHttpSuite } from "./http-suite.js";
import {
    listHttpPresets,
    showHttpPreset,
    planHttpPreset,
    verifyHttpPresetPlan,
    reportHttpPreset,
} from "./http-presets.js";
import { describeHttpCapacity, planHttpCapacity, verifyHttpCapacityPlan } from "./http-capacity.js";
import { httpCapacityExecution, prepareHttpCapacityExecution } from "./http-capacity-execution.js";
import { planHttpCapacityConfirmation, verifyHttpCapacityConfirmationPlan } from "./http-capacity-confirmation.js";
import {
    freezeHttpComparison,
    httpComparisonPlan,
    httpComparisonWorkflow,
    prepareHttpComparison,
    reportHttpComparison,
} from "./http-comparison.js";
import { planHttpEnvironment, httpEnvironmentAction } from "./http-environment.js";
import { probeHttpRuntime, httpRuntimeAction } from "./http-runtime.js";
import {
    describeHttpCalibration,
    freezeHttpCalibration,
    verifyHttpCalibration,
    reportHttpCalibration,
    prepareHttpCalibration,
    httpCalibrationWorkflow,
    reportHttpPhaseWindows,
    reportHttpDriverSelfCost,
    reportHttpCompletionWindows,
    reportHttpCapacity,
    reportHttpCapacityConfirmation,
    reportHttpKnownRegression,
    reportHttpDriverHeadroom,
    reportHttpObserverCost,
    reportHttpEngineeringAcceptance,
} from "./http-calibration.js";
import { describeHttpGenerator, planHttpGenerator, generatorComponent } from "./http-generator.js";
import { execFile } from "node:child_process";
import { promisify } from "node:util";

const program = loadProgram(TOOL_VERSION);
const command = (name: string) => program.child(name);

function root(): string {
    return resolve(program.opts().root);
}
function output(command: string, data: unknown, nextActions: unknown[] = []): void {
    const envelope = { schemaVersion: 1, ok: true, command, data, nextActions };
    process.stdout.write(`${JSON.stringify(envelope, null, program.opts().output === "text" ? 2 : undefined)}\n`);
}
function idFrom(options: { experiment?: string; requestId?: string }): string {
    if (Boolean(options.experiment) === Boolean(options.requestId)) {
        throw new BenchError("INVALID_SELECTOR", "Provide exactly one of --experiment or --request-id");
    }
    return options.experiment ?? requestExperiment(options.requestId!);
}
function next(id: string) {
    return [
        { kind: "read", argv: ["hgbench", "--root", root(), "status", "--experiment", id] },
        { kind: "read", argv: ["hgbench", "--root", root(), "results", "show", "--experiment", id] },
    ];
}
const benchmark = command("benchmark");
const httpCommand = command("http");
httpCommand.child("run").action(async (file, options) => {
    const run = await runHttpProfile(file, {
        out: options.out,
        root: root(),
        requestId: options.requestId,
        dryRun: Boolean(options.dryRun),
        budgetMs: options.budgetMs === undefined ? undefined : Number(options.budgetMs),
        budgetMode: (() => {
            if (!["total", "stage-sum"].includes(options.budgetMode))
                throw new BenchError("HTTP_RUN_BUDGET", "budget-mode must be total or stage-sum");
            return options.budgetMode as "total" | "stage-sum";
        })(),
    });
    if (!("taskId" in run) || options.detach)
        return output("http.run", run, "taskId" in run ? taskNext(run.taskId) : []);
    const state = await followTask(root(), run.taskId);
    output("http.run", { ...run, task: state, summary: await httpRunSummary(run.reportJson) }, taskNext(run.taskId));
    if (state.state !== "completed" || state.interrupted) process.exitCode = 6;
});

const throughput = httpCommand.child("throughput");
throughput.child("describe").action(async () => output("http.throughput.describe", await describeHttpThroughput()));
for (const action of ["run", "calibrate"] as const)
    throughput.child(action).action(async (file, options) => {
        if (!["total", "stage-sum"].includes(options.budgetMode))
            throw new BenchError("THROUGHPUT_BUDGET_MODE", "Use total or stage-sum");
        const abort = new AbortController();
        const stop = () => abort.abort();
        process.on("SIGINT", stop);
        process.on("SIGTERM", stop);
        try {
            const result = await (
                await import("./http-throughput.js")
            ).runHttpThroughput(file, {
                ...options,
                root: root(),
                signal: abort.signal,
                dryRun: Boolean(options.dryRun),
                budgetMs: options.budgetMs === undefined ? undefined : Number(options.budgetMs),
                calibrationOnly: action === "calibrate",
            });
            output(`http.throughput.${action}`, result);
            if ("status" in result && result.status !== "completed") process.exitCode = 6;
        } finally {
            process.off("SIGINT", stop);
            process.off("SIGTERM", stop);
        }
    });
throughput.child("report").action(async (directory, options) => {
    const component = await import(join(packageRoot, "components/http/throughput-report.mjs"));
    output(
        "http.throughput.report",
        await component.reportThroughput(resolve(directory), resolve(options.out), {
            targetDiagnostics: options.targetDiagnostics && resolve(options.targetDiagnostics),
        }),
    );
});

const graph = program.child("graph");
const graphDataset = graph.child("dataset");
graph
    .child("status")
    .action(async (directory) =>
        output("graph.status", await (await import("./graph-project.js")).graphStatus(directory)),
    );
graphDataset
    .child("list")
    .action(async () => output("graph.dataset.list", await (await import("./graph-project.js")).graphDatasets()));
graphDataset.child("prepare").action(async (options) => {
    const abort = new AbortController(),
        stop = () => abort.abort();
    process.on("SIGINT", stop);
    process.on("SIGTERM", stop);
    try {
        for (const key of ["scale", "maxSeconds", "maxBytes", "maxDownloadBytes", "reserveFreeBytes"])
            if (options[key] !== undefined) options[key] = Number(options[key]);
        output(
            "graph.dataset.prepare",
            await (await import("./graph-project.js")).prepareGraphDataset(options, abort.signal),
        );
    } finally {
        process.off("SIGINT", stop);
        process.off("SIGTERM", stop);
    }
});
graph.child("import").action(async (dataset, options) => {
    const abort = new AbortController(),
        stop = () => abort.abort();
    process.on("SIGINT", stop);
    process.on("SIGTERM", stop);
    try {
        output(
            "graph.import",
            await (
                await import("./graph-project.js")
            ).importGraphDataset(dataset, {
                ...options,
                minimumEdgeCoverage: Number(options.minEdgeCoverage),
                budgetMs: Number(options.budgetMs),
                signal: abort.signal,
            }),
        );
    } finally {
        process.off("SIGINT", stop);
        process.off("SIGTERM", stop);
    }
});
graph.child("benchmark").action(async (file, options) => {
    const abort = new AbortController(),
        stop = () => abort.abort();
    process.on("SIGINT", stop);
    process.on("SIGTERM", stop);
    try {
        const result = await (
            await import("./graph-project.js")
        ).runGraphProject(file, {
            ...options,
            root: root(),
            budgetMs: Number(options.budgetMs),
            signal: abort.signal,
        });
        output("graph.benchmark", result);
        if ("status" in result && result.status !== "completed") process.exitCode = 6;
    } finally {
        process.off("SIGINT", stop);
        process.off("SIGTERM", stop);
    }
});
graph.child("describe").action(async () => output("graph.describe", await describeGraphQueries()));
const graphReference = graph.child("reference");
for (const action of ["index", "export"] as const) {
    const cmd = graphReference.child(action);

    cmd.action(async (options) => {
        const seconds = Number(options.maxSeconds);
        if (!Number.isSafeInteger(seconds) || seconds < 1 || seconds > 604800)
            throw new BenchError("GRAPH_REFERENCE_BUDGET", "max-seconds must be an integer from 1 to 604800");
        const args = [join(packageRoot, "tools/graph-reference.py"), action];
        for (const [name, value] of Object.entries(options)) {
            if (["python", "dryRun"].includes(name)) continue;
            args.push("--" + name.replace(/[A-Z]/g, (c) => "-" + c.toLowerCase()), String(value));
        }
        if (options.dryRun)
            return output("graph.reference." + action, {
                executable: options.python,
                args,
                dispatched: false,
                written: false,
            });
        const abort = new AbortController(),
            stop = () => abort.abort();
        process.on("SIGINT", stop);
        process.on("SIGTERM", stop);
        try {
            const result = await promisify(execFile)(options.python, args, {
                signal: abort.signal,
                timeout: (seconds + 5) * 1000,
                maxBuffer: 1048576,
            });
            output("graph.reference." + action, JSON.parse(result.stdout));
        } finally {
            process.off("SIGINT", stop);
            process.off("SIGTERM", stop);
        }
    });
}
graph
    .child("prepare")
    .action(async (reference, options) =>
        output(
            "graph.prepare",
            await (await import("./graph.js")).prepareGraphProfile(reference, options.profile, options),
        ),
    );
for (const action of ["run", "calibrate"] as const)
    graph.child(action).action(async (file, options) => {
        if (!["total", "stage-sum"].includes(options.budgetMode))
            throw new BenchError("THROUGHPUT_BUDGET_MODE", "Use total or stage-sum");
        const abort = new AbortController(),
            stop = () => abort.abort();
        process.on("SIGINT", stop);
        process.on("SIGTERM", stop);
        try {
            const result = await (
                await import("./http-throughput.js")
            ).runHttpThroughput(file, {
                ...options,
                root: root(),
                track: "graph",
                signal: abort.signal,
                budgetMs: options.budgetMs === undefined ? undefined : Number(options.budgetMs),
                calibrationOnly: action === "calibrate",
            });
            output("graph." + action, result);
            if ("status" in result && result.status !== "completed") process.exitCode = 6;
        } finally {
            process.off("SIGINT", stop);
            process.off("SIGTERM", stop);
        }
    });
graph.child("report").action(async (directory, options) =>
    output(
        "graph.report",
        await (
            await import(join(packageRoot, "components/http/throughput-report.mjs"))
        ).reportThroughput(resolve(directory), resolve(options.out), {
            targetDiagnostics: options.targetDiagnostics && resolve(options.targetDiagnostics),
        }),
    ),
);

const preset = httpCommand.child("preset");
preset.child("list").action(async () => output("http.preset.list", await listHttpPresets()));
preset.child("show").action(async (id) => output("http.preset.show", await showHttpPreset(id)));
preset.child("plan").action(async (options) => {
    const result = await planHttpPreset(options.project, {
        preset: options.preset,
        out: options.out,
        dryRun: Boolean(options.dryRun),
        ...(options.budgetMs === undefined ? {} : { budgetMs: Number(options.budgetMs) }),
        budgetMode: options.budgetMode,
    });
    output("http.preset.plan", result, "nextActions" in result ? result.nextActions : []);
});
preset.child("verify").action(async (directory) => output("http.preset.verify", await verifyHttpPresetPlan(directory)));
preset
    .child("report")
    .action(async (execution, options) =>
        output("http.preset.report", await reportHttpPreset(execution, options.plan, options.out)),
    );
const capacity = httpCommand.child("capacity");
capacity.child("describe").action(async () =>
    output("http.capacity.describe", {
        ...describeHttpCapacity(),
        executor: await httpCapacityExecution("describe"),
    }),
);
capacity.child("plan").action(async (options) => {
    const result = await planHttpCapacity(options.project, options.policy, {
        out: options.out,
        dryRun: Boolean(options.dryRun),
    });
    output("http.capacity.plan", result, "nextActions" in result ? result.nextActions : []);
});
capacity
    .child("verify")
    .action(async (directory) => output("http.capacity.verify", await verifyHttpCapacityPlan(directory)));
capacity
    .child("prepare")
    .action(async (runtime, options) =>
        output("http.capacity.prepare", await prepareHttpCapacityExecution(runtime, options.plan, options.out)),
    );
capacity
    .child("status")
    .action(async (attempt) => output("http.capacity.status", await httpCapacityExecution("status", attempt)));
capacity
    .child("stop")
    .action(async (attempt) => output("http.capacity.stop", await httpCapacityExecution("stop", attempt)));
capacity.child("windows").action(async (raw, options) =>
    output(
        "http.capacity.windows",
        await reportHttpCompletionWindows(raw, options.out, {
            windowMs: Number(options.windowMs),
            minimumLatencyObservations: Number(options.minimumLatencyObservations),
        }),
    ),
);
capacity.child("report").action(async (input, options) =>
    output(
        "http.capacity.report",
        await reportHttpCapacity(input, options.plan, options.out, {
            timeoutMs: Number(options.timeoutMs),
            maxBytes: Number(options.maxBytes),
        }),
    ),
);
const capacityConfirmation = capacity.child("confirmation");
capacityConfirmation.child("plan").action(async (request, options) => {
    const result = await planHttpCapacityConfirmation(request, {
        out: options.out,
        dryRun: Boolean(options.dryRun),
    });
    output("http.capacity.confirmation.plan", result, "nextActions" in result ? result.nextActions : []);
});
capacityConfirmation
    .child("verify")
    .action(async (directory) =>
        output("http.capacity.confirmation.verify", await verifyHttpCapacityConfirmationPlan(directory)),
    );
capacityConfirmation.child("report").action(async (input, options) =>
    output(
        "http.capacity.confirmation.report",
        await reportHttpCapacityConfirmation(input, options.plan, options.out, {
            timeoutMs: Number(options.timeoutMs),
            maxBytes: Number(options.maxBytes),
        }),
    ),
);
const runtimeProvenance = httpCommand.child("runtime");
runtimeProvenance
    .child("describe")
    .action(async () => output("http.runtime.describe", await httpRuntimeAction("describe")));
runtimeProvenance.child("probe").action(async (spec, options) => {
    const result = await probeHttpRuntime(spec, options.runtime, options.out);
    output("http.runtime.probe", result, [
        { kind: "read", argv: ["hgbench", "http", "runtime", "verify", resolve(options.out)] },
    ]);
});
for (const action of ["verify", "stop"] as const)
    runtimeProvenance
        .child(action)
        .action(async (proof) => output(`http.runtime.${action}`, await httpRuntimeAction(action, proof)));
const environment = httpCommand.child("environment");
environment.child("plan").action(async (settings, options) => {
    const result = await planHttpEnvironment(settings, options.out);
    output("http.environment.plan", result, [
        {
            kind: "execute",
            argv: ["hgbench", "--root", root(), "task", "run", "--plan", result.taskPlan, "--detach"],
        },
    ]);
});
for (const action of ["status", "stop"] as const)
    environment
        .child(action)
        .action(async (attempt) => output(`http.environment.${action}`, await httpEnvironmentAction(action, attempt)));
const comparison = httpCommand.child("comparison");
comparison
    .child("describe")
    .action(async (options) =>
        output(
            "http.comparison.describe",
            options.execution
                ? await httpComparisonWorkflow("describe")
                : await httpComparisonPlan(["--describe"], true),
        ),
    );
comparison.child("plan").action(async (request, options) => {
    const result = await freezeHttpComparison(request, options.httpPlan, options.out);
    output("http.comparison.plan", result, [
        { kind: "read", argv: ["hgbench", "http", "comparison", "verify", resolve(options.out)] },
    ]);
});
comparison
    .child("verify")
    .action(async (directory) =>
        output("http.comparison.verify", await httpComparisonPlan(["--verify", resolve(directory)])),
    );
comparison.child("prepare").action(async (runtime, options) => {
    const result = await prepareHttpComparison(runtime, options.plan, options.out);
    output("http.comparison.prepare", result, [
        {
            kind: "execute",
            argv: ["hgbench", "--root", root(), "task", "run", "--plan", result.taskPlan, "--detach"],
        },
    ]);
});
for (const action of ["status", "stop"] as const)
    comparison
        .child(action)
        .action(async (attempt) => output(`http.comparison.${action}`, await httpComparisonWorkflow(action, attempt)));
comparison
    .child("report")
    .action(async (execution, options) =>
        output("http.comparison.report", await reportHttpComparison(execution, options.plan, options.out)),
    );
const generator = httpCommand.child("generator");
generator.child("describe").action(() => output("http.generator.describe", describeHttpGenerator()));
generator.child("plan").action(async (request, options) => {
    const result = await planHttpGenerator(request, options.out, Boolean(options.dryRun));
    output(
        "http.generator.plan",
        result,
        result.written && "taskPlan" in result
            ? [
                  { kind: "read", argv: ["hgbench", "http", "generator", "verify", resolve(options.out)] },
                  { kind: "execute", argv: ["hgbench", "task", "run", "--plan", result.taskPlan, "--detach"] },
              ]
            : [],
    );
});
generator
    .child("verify")
    .action(async (directory) => output("http.generator.verify", await generatorComponent("verify", directory)));
generator
    .child("report")
    .action(async (directory, options) =>
        output("http.generator.report", await generatorComponent("report", directory, options.out)),
    );

const calibration = httpCommand.child("calibration");
calibration.child("describe").action(async () => output("http.calibration.describe", await describeHttpCalibration()));
calibration.child("plan").action(async (request, options) => {
    const result = await freezeHttpCalibration(request, options.httpPlan, options.out);
    output("http.calibration.plan", result, [
        { kind: "read", argv: ["hgbench", "http", "calibration", "verify", resolve(options.out)] },
    ]);
});
calibration
    .child("verify")
    .action(async (directory) => output("http.calibration.verify", await verifyHttpCalibration(directory)));
calibration.child("prepare").action(async (runtime, options) => {
    const result = await prepareHttpCalibration(runtime, options.plan, options.out);
    output("http.calibration.prepare", result, [
        {
            kind: "execute",
            effect: "database",
            argv: [
                "hgbench",
                "--root",
                root(),
                "task",
                "run",
                "--plan",
                result.taskPlan,
                "--detach",
                "--request-id",
                `calibration-${result.planSha256}`,
            ],
        },
        { kind: "read", argv: ["hgbench", "http", "calibration", "status", resolve(options.out)] },
    ]);
});
for (const action of ["status", "stop"] as const)
    calibration
        .child(action)
        .action(async (attempt) =>
            output(`http.calibration.${action}`, await httpCalibrationWorkflow(action, attempt)),
        );
calibration
    .child("report")
    .action(async (input, options) =>
        output("http.calibration.report", await reportHttpCalibration(input, options.plan, options.out)),
    );
calibration.child("acceptance").action(async (input, options) =>
    output(
        "http.calibration.acceptance",
        await reportHttpEngineeringAcceptance(input, options.out, {
            timeoutMs: options.timeoutMs,
            maxBytes: options.maxBytes,
        }),
    ),
);
calibration.child("known-regression").action(async (input, options) =>
    output(
        "http.calibration.known-regression",
        await reportHttpKnownRegression(input, options.out, {
            timeoutMs: options.timeoutMs,
            maxBytes: options.maxBytes,
        }),
    ),
);
calibration.child("driver-headroom").action(async (input, options) =>
    output(
        "http.calibration.driver-headroom",
        await reportHttpDriverHeadroom(input, options.out, {
            timeoutMs: options.timeoutMs,
            maxBytes: options.maxBytes,
        }),
    ),
);
calibration.child("observer-cost").action(async (input, options) =>
    output(
        "http.calibration.observer-cost",
        await reportHttpObserverCost(input, options.out, {
            timeoutMs: options.timeoutMs,
            maxBytes: options.maxBytes,
        }),
    ),
);
calibration.child("driver-cost").action(async (raw, options) => {
    const result = await reportHttpDriverSelfCost(raw, options.out);
    output("http.calibration.driver-cost", result, [
        { kind: "read", path: result.reportJson, mediaType: "application/json" },
    ]);
});
calibration.child("windows").action(async (raw, options) => {
    const result = await reportHttpPhaseWindows(raw, options.out, {
        windowMs: options.windowMs,
        minimumRequestsPerWindow: options.minimumRequestsPerWindow,
        minimumP99Requests: options.minimumP99Requests,
    });
    output("http.calibration.windows", result, [
        { kind: "read", path: result.reportJson, mediaType: "application/json" },
        { kind: "read", path: result.reportHtml, mediaType: "text/html" },
    ]);
});
httpCommand.child("suite").action(async (options) => {
    const suite = await inspectHttpSuite();
    if (options.requireRelease)
        throw new BenchError(
            "HTTP_SUITE_RELEASE_NOT_READY",
            "Formal HTTP calibration and reproduction remain",
            3,
            false,
            suite.release,
        );
    const data = options.id ? suite.questions.find((q) => q.id === options.id) : suite;
    if (!data) throw new BenchError("HTTP_SUITE_CASE_UNKNOWN", `Unknown HTTP case: ${options.id}`);
    output("http.suite", data);
});
httpCommand.child("generate").action(async (settings, options) => {
    const result = await generateHttpProfile(settings, options.out, Boolean(options.dryRun));
    output("http.generate", result, [
        options.dryRun
            ? { kind: "write", argv: ["hgbench", "http", "generate", resolve(settings), "--out", result.file] }
            : { kind: "read", argv: ["hgbench", "http", "validate", result.file] },
    ]);
});
const httpEngine = httpCommand.child("engine");
httpEngine
    .child("inspect")
    .action(async (file) =>
        output("http.engine.inspect", await (await import("./http-go.js")).inspectHttpGoBinary(file)),
    );
httpEngine.child("build").action(async (options) => {
    const result = await promisify(execFile)(
        process.execPath,
        [join(packageRoot, "components/http-go/build.mjs"), "--go", resolve(options.go), "--out", resolve(options.out)],
        { timeout: 330000, maxBuffer: 1048576 },
    );
    output("http.engine.build", JSON.parse(result.stdout));
});
httpEngine.child("clock-probe").action(async (options) => {
    await (await import("./http-go.js")).inspectHttpGoBinary(options.binary);
    const result = await promisify(execFile)(
        "python3",
        [
            join(packageRoot, "components/http/go-clock-probe.py"),
            "--binary",
            resolve(options.binary),
            "--image-id",
            options.imageId,
            "--out",
            resolve(options.out),
        ],
        { timeout: 45000, maxBuffer: 1048576 },
    );
    output("http.engine.clock-probe", JSON.parse(result.stdout));
});
httpEngine.child("clock-verify").action(async (directory) => {
    const reader = await import(join(packageRoot, "components/http/go-clock-evidence.mjs"));
    output("http.engine.clock-verify", await reader.readGoHostClockProof(directory));
});
httpEngine.child("process-verify").action(async (directory, options) => {
    const reader = await import(join(packageRoot, "components/http/go-clock-evidence.mjs"));
    output(
        "http.engine.process-verify",
        await reader.readGoMeasurementAssociation(directory, {
            clockProof: options.clockProof,
            runFile: options.run,
            requestFile: options.request,
            markerDirectory: options.markers,
        }),
    );
});
httpEngine.child("register").action(async (file, options) =>
    output(
        "http.engine.register",
        await (
            await import("./http-go.js")
        ).registerHttpGo(file, options.binary, options.out, {
            gomaxprocs: Number(options.gomaxprocs),
            cpuQuotaCores: Number(options.cpuQuotaCores),
            maxRssBytes: Number(options.maxRssBytes),
            maxPendingBytes: Number(options.maxPendingBytes),
            ...(options.hostIdentityGate ? { hostIdentityGate: true as const } : {}),
        }),
    ),
);
httpCommand
    .child("validate")
    .action(async (file) => output("http.validate", { profile: await inspectAnyHttpProfile(file), executed: false }));
httpCommand.child("plan").action(async (file, options) => {
    const result = await planHttp(file, options.out);
    output("http.plan", result, [
        { kind: "execute", argv: ["hgbench", "task", "run", "--plan", result.taskPlan, "--detach"] },
    ]);
});
httpCommand
    .child("report")
    .action(async (directory, options) =>
        output(
            "http.report",
            await httpReportAction("report", { ...options, directory, windowMs: Number(options.windowMs) }),
        ),
    );
httpCommand
    .child("compare")
    .action(async (options) =>
        output("http.compare", await httpReportAction("compare", { ...options, windowMs: Number(options.windowMs) })),
    );
program.child("version").action(async () => output("version", await httpReportAction("version")));
// Compatibility spellings still use this parser. The installed Go controller
// supplies the same suite catalog to both entry points.
async function showBenchmarkCatalog(id?: string) {
    const reply = await controllerJson<{ command: string; data: unknown }>(
        id === undefined ? ["__benchmark-catalog"] : ["__benchmark-catalog", id],
        {},
    );
    output(reply.command, reply.data);
}
benchmark.child("list").action(async () => showBenchmarkCatalog());
benchmark.child("spec").action(async (options) => {
    const report = await inspectSpecification("verify");
    if (options.requireRelease)
        throw new BenchError(
            "SPEC_RELEASE_NOT_READY",
            "Real release prerequisites remain; inspect releaseGates",
            3,
            false,
            report,
        );
    output("benchmark.spec", report);
});
benchmark
    .child("questions")
    .action(async (options) => output("benchmark.questions", await inspectSpecification("questions", options.id)));
for (const name of ["validate", "plan"] as const) {
    benchmark.child(name).action(async (file, options) => {
        const report = await inspectSf100Plan(file);
        if (options.requireReady && !report.executionReady) {
            throw new BenchError("SF100_NOT_READY", "SF100 execution prerequisites are not met", 3, false, report);
        }
        output(`benchmark.${name}`, report);
    });
}
benchmark
    .child("exchange")
    .action(async (request, options) =>
        output("benchmark.exchange", await inspectSf100Exchange(request, options.receipt, options.artifactRoot)),
    );
benchmark
    .child("recover")
    .action(async (request, options) =>
        output(
            "benchmark.recover",
            await assessSf100Recovery(request, options.receipt, options.artifactRoot, options.observation),
        ),
    );
benchmark
    .child("checkpoint")
    .action(async (request, options) =>
        output("benchmark.checkpoint", await checkpointSf100(root(), request, options.receipt, options.artifactRoot)),
    );
benchmark.child("loader-plan").action(async (prepared, options) => {
    const result = await planLoaderJobs(prepared, options.config);
    if (options.out) {
        const { mkdir } = await import("node:fs/promises");
        await mkdir(resolve(options.out), { recursive: false });
        for (const [i, job] of result.jobs.entries())
            await writeJson(join(resolve(options.out), `${String(i).padStart(6, "0")}.json`), job);
    }
    output("benchmark.loader-plan", {
        jobCount: result.jobs.length,
        executed: false,
        liveVerified: false,
        order: result.order,
        outputDirectory: options.out ? resolve(options.out) : null,
        ...(options.detail === "full" ? { jobs: result.jobs } : {}),
    });
});
benchmark.child("loader-run").action(async (job, options) => {
    const result = await runLoaderJob(job, options.out, Boolean(options.execute));
    output("benchmark.loader-run", result);
    if (options.execute) process.exitCode = 4;
});
benchmark.child("show").action(async (id) => showBenchmarkCatalog(id));

const task = command("task");

function taskId(options: { id?: string; requestId?: string }): string {
    if (Boolean(options.id) === Boolean(options.requestId))
        throw new BenchError("INVALID_SELECTOR", "Provide exactly one of --id or --request-id");
    return options.id ?? taskRequestId(options.requestId!);
}
function taskNext(id: string) {
    return ["status", "events", "logs"].map((cmd) => ({
        kind: "read",
        argv: ["hgbench", "--root", root(), "task", cmd, "--id", id],
    }));
}
task.child("list").action(async (options) => {
    const result = await listTasks(root(), options.limit, options.cursor);
    const nextActions: unknown[] = result.items
        .filter((item) => item.available)
        .map((item) => ({
            kind: "read",
            argv: ["hgbench", "--root", root(), "task", "status", "--id", item.taskId],
        }));
    if (result.nextCursor)
        nextActions.push({
            kind: "read",
            argv: [
                "hgbench",
                "--root",
                root(),
                "task",
                "list",
                "--limit",
                String(options.limit),
                "--cursor",
                result.nextCursor,
            ],
        });
    output("task.list", result, nextActions);
});
task.child("plan").action(async (file, options) => {
    const frozen = await freezeTask(file);
    if (options.out && !options.dryRun) await writeJson(resolve(options.out), frozen);
    output("task.plan", {
        executed: false,
        frozen,
        outputPath: options.out && !options.dryRun ? resolve(options.out) : null,
    });
});
task.child("run").action(async (options) => {
    const frozen = await readJson(resolve(options.plan), frozenTaskSchema);
    if (options.dryRun) {
        await verifyTask(frozen);
        return output("task.run", { executed: false, planDigest: frozen.digest, budgets: frozen.plan });
    }
    const submitted = await submitTask(root(), frozen, options.requestId);
    if (options.detach) return output("task.run", submitted, taskNext(submitted.taskId));
    const state = await followTask(root(), submitted.taskId);
    output("task.run", { ...state, reused: submitted.reused }, taskNext(state.taskId));
    if (state.state !== "completed" || state.interrupted) process.exitCode = 6;
});
task.child("status").action(async (options) => {
    const id = taskId(options);
    output("task.status", await taskSnapshot(root(), id), taskNext(id));
});
task.child("wait").action(async (options) =>
    output(
        "task.wait",
        await waitTask(root(), options.id, options.timeoutMs, options.afterCursor),
        taskNext(options.id),
    ),
);
task.child("cancel").action(async (options) =>
    output("task.cancel", await cancelTask(root(), options.id), taskNext(options.id)),
);
task.child("events").action(async (options) =>
    output("task.events", await taskEvents(root(), options.id, options.afterCursor, options.limit)),
);
task.child("logs").action(async (options) => output("task.logs", await taskLogs(root(), options.id, options.stream)));

task.child("artifacts").action(async (options) => output("task.artifacts", await taskArtifacts(root(), options.id)));

command("schema").action(async (name?: string) => {
    const names = [...Object.keys(schemas), "ldbc-answer-scorecard"];
    if (!name) return output("schema", { contracts: names, commands: "schema commands" });
    if (name === "ldbc-answer-scorecard") return output("schema", await inspectSpecification("schema"));
    if (name === "commands" || name.startsWith("command:")) {
        const { tree } = await commandGrammar();
        if (name === "commands") return output("schema", tree);
        let cmd: typeof tree | undefined = tree;
        for (const part of name.slice(8).split(".")) cmd = cmd?.commands.find((c) => c.name === part);
        if (!cmd)
            throw new BenchError(
                "UNKNOWN_COMMAND",
                "Unknown command schema; use a dot-separated public command path, such as command:http.calibration.acceptance",
            );
        return output("schema", cmd);
    }
    const schema = schemas[name];
    if (!schema) throw new BenchError("UNKNOWN_SCHEMA", `Available contracts: ${names.join(", ")}`);
    output("schema", z.toJSONSchema(schema));
});

command("plan").action(async (file, options) => {
    const plan = await freezePlan(file);
    if (options.out && !options.dryRun) await writeJson(resolve(options.out), plan);
    output("plan", {
        digest: plan.digest,
        scope: plan.scope,
        totalRuns: plan.plan.cases.length * plan.plan.variants.length * plan.plan.blocks,
        componentTimeoutMs: plan.plan.componentTimeoutMs,
        outputPath: options.out && !options.dryRun ? resolve(options.out) : null,
        resolvedPlan: plan,
        executed: false,
    });
});

command("doctor").action(async (options) => {
    if (process.platform === "win32")
        throw new BenchError("UNSUPPORTED_PLATFORM", "MVP execution requires Linux or macOS", 3);
    const checks: unknown[] = [
        { name: "node", observed: process.version, status: "pass" },
        { name: "platform", observed: process.platform, status: "pass" },
    ];
    if (options.plan) {
        const plan = await loadPlan(options.plan);
        for (const component of [plan.executor, plan.analyzer]) {
            checks.push({ name: component.manifest.id, status: "pass", capabilities: await describe(component) });
        }
    }
    output("doctor", { checks, scope: "controller-fixture" });
});

const components = command("components");
components.child("list").action(() => output("components.list", builtins));
components.child("describe").action(async (ref) => {
    const component = await resolveComponent(ref, process.cwd());
    output("components.describe", { component, capabilities: await describe(component) });
});

command("run").action(async (options) => {
    const plan = await loadPlan(options.plan);
    if (options.dryRun) return output("run", { executed: false, planDigest: plan.digest, scope: plan.scope });
    if (process.platform === "win32")
        throw new BenchError("UNSUPPORTED_PLATFORM", "MVP execution requires POSIX process groups", 3);
    const submitted = await submit(root(), plan, options.requestId);
    if (options.detach) return output("run", submitted, next(submitted.experimentId));
    let state = submitted;
    while (!state.terminal) state = { ...(await wait(root(), state.experimentId, 1000)), reused: submitted.reused };
    output("run", state, next(state.experimentId));
    if (state.state !== "completed") process.exitCode = 6;
});

command("status").action(async (options) => {
    const id = idFrom(options);
    output("status", await snapshot(root(), id), next(id));
});

command("wait").action(async (options) =>
    output("wait", await wait(root(), options.experiment, options.timeoutMs), next(options.experiment)),
);

command("cancel").action(async (options) =>
    output("cancel", await cancel(root(), options.experiment), next(options.experiment)),
);

command("resume").action(async (options) => {
    const result = await resume(root(), options.experiment, options.requestId);
    output("resume", result, next(result.experimentId));
});

async function scorecard(id: string) {
    const state = await snapshot(root(), id);
    if (state.state !== "completed")
        throw new BenchError("RESULT_NOT_READY", `Experiment is ${state.state}`, 4, !state.terminal);
    await evidence(root(), id);
    const result = await readJson(join(experimentDir(root(), id), "analysis", "result.json"), analysisResultSchema);
    const { reportHtml, ...card } = result;
    return card;
}
const results = command("results");
results.child("show").action(async (options) => {
    const card = await scorecard(options.experiment);
    output(
        "results.show",
        options.detail === "full"
            ? card
            : {
                  experimentId: card.experimentId,
                  scope: card.scope,
                  verdict: card.verdict,
                  planDigest: card.planDigest,
                  reportPath: join(experimentDir(root(), options.experiment), "report.html"),
                  fullResult: [
                      "hgbench",
                      "--root",
                      root(),
                      "results",
                      "show",
                      "--experiment",
                      options.experiment,
                      "--detail",
                      "full",
                  ],
              },
    );
});
command("report").action(async (options) => {
    await scorecard(options.experiment);
    output("report", { path: join(experimentDir(root(), options.experiment), "report.html") });
});
const artifacts = command("artifacts");
artifacts.child("list").action(async (options) => output("artifacts.list", await evidence(root(), options.experiment)));

const docs = command("docs");
docs.child("list").action(() => output("docs.list", Object.keys(topics)));
docs.child("read").action(async (topic) => {
    if (!topics[topic]) throw new BenchError("UNKNOWN_TOPIC", `Available topics: ${Object.keys(topics).join(", ")}`);
    output("docs.read", { topic, content: await readFile(join(packageRoot, topics[topic]!), "utf8") });
});

// Go supplies the final argument values and ordered options. Actions still
// implemented in TS receive the same arguments as their original registration.
async function invokeComponent(raw: string) {
    const value = z.union([z.string(), z.number(), z.boolean(), z.array(z.string())]);
    const call = z
        .strictObject({
            path: z.string(),
            root: z.string(),
            format: z.enum(["json", "text"]),
            args: z.array(z.string().nullable()),
            options: z.array(z.tuple([z.string(), value])),
        })
        .parse(JSON.parse(raw));
    let cmd: Command | undefined = program;
    for (const part of call.path.split(" ")) cmd = cmd?.commands.find((c) => c.name() === part);
    const action = cmd && actions.get(cmd);
    if (
        !cmd ||
        !action ||
        call.args.length !== cmd.registeredArguments.length ||
        cmd.registeredArguments.some((arg, i) => arg.required && call.args[i] == null) ||
        call.options.some(([key]) => !cmd.options.some((o) => o.attributeName() === key)) ||
        cmd.options.some((o) => o.mandatory && !call.options.some(([key]) => key === o.attributeName()))
    )
        throw new BenchError("CLI_USAGE", "Invalid component invocation");
    program.setOptionValue("root", call.root).setOptionValue("output", call.format);
    await action(...call.args.map((v) => v ?? undefined), Object.fromEntries(call.options), cmd);
}

async function main(): Promise<void> {
    if (process.argv[2] === "__invoke" && process.argv.length === 4) {
        // Older controllers passed raw flags and values through this private entry.
        const call = z
            .object({
                root: z.string(),
                format: z.enum(["json", "text"]),
                path: z.string(),
                args: z.array(z.string()),
                options: z.array(z.tuple([z.string(), z.string().nullable()])),
            })
            .parse(JSON.parse(process.argv[3]!));
        const options = call.options.map(([key, value]) => (value === null ? key : key + "=" + value));
        await program.parseAsync(
            ["--root", call.root, "--output", call.format, ...call.path.split(" "), ...call.args, ...options],
            { from: "user" },
        );
        return;
    }
    if (process.argv[2] === "__action" && process.argv.length === 4) return invokeComponent(process.argv[3]!);
    if (process.argv.length === 3 && process.argv[2] === "__command-catalog") {
        process.stdout.write(JSON.stringify(await buildCommandCatalog()));
        return;
    }
    if (process.argv[2] === "__verify-task" && process.argv.length === 4) {
        const frozen = await readJson(join(process.argv[3]!, "plan.json"), frozenTaskSchema);
        await verifyTask(frozen);
        output("__verify-task", { digest: frozen.digest, plan: frozen.plan, effect: frozen.plan.effect });
        return;
    }
    if (process.argv[2] === "__worker") {
        if (!process.argv[3] || !process.argv[4])
            throw new BenchError("WORKER_ARGUMENTS", "Missing internal worker arguments");
        await work(process.argv[3], process.argv[4]);
        return;
    }
    await program.parseAsync();
}

main().catch((error: unknown) => {
    if (error instanceof CommanderError && error.exitCode === 0) return;
    const info = error instanceof CommanderError ? new BenchError("CLI_USAGE", error.message) : errorInfo(error);
    process.stdout.write(
        `${JSON.stringify({
            schemaVersion: 1,
            ok: false,
            error: {
                code: info.code,
                message: info.message,
                retryable: info.retryable,
                details: info.details,
            },
            nextActions: [{ kind: "read", argv: ["hgbench", "--help"] }],
        })}\n`,
    );
    process.exitCode = info.exitCode;
});
