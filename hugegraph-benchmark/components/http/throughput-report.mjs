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

import { readFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { analyze } from "./analyzer.mjs";
import { buildView, comparisonAnalysis, writeBundle } from "./report-view.mjs";
import { assessThroughputRows, assessThroughputCases } from "../../dist/throughput.js";
import { valueDigest, json, digest } from "./common.mjs";
import { readTargetDiagnostics } from "./target-diagnostics.mjs";
import { controllerJson } from "../../dist/native-task-plan.js";
import { runNativeWorkflow, workflowFacts } from "../../dist/native-schedule.js";
import { nativeFileError } from "../../dist/io.js";
import { verifyProbe } from "./probe.mjs";
import {
    graphInitializationPolicy,
    legacyGraphInitializationPolicy,
    graphInitializationProfile,
} from "../../dist/graph.js";

export async function readGraphInitialization(directory, plan) {
    const policy =
        plan.targetInitialization?.policy === legacyGraphInitializationPolicy.policy
            ? legacyGraphInitializationPolicy
            : graphInitializationPolicy;
    const expectedPolicy = {
        ...policy,
        maxTraceBytes: Math.min(plan.settings.maxTraceBytes, policy.maxTraceBytes),
    };
    if (plan.track !== "graph" || valueDigest(plan.targetInitialization) !== valueDigest(expectedPolicy))
        throw new Error("Graph initialization policy differs");
    const root = join(directory, "initialization/evidence");
    const profile = await json(join(root, "profile.json"), 4194304);
    const expected = graphInitializationProfile(plan.profile, expectedPolicy.maxTraceBytes, policy);
    const identity = (p) => ({ ...p, target: { ...p.target, evidenceFiles: [] } });
    if (valueDigest(identity(profile)) !== valueDigest(identity(expected)))
        throw new Error("Initialization target, parameters or limits differ from frozen plan");
    try {
        const verified = await controllerJson(["__graph-probe-receipt", resolve(root)], {
            profile,
            policy: expectedPolicy,
        });
        if (verified) return verified;
    } catch (error) {
        if (error.code !== "ENOENT") throw error;
    }
    const proof = await verifyProbe(root, "preflight", profile);
    const cases = [];
    for (const [i, item] of profile.cases.entries()) {
        const id = `p${String(i + 1).padStart(4, "0")}`;
        const run = await json(join(root, `preflight/${id}.json`));
        const sample = JSON.parse((await readFile(join(root, `preflight/${id}.ndjson`), "utf8")).trim());
        cases.push({
            caseId: item.id,
            parameterIndex: 0,
            responseMs: sample.endMs - sample.sentMs,
            phaseElapsedMs: run.phases[0].elapsedMs,
            startedAt: run.startedAt,
            finishedAt: run.finishedAt,
        });
    }
    const legacy = policy === legacyGraphInitializationPolicy;
    return {
        ...expectedPolicy,
        status: "completed",
        evidenceVerified: true,
        ...(legacy
            ? { responseMs: cases[0].responseMs, phaseElapsedMs: cases[0].phaseElapsedMs }
            : { cases, requestElapsedMs: cases.reduce((sum, c) => sum + c.responseMs, 0) }),
        startedAt: cases[0].startedAt,
        finishedAt: cases.at(-1).finishedAt,
        rawProfileSha256: await digest(join(root, "profile.json")),
        traceBytes: proof.traceBytes,
        scope: legacy
            ? "One initialization response, checked against the independent reference; cost excluded from measured throughput/latency windows"
            : "One checked response per case, sequentially in one task without retries; per-case first-call costs excluded from measured throughput/latency windows",
        performanceAccepted: false,
    };
}

// Preserve V8 parser errors and uncommon JS representations in old archives.
async function readLegacyReportInput(directory) {
    const state = JSON.parse(await readFile(join(directory, "state.json"), "utf8"));
    const graph = state.track === "graph";
    if (
        state.kind !== (graph ? "graph-throughput-run" : "http-throughput-run") ||
        !["0.2.0", "0.2.1"].includes(state.version) ||
        !["http", "graph"].includes(state.track)
    )
        throw new Error("Not an HTTP throughput v0.2 attempt");
    const planRaw = await readFile(join(directory, "plan.json"));
    const { createHash } = await import("node:crypto");
    if (state.planSha256 !== createHash("sha256").update(planRaw).digest("hex"))
        throw new Error("Frozen plan digest changed");
    const plan = JSON.parse(planRaw);
    const scale = plan.profile.graph?.dataset.scaleFactor;
    if (graph && ![1, 10, 100].includes(scale)) throw new Error("Unknown graph dataset scale");
    const source = plan.profile.benchmark?.traversalSource;
    if (!graph && source !== plan.suite?.traversalSource) throw new Error("Frozen HTTP traversal source mismatch");
    const title = graph ? "图查询 SF" + scale : source ? "HTTP · " + source : "HTTP";
    for (const k of [
        "version",
        "track",
        "preset",
        "cases",
        "settings",
        "suite",
        "encoding",
        ...(graph ? ["graph", "parameterPools"] : []),
        ...(plan.targetInitialization ? ["targetInitialization"] : []),
    ])
        if (valueDigest(state[k]) !== valueDigest(plan[k])) throw new Error("State/plan mismatch: " + k);
    return { state, plan, title };
}

export async function reportThroughput(directory, out, options = {}) {
    if (
        typeof directory !== "string" ||
        typeof out !== "string" ||
        !options ||
        (options.targetDiagnostics && typeof options.targetDiagnostics !== "string")
    ) {
        const input = await readLegacyReportInput(directory);
        return reportLegacyThroughput(directory, out, options, input, (_index, path) => analyze(path));
    }
    const reply = await controllerJson(["__throughput-report-input"], { directory }, Infinity);
    if (reply.error?.file) throw nativeFileError(reply.error.file);
    if (reply.error) throw new Error(reply.error.message);
    return reportBoundThroughput(directory, out, options, reply.input ?? (await readLegacyReportInput(directory)));
}

// Exceptional v0.2 JS values retain their published diagnostics. The reader
// memoizes each stage so switching representations never reads an attempt twice.
async function replayLegacyStages(directory, { state, plan, title }, read) {
    const graph = state.track === "graph";
    const inputs = [],
        evidenceIssues = [],
        derivedSelections = new Map();
    const labels = new Set();
    for (const [index, stage] of state.stages.entries()) {
        if (stage.stage === "calibration") continue;
        if (!stage.rawDirectory) {
            evidenceIssues.push({ stage: stage.label, reason: "not-dispatched" });
            continue;
        }
        try {
            const allowed = state.cases.some(
                (id) => stage.label === "explore-" + id || stage.label === "confirm-" + id,
            );
            if (!allowed) throw new Error("Unexpected stage path");
            // Attempt layout is fixed; an archived run can be relocated without editing frozen inputs.
            const analysis = await read(index, join(directory, stage.label, "evidence"));
            if (
                analysis.profile.endpoint !== plan.profile.endpoint ||
                analysis.profile.responseEncoding !== plan.encoding ||
                valueDigest({ ...analysis.profile.target, evidenceFiles: [] }) !==
                    valueDigest({ ...plan.profile.target, evidenceFiles: [] })
            )
                throw new Error("Raw target identity differs from frozen plan");
            const p = analysis.profile;
            if (!graph && p.benchmark?.traversalSource !== plan.profile.benchmark?.traversalSource)
                throw new Error("Raw traversal source differs from frozen plan");
            if (p.cases.length !== 1 || !state.cases.includes(p.cases[0].id)) throw new Error("Unexpected raw case");
            const id = p.cases[0].id;
            if (
                graph &&
                (valueDigest(p.graph) !== valueDigest(plan.profile.graph) ||
                    valueDigest(p.cases[0]) !== valueDigest(plan.profile.cases.find((c) => c.id === id)))
            )
                throw new Error("Graph dataset/reference/parameter pool differs");
            if (labels.has(stage.label)) throw new Error("Duplicate stage");
            labels.add(stage.label);
            const exploration = stage.stage === "exploration";
            if (
                !["exploration", "confirmation"].includes(stage.stage) ||
                stage.label !== (exploration ? "explore-" : "confirm-") + id
            )
                throw new Error("Stage identity mismatch");
            const s = plan.settings,
                selection = derivedSelections.get(id);
            const concurrency = exploration ? s.concurrency : selection?.confirmation;
            if (
                !concurrency ||
                valueDigest(p.loads) !==
                    valueDigest(concurrency.map((n) => ({ id: "c" + n, model: "closed", concurrency: n }))) ||
                p.warmupMs !== (exploration ? s.exploreWarmupMs : s.confirmWarmupMs) ||
                p.durationMs !== (exploration ? s.exploreDurationMs : s.confirmDurationMs) ||
                p.repeats !== (exploration ? 1 : s.confirmRepeats)
            )
                throw new Error("Raw scheduling differs from declared protocol");
            if (exploration)
                derivedSelections.set(id, assessThroughputRows(analysis.runs, s, state.version === "0.2.0").selection);
            // Exploration/confirmation have different windows; keep stage metadata without inventing missing variants.
            inputs.push({
                id: "stage-" + index,
                group: "measurement",
                label: title + "测量",
                stage: stage.stage,
                analysis,
            });
        } catch (e) {
            evidenceIssues.push({ stage: stage.label, reason: String(e) });
        }
    }
    const caseRows = state.cases.map((caseId) =>
        inputs.flatMap((i) =>
            i.analysis.runs.filter((r) => r.caseId === caseId).map((r) => ({ stage: i.stage, ...r })),
        ),
    );
    const assessments = assessThroughputCases(caseRows, state.settings, state.version === "0.2.0");
    const derivedIncomplete = state.calibrationOnly
        ? []
        : state.cases.flatMap((id, index) => {
              const explore = inputs.find((i) => i.stage === "exploration" && i.analysis.profile.cases[0].id === id);
              const confirm = inputs.find((i) => i.stage === "confirmation" && i.analysis.profile.cases[0].id === id);
              return !explore ||
                  !confirm ||
                  explore.analysis.verdict === "partial" ||
                  confirm.analysis.verdict === "partial" ||
                  assessments[index].confirmed.length === 0
                  ? [{ caseId: id, stage: !explore ? "exploration" : "confirmation" }]
                  : [];
          });
    const cases = state.cases.map((caseId, index) => {
        const rows = caseRows[index],
            assessment = assessments[index];
        return {
            caseId,
            selection: derivedSelections.get(caseId) ?? null,
            calibrationCoverage: rows.map((r, index) => ({
                stage: r.stage,
                loadId: r.loadId,
                repeat: r.repeat,
                status:
                    state.calibration?.status === "passed" &&
                    state.calibration.records.some(
                        (c) =>
                            c.caseId === caseId &&
                            c.rate >= r.correctCompletedInWindowPerSecond &&
                            (!graph ||
                                (Number.isFinite(c.maxDecodedBytes) && c.maxDecodedBytes >= r.decodedBodyBytes?.max)),
                    )
                        ? "within-representative-rate-shape"
                        : "outside-or-limited-representative-check",
                pointHealth: assessment.health[index],
            })),
            rows,
            confirmed: assessment.confirmed,
            highestObservedConfirmedGoodput: assessment.highest,
            peakConcurrency: assessment.peakConcurrency,
            recommendedConcurrency: assessment.recommendedConcurrency,
            recommendedGoodput: assessment.recommendedGoodput,
            qualification: "descriptive-only",
            environment: "measurement-window-GC/swap-evidence-not-attached",
        };
    });
    const stages = state.stages.map((s) => {
        const { rows, ...rest } = s;
        return rest;
    });
    return { inputs, issues: evidenceIssues, stages, cases, incomplete: derivedIncomplete };
}

async function archiveDiagnostics(inputs, options, state) {
    return options.targetDiagnostics
        ? await readTargetDiagnostics(
              options.targetDiagnostics,
              state.planSha256,
              inputs.flatMap((input) =>
                  input.analysis.runs.flatMap((row) =>
                      (row.phaseClock?.phases ?? []).flatMap((phase) => {
                          const durationMs =
                              phase.name === "measurement"
                                  ? input.analysis.profile.durationMs
                                  : phase.name === "warmup"
                                    ? input.analysis.profile.warmupMs
                                    : 0;
                          return durationMs > 0
                              ? [
                                    {
                                        id: row.id,
                                        caseId: row.caseId,
                                        stage: input.stage,
                                        loadId: row.loadId,
                                        repeat: row.repeat,
                                        startedAt: row.diagnostics?.startedAt,
                                        durationMs,
                                        phase,
                                    },
                                ]
                              : [];
                      }),
                  ),
              ),
          )
        : null;
}

async function reportVisuals(inputs, options, { state, title }) {
    const diagnostics = await archiveDiagnostics(inputs, options, state);
    const view = inputs.length
        ? await buildView(inputs, { title: `${title} ${state.preset} / closed-loop v0.2`, baseline: inputs[0]?.group })
        : null;
    return { diagnostics, view };
}

export function reportEvidenceSource(directory, out, options, input) {
    const readings = new Map();
    function read(index, path) {
        if (!readings.has(index)) readings.set(index, analyze(path));
        return readings.get(index);
    }
    const { plan, state, title } = input;
    const facts = workflowFacts(async (step) => {
        switch (step.action) {
            case "analyze": {
                try {
                    return { analysis: comparisonAnalysis(await read(step.index, step.directory)) };
                } catch (e) {
                    return { issue: String(e) };
                }
            }
            case "initialization":
                try {
                    return { receipt: await readGraphInitialization(directory, plan) };
                } catch (e) {
                    return { issue: String(e) };
                }
            case "target-diagnostics": {
                const diagnostics = await readTargetDiagnostics(
                    options.targetDiagnostics,
                    state.planSha256,
                    step.windows,
                );
                return {
                    ...(diagnostics
                        ? {
                              targetDiagnostics: {
                                  ...diagnostics.summary,
                                  archive: "target-diagnostics/manifest.json",
                              },
                              attachments: diagnostics.files.map(({ path, raw }) => ({
                                  path,
                                  bytes: raw.toString("base64"),
                              })),
                          }
                        : {}),
                };
            }
            case "legacy-report":
                return reportLegacyThroughput(directory, out, options, input, read);
            default:
                throw new Error("Unknown throughput report source request");
        }
    }, "INTERNAL_ERROR");
    return { read, facts };
}

async function reportBoundThroughput(directory, out, options, input) {
    const source = reportEvidenceSource(directory, out, options, input);
    const result = await runNativeWorkflow(
        "__throughput-report-sdk",
        { directory, out, diagnostics: options.targetDiagnostics, input },
        source.facts,
    );
    if (result.diagnosticError) {
        if (result.diagnosticError.file) throw nativeFileError(result.diagnosticError.file);
        throw new Error(result.diagnosticError.message);
    }
    if (result.error)
        throw Object.assign(new Error(result.error.message), {
            code: result.error.code,
            ...(result.error.details ? { details: result.error.details } : {}),
        });
    if (result.compatible === false) return reportLegacyThroughput(directory, out, options, input, source.read);
    return result;
}

async function reportLegacyThroughput(directory, out, options, { state, plan, title }, read) {
    const graph = state.track === "graph";
    const evidenceIssues = [];
    let initialization;
    if (plan.targetInitialization) {
        try {
            initialization = await readGraphInitialization(directory, plan);
            if (state.initialization?.status !== "completed") throw new Error("Initialization did not complete");
            initialization.controllerElapsedMs = state.initialization.controllerElapsedMs;
        } catch (e) {
            initialization = { ...state.initialization, status: "failed", evidenceVerified: false, error: String(e) };
            evidenceIssues.push({ stage: "initialization", reason: String(e) });
        }
    }
    const replay = await replayLegacyStages(directory, { state, plan, title }, read);
    const { inputs, incomplete: derivedIncomplete } = replay;
    evidenceIssues.push(...replay.issues);
    const { view, diagnostics } = await reportVisuals(inputs, options, { state, plan, title });
    const result = {
        ...state,
        ...(plan.targetInitialization ? { initialization } : {}),
        evidenceIssues,
        stages: replay.stages,
        status:
            state.status === "completed" && !evidenceIssues.length && !derivedIncomplete.length
                ? "completed"
                : "partial",
        derivedIncomplete,
        cases: replay.cases,
        ...(graph
            ? {
                  datasetVerification: "reference-declared-target-not-verified-by-this-entry",
                  propertyValidation:
                      "point identity and label; complete vertex properties are decoded but not independently compared",
                  referenceScope:
                      "Person/knows projection with independent answers; target import coverage is reported separately from content verification",
              }
            : {}),
        ...(diagnostics
            ? { targetDiagnostics: { ...diagnostics.summary, archive: "target-diagnostics/manifest.json" } }
            : {}),
        performanceAccepted: false,
    };
    await writeBundle(out, view, result, {
        title,
        includeInitialization: Boolean(plan.targetInitialization),
        requestTimeoutMs: plan.profile.requestTimeoutMs,
        imported: plan.profile.graph?.imported,
        ...(graph
            ? {
                  graphCoverage: {
                      graph: plan.profile.graph,
                      pools: result.cases.map((c) => ({
                          caseId: c.caseId,
                          windows: c.rows.map(({ stage, loadId, repeat, parameters }) => ({
                              stage,
                              loadId,
                              repeat,
                              ...parameters,
                          })),
                      })),
                  },
              }
            : {}),
        attachments: diagnostics?.files.map(({ path, raw }) => ({ path, bytes: raw.toString("base64") })),
    });
    return {
        status: result.status,
        reportJson: resolve(out, "report.json"),
        reportHtml: resolve(out, "report.html"),
        performanceAccepted: false,
    };
}
