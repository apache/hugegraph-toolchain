#!/usr/bin/env node
/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */
'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {loadPlaywright, chromiumExecutablePath} = require('./run_ui_browser_smoke');
const {assertNoHorizontalOverflow} = require('./ui_usability');

const base = (process.env.HUBBLE_URL || 'http://127.0.0.1:3000').replace(/\/+$/, '');
const output = process.env.HUBBLE_UI_EVIDENCE_DIR || '/tmp/hubble-vermeer-concurrent-preview';
const reportPath = path.join(output, 'vermeer-concurrent-preview-report.json');
const checkName = 'concurrent Vermeer submissions retain both compact connected previews';
const previewNames = new Map([
    [-901, 'page'], [-902, 'degree'], [-911, 'earlier'], [-912, 'newer'],
    [-921, 'restored-first'], [-922, 'restored-latest'], [-923, 'restored-wcc'],
]);
const checks = [];
const unexpected = new Set();
const pageErrors = [];
let failure = null;

const deferred = () => {
    let resolve;
    const promise = new Promise(done => { resolve = done; });
    return {promise, resolve};
};

const task = (id, algorithm) => ({
    id,
    task_name: algorithm,
    task_type: 'vermeer-task:compute',
    task_status: 'success',
    task_create: 1792757451000,
    task_update: 1792757452000,
});

