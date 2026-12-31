/* Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
 * See the NOTICE file distributed with this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License. You may obtain a copy of the License at
 * http://www.apache.org/licenses/LICENSE-2.0
 * Unless required by applicable law or agreed to in writing, software distributed under the License is
 * distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and limitations under the License.
 */
import assert from "node:assert/strict";
import test from "node:test";
import { runThroughputSchedule, throughputPresets } from "../dist/throughput.js";

test("native scheduler preserves adapter order, partial cases and the original failure", async () => {
    const calls = [];
    const failure = new Error("child timeout");
    const settings = {
        ...throughputPresets.standard,
        concurrency: [1, 4],
        exploreWarmupMs: 7,
        exploreDurationMs: 113,
        confirmWarmupMs: 13,
        confirmDurationMs: 221,
        confirmRepeats: 2,
    };
    const adapter = {
        async explore(id, window) {
            assert.deepEqual(window, { concurrency: [1, 4], warmupMs: 7, durationMs: 113, repeats: 1 });
            calls.push(["explore", id]);
            return id === 1
                ? []
                : [
                      { concurrency: 1, goodput: 95, eligible: true },
                      { concurrency: 4, goodput: 100, eligible: true },
                  ];
        },
        async selected(id, selection) {
            calls.push(["selected", id, selection.confirmation]);
        },
        async confirm(id, loads, window) {
            assert.deepEqual(window, { concurrency: [4, 1], warmupMs: 13, durationMs: 221, repeats: 2 });
            calls.push(["confirm", id, loads]);
            throw failure;
        },
        async completed(id, confirmed) {
            calls.push(["completed", id, confirmed]);
        },
    };
    await assert.rejects(runThroughputSchedule([1, 2, 3], settings, adapter), (err) => err === failure);
    assert.deepEqual(calls, [
        ["explore", 1],
        ["selected", 1, []],
        ["completed", 1, false],
        ["explore", 2],
        ["selected", 2, [4, 1]],
        ["confirm", 2, [4, 1]],
    ]);
});

test("confirmation needs healthy repeats at one selected load", async () => {
    const ok = { concurrency: 1, goodput: 10, eligible: true };
    const wrong = { ...ok, observation: { correct: 9, failed: 1, issues: [] } };
    const other = { ...ok, concurrency: 2 };
    const results = [];
    await runThroughputSchedule(
        [[ok, wrong], [ok], [other, other], [ok, ok], undefined],
        { ...throughputPresets.quick, confirmRepeats: 2 },
        {
            explore: async () => [ok],
            selected: async () => {},
            confirm: async (rows) => rows,
            completed: async (_, confirmed) => results.push(confirmed),
        },
    );
    assert.deepEqual(results, [false, false, false, true, false]);
});

test("native workflow admits target calls only after calibration and graph initialization", async () => {
    const cases = ["one"];
    for (const scenario of [
        { track: "http", calibrationOnly: true, expected: ["calibrate"] },
        { track: "graph", calibrationOnly: true, expected: ["calibrate"] },
        { track: "http", expected: ["calibrate", "explore", "selected", "completed"] },
        { track: "graph", expected: ["calibrate", "initialize", "explore", "selected", "completed"] },
        { track: "graph", fail: "calibrate", expected: ["calibrate"] },
        { track: "graph", fail: "initialize", expected: ["calibrate", "initialize"] },
    ]) {
        const calls = [];
        const failure = new Error("preparation interrupted");
        const record = (action) => {
            calls.push(action);
            if (action === scenario.fail) throw failure;
        };
        const adapter = {
            explore: async () => {
                record("explore");
                return [];
            },
            selected: async () => record("selected"),
            confirm: async () => record("confirm"),
            completed: async () => record("completed"),
        };
        const run = runThroughputSchedule(cases, throughputPresets.quick, adapter, {
            track: scenario.track,
            calibrationOnly: Boolean(scenario.calibrationOnly),
            calibrate: async () => record("calibrate"),
            initialize: async () => record("initialize"),
        });
        if (scenario.fail) await assert.rejects(run, (error) => error === failure);
        else await run;
        assert.deepEqual(calls, scenario.expected, JSON.stringify(scenario));
    }
});

