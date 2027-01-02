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

import { execFileSync } from "node:child_process";
import { runNativeSchedule, type ScheduleExchange } from "./native-schedule.js";
import { BenchError } from "./io.js";
import { controllerPath } from "./native-controller.js";
import { z } from "zod";

// Shared policy only: workload adapters own requests, answers and execution.
export const throughputSettingsSchema = z
    .strictObject({
        concurrency: z.array(z.number().int().min(1).max(256)).min(1).max(16),
        exploreWarmupMs: z.number().int().min(0).max(60000),
        exploreDurationMs: z.number().int().min(100).max(300000),
        confirmWarmupMs: z.number().int().min(0).max(60000),
        confirmDurationMs: z.number().int().min(100).max(300000),
        confirmRepeats: z.number().int().min(1).max(10),
        confirmNeighbors: z.boolean(),
        plateauGain: z.number().min(0).max(0.5),
        maxRequestsPerPhase: z.number().int().min(1).max(1000000),
        maxTraceBytes: z.number().int().min(4096).max(1073741824),
        maxTotalTraceBytes: z.number().int().min(4096).max(68719476736),
        minFreeBytes: z.number().int().min(0).max(1099511627776),
    })
    .superRefine((v, c) => {
        if (v.concurrency.some((n, i) => i > 0 && n <= v.concurrency[i - 1]!))
            c.addIssue({ code: "custom", message: "Concurrency must be strictly increasing" });
    });
export type ThroughputSettings = z.infer<typeof throughputSettingsSchema>;
type Preset = "quick" | "standard";
type Track = "http" | "graph";
function readSettings(args: string[], overrides?: Partial<ThroughputSettings>) {
    return JSON.parse(
        execFileSync(controllerPath, ["__throughput-settings", ...args], {
            encoding: "utf8",
            // Listing presets writes its response without reading stdin.
            input: args.length ? JSON.stringify(overrides ?? {}) : undefined,
            maxBuffer: 65536,
        }),
    );
}
const defaults: Record<Track, Record<Preset, ThroughputSettings>> = readSettings([]);
export const throughputPresets = defaults.http;
export const graphThroughputPresets = defaults.graph;
export function resolveThroughputSettings(track: Track, preset: Preset, overrides?: Partial<ThroughputSettings>) {
    return throughputSettingsSchema.parse(
        overrides ? readSettings([track, preset], overrides) : defaults[track][preset],
    );
}
export type ThroughputPoint = { concurrency: number; goodput: number; eligible: boolean };
type PointHealth = {
    eligibleForRetest?: boolean;
    eligible: boolean;
    blockers: string[];
    unknown: string[];
    qualification: string;
};
type Selection = {
    risks?: string[];
    candidate: number | null;
    confirmation: number[];
    plateauObserved: boolean;
    reason: string;
};
type Observation = {
    correct: number;
    failed: number;
    dropped: number;
    issues: string[];
    stage?: string;
    concurrency?: number;
    correctCompletedInWindowPerSecond?: number;
    durationMs?: number;
    diagnostics?: { phases?: Record<string, unknown>[] };
};
type MeasuredPoint = ThroughputPoint | { concurrency: number; goodput: number; observation: Observation };
type PointAnalysis = {
    health: PointHealth[];
    selection: Selection;
    confirmed: { concurrency: number; repeats: number; median: number; range: [number, number] }[];
    highest: number | null;
    peakConcurrency: number | null;
    recommendedConcurrency: number | null;
    recommendedGoodput: number | null;
};

function pointAnalysis(input: unknown[]): PointAnalysis[] {
    return JSON.parse(
        execFileSync(controllerPath, ["__throughput-analysis"], {
            encoding: "utf8",
            input: JSON.stringify(input),
            maxBuffer: Infinity,
        }),
    );
}

