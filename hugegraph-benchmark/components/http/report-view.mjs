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

import { resolve } from "node:path";
import { execFileSync } from "node:child_process";
import { runNativeSchedule } from "../../dist/native-schedule.js";
import { controllerPath } from "../../dist/native-controller.js";
import comparisonContract from "../controller-go/comparison-contract.json" with { type: "json" };
import { controllerJson } from "../../dist/native-task-plan.js";
import { buildInfo } from "./build-info.mjs";

// Retain the synchronous metric accessor for existing module consumers.
const readMetric = [
    (r) => r.correctCompletedInWindowPerSecond,
    (r) => r.correctResponseMs.p50,
    (r) => r.correctResponseMs.p95,
    (r) => (r.correctResponseMs.count >= 1000 ? r.correctResponseMs.p99 : null),
    (r) => (r.sent ? (100 * r.failed) / r.sent : null),
    (r) => (r.scheduled ? (100 * r.dropped) / r.scheduled : null),
    (r) => (r.scheduled ? (100 * r.late) / r.scheduled : null),
    (r) => r.validationMs.p50,
];
export const METRICS = comparisonContract.metrics.map((m, i) => ({ ...m, value: readMetric[i] }));
export const escape = (x) =>
    String(x ?? "—").replace(
        /[&<>"']/g,
        (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c],
    );
// Date.parse also accepts historical, host-specific timestamp spellings.
// Send clock readings only when an operator supplied timed annotations.
export function annotationClocks(inputs, events) {
    if (!events?.some((e) => e.startUtc)) return undefined;
    const clocks = new Map();
    const read = (value) => {
        if (value !== undefined) clocks.set(JSON.stringify(value), Date.parse(value));
    };
    for (const event of events) {
        read(event.startUtc);
        read(event.endUtc);
    }
    for (const { analysis } of inputs)
        for (const row of analysis.runs) {
            read(row.diagnostics?.startedAt);
            read(row.diagnostics?.finishedAt);
        }
    return Object.fromEntries(clocks);
}
export function comparisonAnalysis({
    profile,
    runs,
    timing,
    rawManifestSha256,
    target,
    gates,
    verdict,
    benchmark,
    execution,
}) {
    return { profile, runs, timing, rawManifestSha256, target, gates, verdict, benchmark, execution };
}
export async function buildView(inputs, { baseline, title, events, changedFactors } = {}) {
    const reply = await controllerJson(
        ["__comparison-view"],
        {
            inputs: inputs.map(({ id, group, label, round, windows, analysis }) => ({
                id,
                group,
                label,
                round,
                windows,
                analysis: comparisonAnalysis(analysis),
            })),
            options: { baseline, title, events, changedFactors },
            clocks: annotationClocks(inputs, events),
            reporter: await buildInfo(),
        },
        Infinity,
    );
    return checkedReport(reply).view;
}
function renderNative(command, request) {
    return JSON.parse(
        execFileSync(controllerPath, [command], {
            input: JSON.stringify(request),
            encoding: "utf8",
            maxBuffer: Infinity,
        }),
    );
}
export function barSvg(view, cell, metric, baseline = null) {
    return renderNative("__comparison-bar", { groups: view.groups, cell, metric, baseline });
}
function checkedView(view) {
    // Check the declared limits before serializing potentially large run details.
    const { maxCells, maxRuns, maxWindows, maxCharts } = comparisonContract;
    const bars = METRICS.length * (view.groups.length > 1 ? 1 + view.groups.length : 1);
    let charts = view.cells.length * (1 + bars),
        runs = 0,
        windows = 0;
    for (const c of view.cells)
        for (const g of c.groups) {
            runs += g.runs.length;
            for (const r of g.runs)
                for (const p of r.windows ?? []) {
                    charts++;
                    windows += p.windows.length;
                }
        }
    if (view.cells.length > maxCells || runs > maxRuns || windows > maxWindows || charts > maxCharts)
        throw Object.assign(
            new Error(
                `Report exceeds ${maxCells} cells, ${maxRuns} runs, ${maxWindows} windows or ${maxCharts} charts; split inputs`,
            ),
            { code: "REPORT_TOO_LARGE" },
        );
    return view;
}
export function bundleRequest(view) {
    checkedView(view);
    const cells = view.cells.map(({ caseId, loadId, config }) => ({ caseId, loadId, config }));
    return { view, curves: renderNative("__comparison-curves", cells) };
}
function checkedReport(reply) {
    if (reply.error)
        throw Object.assign(new Error(reply.error.message), {
            code: reply.error.code,
            ...(reply.error.details ? { details: reply.error.details } : {}),
        });
    return reply;
}
export function renderBundle(view) {
    return new Map(checkedReport(renderNative("__comparison-bundle", { view: checkedView(view) })).files);
}
export function singleReport(analysis, view) {
    return {
        ...analysis,
        reportVersion: 2,
        reporter: view.reporter,
        annotations: view.events,
        reportDefinitions: view.definitions,
    };
}
export async function writeBundle(output, view, report = view, throughput) {
    const reply = await runNativeSchedule(
        "__comparison-publish",
        {
            ...(view ? { view: checkedView(view) } : {}),
            throughput,
            directory: resolve(output),
            ...(report === view ? {} : { report }),
        },
        async (step) => {
            if (step.action !== "publish") throw new Error("Unexpected comparison report action");
            return { publish: true };
        },
    );
    return checkedReport(reply).data;
}
