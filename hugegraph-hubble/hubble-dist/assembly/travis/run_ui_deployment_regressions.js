#!/usr/bin/env node
/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */
'use strict';

const fs = require('fs');
const os = require('os');
const path = require('path');
const {spawnSync} = require('child_process');

const REQUIRED_CHECKS = Object.freeze([
    'authenticated login and GraphSpace/account visibility',
    'GraphSpace account lookup distinguishes missing accounts from request failures',
    'Dashboard opens from navigation and operations without a false popup failure',
    'clone graph schema without graph data',
    'import task selects file sources and submits Run Once',
    'profile displays stored remarks and saves a 30-day session',
    'late algorithm favorites keep the selected graph',
    'late query favorites keep the selected graph',
    'GraphSpace title date and header whitespace navigate exactly to selected space',
    'dense schema card keeps type names readable and opens the full schema',
    'schema list retries the same page and a failed save preserves the draft',
    'GraphSpace menu edit does not navigate and current quota is editable',
    'late GraphSpace details cannot overwrite a newly opened editor',
    'Graph context switches via actual header selectors',
    'partial import failure shows acknowledged writes and recovery guidance',
    'import task name validation follows the selected graph',
    'unloaded Vermeer statistics gives a scoped graph compute entry',
    'generated query editor keeps undo after failure and cancellation',
    'core query actions are usable at desktop and compact widths',
    'query and algorithm retain vertex labels when edge metadata fails',
    'canvas JSON upload targets the selected graph import endpoint',
    'late canvas upload cannot replace the newly selected graph result',
    'adjacent search ignores outdated edge schema and preserves LONG values',
    'Cypher preserves rows in the table and JSON and can recover from failure',
    'routine query limit is quiet canvas note without unknown totals',
    'truncation is compact with details on demand',
    'canvas filtering preserves edges between exact large vertex IDs',
    'async task ID remains visible in the selected graph and failure is actionable',
    'long async task selection and deletion use the exact Server ID',
    'PD unmapped metrics have localized three-node source diagnostics',
    'node details isolate same-tab navigation and retain only same-node stale data',
    'optional node diagnostics preserve access and search focus',
    'query and built-in algorithm statistics show measured zero without a zero denominator',
    'mobile operations preserves readable main tiers and Store-row compute access',
    '403 bursts revoke old permissions until the trailing context arrives',
    'anonymous GraphSpaces visible with account and mutation actions hidden',
    'advanced OLTP forms send the selected edge-step filters',
    'algorithm search waits for selected graph in authenticated and anonymous modes',
    'anonymous schema save shows one error for each 401 and preserves the draft',
    'algorithm forms preserve vertex IDs and validate a Computer query graph',
    'import write counts and datasource creator distinguish recorded and unknown values',
    'data-source deletion waits and preserves selection until success',
    'import history loads each server page and retries the selected page',
]);

function validateReport(report) {
    if (!report || typeof report !== 'object' || Array.isArray(report) || report.status !== 'passed') {
        throw new Error('Browser report must have status passed');
    }
    if (!Array.isArray(report.checks) || report.checks.length !== REQUIRED_CHECKS.length) {
        throw new Error(`Browser report must contain all ${REQUIRED_CHECKS.length} required checks`);
    }
    const names = new Set();
    for (const check of report.checks) {
        if (!check || !REQUIRED_CHECKS.includes(check.name) || names.has(check.name) || check.status !== 'passed') {
            throw new Error('Browser report checks must be known, unique and passed');
        }
        names.add(check.name);
    }
    for (const key of ['unexpectedApi', 'pageErrors']) {
        if (!Array.isArray(report[key]) || report[key].length !== 0) {
            throw new Error(`Browser report contains or omits ${key}`);
        }
    }
    if (report.failure !== undefined && report.failure !== null) {
        throw new Error('Browser report contains a failure');
    }
    return report;
}