// Assess a completed stage as one batch, outside its measurement window.
export function assessThroughputCases(groups: Observation[][], settings?: ThroughputSettings, legacy = false) {
    return pointAnalysis(
        groups.map((rows) => ({
            rows: rows.map((r) => ({
                stage: r.stage,
                concurrency: r.concurrency,
                goodput: r.correctCompletedInWindowPerSecond,
                correct: r.correct,
                failed: r.failed,
                dropped: r.dropped,
                issues: r.issues,
                durationMs: r.durationMs,
                diagnostics: {
                    phases: r.diagnostics?.phases?.map((p) => ({
                        name: p.name,
                        sent: p.sent,
                        correct: p.correct,
                        failed: p.failed,
                        late: p.late,
                        outcomes: p.outcomes,
                        statusCounts: p.statusCounts,
                        resourceSignals: p.resourceSignals,
                    })),
                },
            })),
            settings: legacy ? { ...settings, legacy } : settings,
        })),
    );
}
export function assessThroughputRows(rows: Observation[], settings?: ThroughputSettings, legacy = false) {
    return assessThroughputCases([rows], settings, legacy)[0]!;
}
export function selectThroughputPoints(points: ThroughputPoint[], settings: ThroughputSettings) {
    return pointAnalysis([{ points, settings }])[0]!.selection;
}
type CostInput = {
    cases: number;
    settings: ThroughputSettings;
    graph?: boolean;
    preset?: string;
    customSettings?: boolean;
    calibrationOnly?: boolean;
    budgetMs?: number;
    budgetMode?: string;
    initializationBudgetMs?: number;
    drainMs?: number;
    requestTimeoutMs?: number;
};
export function planThroughputBudget(input: CostInput): {
    fixedWindowMs: number;
    defaultBudgetMs: number;
    budgetMs: number;
    conservativeBudgetMs: number;
    cleanupReserveMs: number;
} {
    const result = JSON.parse(
        execFileSync(controllerPath, ["__throughput-budget"], {
            encoding: "utf8",
            maxBuffer: 65536,
            input: JSON.stringify({
                ...input,
                budgetMs: input.budgetMs === undefined || Number.isSafeInteger(input.budgetMs) ? input.budgetMs : -1,
            }),
        }),
    );
    if (result.code) throw new BenchError(result.code, result.message);
    return result;
}
export function throughputFixedMs(cases: number, settings: ThroughputSettings) {
    // The duration preview is independent of whether a default whole-job budget fits.
    return planThroughputBudget({ cases, settings, budgetMs: 1000 }).fixedWindowMs;
}

export function httpPointHealth(row: Observation) {
    return assessThroughputRows([row]).health[0]!;
}

export type StageWindow = { concurrency: number[]; warmupMs: number; durationMs: number; repeats: number };

// Both tracks supply an adapter; sequence, selection and fresh confirmation windows stay shared.
export async function runThroughputSchedule<T>(
    cases: T[],
    settings: ThroughputSettings,
    adapter:
        | { measure(item: T): Promise<void> }
        | {
              explore(item: T, window: StageWindow): Promise<MeasuredPoint[]>;
              selected(item: T, selection: ReturnType<typeof selectThroughputPoints>): Promise<void>;
              confirm(item: T, concurrency: number[], window: StageWindow): Promise<MeasuredPoint[] | void>;
              completed(item: T, confirmed: boolean): Promise<void>;
          },
    preparation?: {
        track: Track;
        calibrationOnly: boolean;
        calibrate:
            | (() => Promise<void>)
            | {
                  check(): Promise<boolean>;
                  start(): Promise<void>;
                  probe(index: number): Promise<void>;
                  finish(): Promise<void>;
              };
        initialize(): Promise<void>;
    },
    exchange: ScheduleExchange = (plan, handle) => runNativeSchedule("__schedule", plan, handle),
) {
    return exchange(
        {
            ...settings,
            cases: cases.length,
            track: preparation?.track,
            calibrationOnly: preparation?.calibrationOnly,
            ownedCases: "measure" in adapter || undefined,
        },
        async (step) => {
            if (step.action === "initialize") {
                if (!preparation) throw new Error("Unexpected scheduler preparation action");
                await preparation.initialize();
                return {};
            }
            if (step.action.startsWith("calibration-")) {
                const calibration = preparation?.calibrate;
                if (!calibration) throw new Error("Unexpected scheduler preparation action");
                if (step.action === "calibration-check") {
                    if (typeof calibration === "function") {
                        await calibration();
                        return { ready: true };
                    }
                    return { ready: await calibration.check() };
                }
                if (typeof calibration === "function") throw new Error("Calibration already completed");
                switch (step.action) {
                    case "calibration-start":
                        await calibration.start();
                        break;
                    case "calibration-probe":
                        await calibration.probe(step.case);
                        break;
                    case "calibration-finish":
                        await calibration.finish();
                        break;
                    default:
                        throw new Error("Unknown calibration action");
                }
                return {};
            }
            if (!Number.isInteger(step.case) || step.case < 0 || step.case >= cases.length)
                throw new Error("Invalid scheduler case");
            const item = cases[step.case]!;
            if ("measure" in adapter) {
                if (step.action !== "measure") throw new Error("Unexpected measurement action");
                await adapter.measure(item);
                return {};
            }
            switch (step.action) {
                case "explore":
                    return adapter.explore(item, step.window);
                case "selected":
                    await adapter.selected(item, step.selection);
                    break;
                case "confirm":
                    return { points: (await adapter.confirm(item, step.window.concurrency, step.window)) ?? [] };
                case "completed":
                    await adapter.completed(item, step.confirmed ?? false);
                    break;
                default:
                    throw new Error("Unknown scheduler action");
            }
            return {};
        },
    );
}

export function describeHttpThroughput() {
    return {
        version: "0.2.1",
        track: "http",
        presets: throughputPresets,
        defaultStandardBudgetMs: 5400000,
        calibration: {
            caseIds: ["scalar-add", "rows-4096"],
            rates: [1000, 40],
            warmupMs: 10000,
            durationMs: 30000,
        },
        performanceAccepted: false,
    };
}