async function main() {
    fs.mkdirSync(output, {recursive: true});
    const firstStarted = deferred();
    const firstRelease = deferred();
    const oldSameAlgorithmRelease = deferred();
    const mixedReleases = new Map([[-921, deferred()], [-922, deferred()], [-923, deferred()]]);
    const state = {
        submissions: [],
        statusReads: [],
        previewReads: [],
    };
    const {chromium} = await loadPlaywright();
    const browser = await chromium.launch({
        headless: true,
        executablePath: chromiumExecutablePath(),
        args: ['--no-sandbox'],
    });
    try {
        const context = await browser.newContext({viewport: {width: 1440, height: 1000}});
        await context.addInitScript(() => localStorage.setItem('languageType', 'zh-CN'));
        await context.route('**/api/v*/**', async route => {
            const request = route.request();
            const url = new URL(request.url());
            const pathname = url.pathname.replace(/^\/api\/v[\d.]+/, '');
            const method = request.method();
            let data;
            if (pathname === '/config') {
                data = {pd_enabled: true, auth_enabled: false, server_capabilities_verified: true,
                    graph_create_enabled: true, cypher_enabled: false};
            } else if (pathname === '/auth/context') {
                data = {mode: 'NON_AUTH', role: 'ANONYMOUS', capabilities: ['graphspaces_read'],
                    actions: {graphspaces: ['read']}, scopes: {all_graphspaces: true}};
            } else if (pathname === '/auth/status') {
                data = {};
            } else if (pathname === '/graphspaces/list') {
                data = {graphspaces: ['DEFAULT']};
            } else if (pathname === '/graphspaces') {
                data = {records: [{name: 'DEFAULT', nickname: '默认图空间'}], total: 1,
                    current: 1, size: 100, pages: 1};
            } else if (pathname === '/graphspaces/DEFAULT') {
                data = {name: 'DEFAULT', nickname: '默认图空间'};
            } else if (pathname === '/graphspaces/DEFAULT/graphs') {
                data = {records: [{name: 'hugegraph', nickname: '并发预览图', status: 'loaded'}],
                    total: 1, current: 1, size: 100, pages: 1,
                    selected: {name: 'hugegraph', nickname: '并发预览图', status: 'loaded'}};
            } else if (pathname.endsWith('/graph_read_mode')) {
                data = {status: '1'};
            } else if (pathname === '/vermeer') {
                data = {enable: true, retryable: false, statistics_available: true};
            } else if (pathname.endsWith('/text2gql/config')) {
                data = {available: false, custom_available: true, reason: 'not_configured'};
            } else if (pathname.endsWith('/schema/vertexlabels')) {
                data = {records: [{name: 'person', properties: ['name']}]};
            } else if (pathname.endsWith('/schema/edgelabels') || pathname.endsWith('/schema/propertykeys')) {
                data = {records: []};
            } else if (pathname.endsWith('/execute-histories') || pathname.endsWith('/gremlin-collections')) {
                data = {records: [], total: 0};
            } else if (pathname.endsWith('/gremlin-query') && method === 'GET') {
                data = {vertexcount: 1200, edgecount: 2400};
            } else if (pathname.endsWith('/get')) {
                data = {name: 'hugegraph', nickname: '并发预览图', status: 'loaded'};
            } else if (pathname.endsWith('/algorithms/vermeer') && method === 'POST') {
                const body = request.postDataJSON();
                const index = state.submissions.length;
                const id = [...previewNames.keys()][index];
                assert(id, 'Unexpected Vermeer submission');
                state.submissions.push({id, body});
                if (index === 0) {
                    firstStarted.resolve();
                    await firstRelease.promise;
                }
                if (index === 2) await oldSameAlgorithmRelease.promise;
                if (mixedReleases.has(id)) await mixedReleases.get(id).promise;
                data = {task_id: id};
            } else if (pathname.endsWith('/async-tasks/ids') && method === 'GET') {
                const id = Number(url.searchParams.get('ids'));
                state.statusReads.push(id);
                const algorithm = id === -902 ? 'Degree Centrality' : id === -923
                    ? 'Weakly Connected Component' : 'PageRank';
                data = previewNames.has(id) ? [task(id, algorithm)] : [];
            } else if (/\/async-tasks\/-9[012][123]\/preview-edges$/.test(pathname) && method === 'GET') {
                const id = Number(pathname.match(/\/async-tasks\/(-\d+)\/preview-edges$/)[1]);
                const limit = Number(url.searchParams.get('limit'));
                state.previewReads.push({id, limit});
                const prefix = previewNames.get(id);
                const values = id === -902 ? ['0.80', '0.55'] : ['0.42', '0.18'];
                data = {
                    result_status: 'available',
                    vertices: [{ID: `${prefix}-a`, Value: values[0]},
                        {ID: `${prefix}-b`, Value: values[1]}],
                    edges: [{source: `${prefix}-a`, target: `${prefix}-b`}],
                    edges_status: 'available',
                    scanned: 2,
                    truncated: false,
                    cursor: 2,
                    has_more: false,
                };
            } else if (pathname.endsWith('/async-tasks') && method === 'GET') {
                data = {records: [], total: 0, current: 1, size: 10, pages: 0};
            } else {
                unexpected.add(`${method} ${pathname}${url.search}`);
                await route.fulfill({status: 404, contentType: 'application/json',
                    body: JSON.stringify({status: 404, message: 'Unexpected concurrent-preview fixture request'})});
                return;
            }
            await route.fulfill({status: 200, contentType: 'application/json',
                body: JSON.stringify({status: 200, data})});
        });

        const page = await context.newPage();
        page.on('pageerror', error => pageErrors.push(error.message));
        page.setDefaultTimeout(15000);
        try {
            await page.goto(`${base}/algorithms/DEFAULT/hugegraph`);
            await page.getByRole('tab', {name: 'OLAP 全图计算', exact: true}).click();
            await page.getByText('通过 Vermeer 执行；图已加载，可运行下方算法', {exact: true}).waitFor();

            const search = page.getByPlaceholder('算法查询', {exact: true});
            await search.fill('PageRank');
            const pageRank = page.locator('.ant-collapse-item').filter({
                has: page.getByRole('link', {name: /^PageRank /}),
            });
            await pageRank.waitFor();
            await pageRank.locator('.ant-collapse-header button.ant-btn-primary').click();
            let startTimer;
            await Promise.race([
                firstStarted.promise,
                new Promise((_, reject) => {
                    startTimer = setTimeout(
                        () => reject(new Error('First Vermeer submission was not observed')), 15000);
                }),
            ]).finally(() => clearTimeout(startTimer));

            await search.fill('Degree Centrality');
            const degree = page.locator('.ant-collapse-item').filter({
                has: page.getByRole('link', {name: /^Degree Centrality /}),
            });
            await degree.waitFor();
            await degree.locator('.ant-collapse-header button.ant-btn-primary').click();
            await page.getByTitle('degree-a · 0.80', {exact: true}).waitFor();
            assert.equal(state.submissions.length, 2);
            assert.equal(state.submissions[0].body.params['compute.algorithm'], 'pagerank');
            assert.equal(state.submissions[1].body.params['compute.algorithm'], 'degree');

            firstRelease.resolve();
            await page.getByTitle('page-a · 0.42', {exact: true}).waitFor();
            const taskSelect = page.locator('.ant-select').filter({hasText: 'PageRank · 901'}).last();
            await taskSelect.waitFor();
            await taskSelect.click();
            const older = page.getByRole('option', {name: 'Degree Centrality · 902', exact: true});
            await older.waitFor();
            await older.click();
            await page.getByTitle('degree-a · 0.80', {exact: true}).waitFor();
            const detail = page.getByRole('link', {name: '查看任务详情', exact: true});
            assert.match(await detail.getAttribute('href'), /[?&]taskId=-902(?:&|$)/);

            assert.deepEqual(new Set(state.statusReads), new Set([-901, -902]));
            assert.deepEqual(new Set(state.previewReads.map(read => read.id)), new Set([-901, -902]));
            assert(state.previewReads.every(read => read.limit === 12),
                `Expected compact limit 12, got ${JSON.stringify(state.previewReads)}`);
            await page.screenshot({path: path.join(output, 'vermeer-concurrent-preview-desktop.png'),
                fullPage: true, animations: 'disabled'});

            await page.setViewportSize({width: 390, height: 844});
            await assertNoHorizontalOverflow(page);
            assert(await page.getByTitle('degree-a · 0.80', {exact: true}).isVisible());
            await page.screenshot({path: path.join(output, 'vermeer-concurrent-preview-narrow.png'),
                fullPage: true, animations: 'disabled'});

            await page.setViewportSize({width: 1440, height: 1000});
            await search.fill('PageRank');
            const runPageRank = () => pageRank.locator('.ant-collapse-header button.ant-btn-primary').click();
            const vermeerPath = '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/algorithms/vermeer';
            const isVermeerSubmission = request => request.method() === 'POST'
                && new URL(request.url()).pathname === vermeerPath;
            await Promise.all([page.waitForRequest(isVermeerSubmission), runPageRank()]);
            await search.fill('Degree Centrality');
            await pageRank.waitFor({state: 'detached'});
            await search.fill('PageRank');
            await Promise.all([page.waitForRequest(isVermeerSubmission), runPageRank()]);
            const newest = page.getByTitle('newer-a · 0.42', {exact: true});
            await newest.waitFor();
            assert.deepEqual(state.submissions.slice(2).map(item => item.body.params['compute.algorithm']),
                ['pagerank', 'pagerank']);

            const olderAccepted = page.waitForResponse(response => isVermeerSubmission(response.request()));
            oldSameAlgorithmRelease.resolve();
            await (await olderAccepted).finished();
            const pageRankTasks = page.locator('.ant-select').filter({hasText: 'PageRank · 912'}).last();
            await pageRankTasks.click();
            const earlier = page.getByRole('option', {name: 'PageRank · 911', exact: true});
            await earlier.click();
            await page.getByTitle('earlier-a · 0.42', {exact: true}).waitFor();
            await pageRank.locator('.ant-collapse-expand-icon').click();
            await newest.waitFor();
            assert.match(await detail.getAttribute('href'), /[?&]taskId=-912(?:&|$)/);
            await page.getByRole('tab', {name: 'OLTP 子图查询', exact: true}).click();
            await page.getByRole('tab', {name: 'OLAP 全图计算', exact: true}).click();
            await newest.waitFor();
            assert(state.statusReads.includes(-911) && state.statusReads.includes(-912));
            assert(state.previewReads.every(read => read.limit === 12));
            await page.screenshot({path: path.join(output, 'vermeer-same-algorithm-recovery.png'),
                fullPage: true, animations: 'disabled'});

            // Start with an empty in-document registry, then make an in-app
            // round trip while all three submissions remain in flight.
            await page.goto(`${base}/algorithms/DEFAULT/hugegraph`);
            await page.getByRole('tab', {name: 'OLAP 全图计算', exact: true}).click();
            await page.getByText('通过 Vermeer 执行；图已加载，可运行下方算法', {exact: true}).waitFor();
            await search.fill('PageRank');
            await Promise.all([page.waitForRequest(isVermeerSubmission), runPageRank()]);
            await search.fill('Degree Centrality');
            await pageRank.waitFor({state: 'detached'});
            await search.fill('PageRank');
            await Promise.all([page.waitForRequest(isVermeerSubmission), runPageRank()]);
            await search.fill('Weakly Connected Component');
            const wcc = page.locator('.ant-collapse-item').filter({
                has: page.getByRole('link', {name: /^Weakly Connected Component /}),
            });
            await Promise.all([page.waitForRequest(isVermeerSubmission),
                wcc.locator('.ant-collapse-header button.ant-btn-primary').click()]);
            await page.getByRole('tab', {name: 'OLTP 子图查询', exact: true}).click();
            await page.getByRole('tab', {name: 'OLAP 全图计算', exact: true}).click();
            assert.deepEqual(state.submissions.slice(4).map(item => item.body.params['compute.algorithm']),
                ['pagerank', 'pagerank', 'wcc']);

            const accept = async id => {
                const response = page.waitForResponse(item => isVermeerSubmission(item.request()));
                mixedReleases.get(id).resolve();
                assert.equal((await (await response).json()).data.task_id, id);
            };
            await accept(-921);
            const firstRestored = page.getByTitle('restored-first-a · 0.42', {exact: true});
            await firstRestored.waitFor();
            await accept(-923);
            const currentTasks = page.locator('.ant-select').filter({hasText: 'PageRank · 921'}).last();
            await currentTasks.click();
            await page.getByRole('option', {name: /Weakly Connected Component · 923/}).waitFor();
            await page.keyboard.press('Escape');
            assert(await firstRestored.isVisible());
            await accept(-922);
            await page.getByTitle('restored-latest-a · 0.42', {exact: true}).waitFor();
            assert.match(await detail.getAttribute('href'), /[?&]taskId=-922(?:&|$)/);
            await page.screenshot({path: path.join(output, 'vermeer-restored-algorithm-order.png'),
                fullPage: true, animations: 'disabled'});
            checks.push({name: checkName, status: 'passed'});
            console.log(`PASS ${checkName}`);
        } catch (error) {
            failure = error.message;
            checks.push({name: checkName, status: 'failed', error: error.message});
            console.error(error.stack);
            await page.screenshot({path: path.join(output, 'vermeer-concurrent-preview-failure.png'),
                fullPage: true});
        } finally {
            firstRelease.resolve();
            oldSameAlgorithmRelease.resolve();
            for (const gate of mixedReleases.values()) gate.resolve();
        }
    } finally {
        const status = !failure && checks.length === 1 && checks[0].status === 'passed'
            && unexpected.size === 0 && pageErrors.length === 0 ? 'passed' : 'failed';
        fs.writeFileSync(reportPath, JSON.stringify({
            status,
            observedAt: new Date().toISOString(),
            browserVersion: browser.version(),
            scope: 'Production UI with fixture APIs; not live Server/PD/Store/Vermeer acceptance',
            checks,
            unexpectedApi: [...unexpected],
            pageErrors,
            failure,
        }, null, 2) + '\n');
        await browser.close();
    }
    if (failure || unexpected.size || pageErrors.length) process.exitCode = 1;
}

main().catch(error => {
    console.error(error.stack);
    process.exitCode = 1;
});