const screenshotNames = new Set([
    'datasource-deletion-pending',
    'graphspace-authenticated', 'graphspace-edit', 'graph-context-switch',
    'account-missing-superadmin', 'account-missing-graphspace-admin',
    'dashboard-navigation', 'dashboard-overview', 'dashboard-unavailable',
    'import-failure-progress', 'dense-schema-card',
    'ingest-no-file-source', 'ingest-run-once-schedule',
    'import-history-page-2',
    'failure-schema-save-retry', 'schema-save-recovered',
    'graph-schema-clone-dialog', 'graph-schema-cloned', 'profile-session-units',
    'import-task-name-duplicate', 'import-task-name-unavailable', 'import-task-name-available',
    'vermeer-statistics-load-guidance',
    'async-task-exact-delete-retry',
    'query-routine-limit', 'query-truncated', 'query-preview-details',
    'cypher-record-graph', 'cypher-record-table', 'cypher-record-json', 'cypher-record-error',
    'query-empty-graph-limit', 'query-scalar-no-graph-notice',
    'oltp-template-step-filters',
    'algorithm-nearest-help', 'algorithm-query-graph-example', 'algorithm-restored-oltp-run',
    'query-core-1440', 'query-core-1024',
    'algorithm-favorite-scope', 'query-favorite-scope',
    'gremlin-parallel-schema-labels', 'algorithms-parallel-schema-labels',
    'query-editor-after-failure', 'query-editor-after-cancel',
    'async-task-submitted', 'async-task-result-limit', 'pd-unmapped-diagnostics',
    'canvas-large-id-filter', 'canvas-typed-id-filter',
    'operations-same-node-stale',
    'operations-mobile-320', 'operations-mobile-375',
    'adjacent-search-node', 'adjacent-search-invalid-long',
    'operations-mobile-compute-320', 'operations-mobile-compute-375',
    'graph-statistics-query', 'graph-statistics-oltp',
    'graphspace-anonymous', 'import-write-metrics', 'datasource-creator', 'failure',
].map(name => `${name}.png`));
screenshotNames.add('auth-revalidation-stale-context.png');
screenshotNames.add('auth-revalidation-restored-operations.png');
function main({outputDir, env = process.env, argv = process.argv.slice(2), spawn = spawnSync,
    log = console.error} = {}) {
    const output = outputDir || env.HUBBLE_UI_EVIDENCE_DIR ||
        fs.mkdtempSync(path.join(os.tmpdir(), 'hubble-deployment-ui-'));
    fs.mkdirSync(output, {recursive: true});
    fs.rmSync(path.join(output, 'parallel-schema-labels.aria.yml'), {force: true});
    const reportPath = path.join(output, 'browser-report.json');
    // A reused evidence directory must never make this invocation look successful.
    fs.rmSync(reportPath, {force: true});
    fs.rmSync(path.join(output, 'import-task-name-validation.aria.yml'), {force: true});
    for (const name of fs.readdirSync(output)) {
        if (screenshotNames.has(name) || /^failure-context-\d+-page-\d+\.png$/.test(name)) {
            fs.rmSync(path.join(output, name), {force: true});
        }
    }
    fs.rmSync(path.join(output, 'cypher-record-table.aria.yml'), {force: true});
    fs.rmSync(path.join(output, 'query-empty-graph-limit.aria.yml'), {force: true});
    const implementation = path.join(__dirname, 'run_ui_deployment_regressions_impl.js');
    let result;
    try {
        result = spawn(process.execPath, [implementation, ...argv], {
            cwd: process.cwd(), env: {...env, HUBBLE_UI_EVIDENCE_DIR: output}, stdio: 'inherit',
        });
    }
    catch (error) { result = {error, status: null}; }
    const missingReport = !fs.existsSync(reportPath);
    let report, failure;
    try {
        report = JSON.parse(fs.readFileSync(reportPath, 'utf8'));
        validateReport(report);
    }
    catch (error) { failure = error.message; }
    if (result.error || result.signal || result.status !== 0) {
        failure = result.error?.message || (result.signal ? `Runner terminated by signal ${result.signal}`
            : `Runner exited with status ${result.status ?? 'unknown'}`);
    }
    if (failure) {
        const processFailed = result.error || result.signal || result.status !== 0;
        const stage = missingReport ? 'runner_startup' : processFailed ? 'runner_process' : 'report_validation';
        const runnerFailure = {stage, message: failure,
            exitCode: result.status ?? null, ...(result.signal ? {signal: result.signal} : {})};
        report = {
            observedAt: new Date().toISOString(), browserVersion: null, timezone: 'Asia/Taipei',
            scope: 'Deployment regression runner failed to prove its required browser fixture checks',
            checks: [], unexpectedApi: [], pageErrors: [],
            ...(report && typeof report === 'object' && !Array.isArray(report) ? report : {}),
            status: 'failed', failure: report?.failure ?? runnerFailure, runnerFailure,
        };
        fs.writeFileSync(reportPath, JSON.stringify(report, null, 2) + '\n');
        log(`Deployment regression report rejected at ${reportPath}: ${failure}`);
    }
    return {exitCode: failure ? (Number.isInteger(result.status) && result.status > 0 ? result.status : 1) : 0,
        reportPath, report};
}

if (require.main === module) {
    try { process.exitCode = main().exitCode; }
    catch (error) { console.error(error.message); process.exitCode = 1; }
}
module.exports = {REQUIRED_CHECKS, validateReport, main};