test("the native scheduler selects live measurements from correctness, drops and issues", async () => {
    const rows = [
        {
            concurrency: 1,
            goodput: 100,
            eligible: true,
            observation: { correct: 99, failed: 1, dropped: 0, issues: [] },
        },
        {
            concurrency: 2,
            goodput: 30,
            observation: {
                correct: 30,
                failed: 0,
                dropped: 0,
                issues: ["measurement:go-resource-isolation-unverified"],
            },
        },
        { concurrency: 3, goodput: 200, observation: { correct: 200, failed: 0, dropped: 1, issues: [] } },
    ];
    let selection, confirmed;
    await runThroughputSchedule(
        ["case"],
        { ...throughputPresets.quick, confirmNeighbors: false },
        {
            explore: async () => rows,
            selected: async (_, s) => {
                selection = s;
            },
            confirm: async (_, loads) => {
                confirmed = loads;
            },
            completed: async () => {},
        },
    );
    assert.equal(selection.candidate, 2);
    assert.deepEqual(confirmed, [2]);
});

test("Go reuses a verified calibration or runs both probes before publishing and initializing the graph", async () => {
    const fresh = ["check", "start", "probe-0", "probe-1", "publish", "initialize"];
    for (const { cached, failAt, expected } of [
        { cached: true, expected: ["check", "initialize"] },
        { cached: false, expected: fresh },
        { failAt: "probe-0", expected: fresh.slice(0, 3) },
        { failAt: "probe-1", expected: fresh.slice(0, 4) },
        { failAt: "publish", expected: fresh.slice(0, 5) },
    ]) {
        const calls = [],
            failure = Error("calibration component stopped");
        const record = (name) => {
            calls.push(name);
            if (name === failAt) throw failure;
        };
        const done = runThroughputSchedule(
            [],
            throughputPresets.quick,
            {},
            {
                track: "graph",
                calibrationOnly: false,
                calibrate: {
                    check: async () => {
                        record("check");
                        return cached === true;
                    },
                    start: async () => record("start"),
                    probe: async (i) => record("probe-" + i),
                    finish: async () => record("publish"),
                },
                initialize: async () => record("initialize"),
            },
        );
        if (failAt) await assert.rejects(done, (e) => e === failure);
        else await done;
        assert.deepEqual(calls, expected);
    }
});

test("HTTP and graph can retest a lightly rejected peak without accepting another rejection", async () => {
    const clean = { concurrency: 1, goodput: 140, eligible: true };
    const risk = {
        concurrency: 2,
        goodput: 205.7,
        observation: {
            correct: 73,
            failed: 1,
            dropped: 0,
            issues: ["measurement:request-errors-or-wrong-answers"],
            diagnostics: {
                phases: [
                    {
                        name: "measurement",
                        correct: 73,
                        failed: 1,
                        sent: 74,
                        outcomes: { "http-status": 1 },
                        statusCounts: { 200: 73, 503: 1 },
                    },
                ],
            },
        },
    };
    for (const track of ["http", "graph"]) {
        const confirmed = [];
        await runThroughputSchedule(
            ["rejected", "clean"],
            { ...throughputPresets.quick, concurrency: [1, 2] },
            {
                explore: async () => [clean, risk],
                selected: async (_, s) => {
                    assert.deepEqual(s.confirmation, [2]);
                    assert.deepEqual(s.risks, ["measurement:http-rejections"]);
                },
                confirm: async (id) => (id === "rejected" ? [risk] : [{ ...clean, concurrency: 2, goodput: 262.2 }]),
                completed: async (_, ok) => confirmed.push(ok),
            },
            { track, calibrationOnly: false, calibrate: async () => {}, initialize: async () => {} },
        );
        assert.deepEqual(confirmed, [false, true]);
    }
});
