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
// Browser integration fixture: every API response is mocked. This does not verify a live cluster.
const fs = require('fs');
const path = require('path');
const os = require('os');
const assert = require('node:assert/strict');
const {once} = require('node:events');
const {createServer} = require('node:http');
const {loadPlaywright, chromiumExecutablePath} = require('./run_ui_browser_smoke');
const {assertUsableControl, assertNoHorizontalOverflow} = require('./ui_usability');
const {canvasReady, findNode} = require('./graph_acceptance_helpers');
const base = (process.env.HUBBLE_URL || 'http://127.0.0.1:3000').replace(/\/+$/, '');
let output;
const checks = [];
const unexpected = new Set();
const errors = [];
let failure = null;
const spaces = [
    { name: 'DEFAULT', nickname: '默认图空间', create_time: '2026-10-13', auth: false, max_graph_number: 100, cpu_limit: 64, memory_limit: 128, compute_cpu_limit: 64, compute_memory_limit: 128, storage_limit: 100, storage_used_kb: 10752 },
    { name: 'soc_graph', nickname: '记忆库', create_time: '2026-10-15', auth: false, max_graph_number: 100, cpu_limit: 64, memory_limit: 128, compute_cpu_limit: 64, compute_memory_limit: 128, storage_limit: 10, storage_used_kb: 252590 },
];
const graph = (graphspace, name, nickname) => ({ graphspace, name, nickname, status: 'CREATED' });
// The destination graph must not exist in DEFAULT: stale selector data cannot pass.
const graphsBySpace = {
    DEFAULT: [graph('DEFAULT', 'hugegraph', '记忆图'), graph('DEFAULT', 'default_only', '默认空间专属图')],
    soc_graph: [graph('soc_graph', 'hugegraph', '记忆图'), graph('soc_graph', 'second', '测试图')],
};
// Dense schema fixture exercises the card's readable, navigable summary.
graphsBySpace.DEFAULT[1].schemaview = {
    vertices: ['person', 'city', 'company', 'project'].map(name => ({id: name, label: name})),
    edges: [
        {id: 'lives', label: 'lives_in', source: 'person', target: 'city'},
        {id: 'works', label: 'works_at', source: 'person', target: 'company'},
        {id: 'owns', label: 'owns', source: 'company', target: 'project'},
    ],
};
const hasFixtureScope = scope => Object.entries(graphsBySpace).some(([space, graphs]) => (
    graphs.some(item => scope === `${space}/graphs/${item.name}`)
));
function graphViewFixture(method, pathname) {
    const prefix = '/graphspaces/', suffix = '/schema/graphview';
    const scope = pathname.startsWith(prefix) && pathname.endsWith(suffix)
        ? pathname.slice(prefix.length, -suffix.length) : '';
    if (!hasFixtureScope(scope)) return {status: 404};
    if (method !== 'GET') return {status: 405};
    return {status: 200, data: {vertices: [], edges: []}};
}
const fileImportSource = {datasource_id: 1, datasource_name: 'fixture-source', datasource_config: {type: 'FILE'}};
const legacyImportSource = {datasource_id: 2, datasource_name: 'legacy-kafka', datasource_config: {type: 'KAFKA'}};
const alternateImportSource = {datasource_id: 3, datasource_name: 'replacement-file', datasource_config: {type: 'FILE'}};
const latestImportSource = {datasource_id: 4, datasource_name: 'latest-file', datasource_config: {type: 'FILE'}};
const now = 1792757451000;
const node = (n) => ({ id: `pd-${n}`, name: `PD ${n}`, type: 'PD', role: n === 1 ? 'LEADER' : 'FOLLOWER', status: 'UP', observed_at: now, metrics: {}, metric_statuses: { system: { availability: 'UNSUPPORTED', reason: 'metrics_not_collected', observed_at: now, fresh: false, stale: false } } });
const source = { status: 'UP', availability: 'PARTIAL', reason: 'pd_metrics_unmapped', observed_at: now, last_success_at: now, fresh: false, stale: false, diagnostics: { affected_node_count: 1, failed_metric_groups: ['system'], pd_endpoint_metrics: { metrics: { process_cpu_usage: 0.125, heap_used_bytes: 1048576 }, metric_status: { availability: 'AVAILABLE', observed_at: now, fresh: true, stale: false } }, pd_metric_mapping: { configured_origin: 'http://pd-service:8620', status: 'no_match', matched_nodes: 0, discovered_nodes: 3, omitted_members: 0, members: [1, 2, 3].map(n => ({ node_id: 'pd-' + n, origin: 'http://pd-' + n + ':8620', endpoint_valid: true, origin_matches: false, base_path_matches: true })) } }, cluster_state: 'Cluster_Not_Ready', data_state: 'PState_Normal' };
function mobileOverviewFixture() {
    const observed = {availability: 'AVAILABLE', observed_at: now, last_success_at: now, fresh: true, stale: false};
    const mainNode = (type, index) => ({id: `${type.toLowerCase()}-mobile-${index}`, type,
        name: `${type} 393201bf434064eae5f87314b9d3-${index}`, version: '1.8.0',
        role: type === 'PD' ? (index === 1 ? 'LEADER' : 'FOLLOWER') : null,
        status: type === 'SERVER' ? 'UP' : 'UNKNOWN', observed_at: now,
        metrics: type === 'STORE' ? {backend: {leaders: index}} : {},
        metric_statuses: {system: type === 'SERVER' ? observed
            : {...observed, availability: 'UNAVAILABLE', reason: 'metric_unavailable'}},
        ...(type === 'STORE' ? {readiness: {status: 'NOT_READY', state: 'STARTING', stale: false},
            process_lifecycle: {state: 'STARTED', observed_at: now, stale: false}} : {})});
    const computeNode = role => ({id: role.toLowerCase(), name: `${role.toLowerCase()}-mobile`, role,
        status: 'UP', ready: true, group: 'default', version: '1.8.0', observed_at: now,
        checks: {registered: true, connection_ready: true, load_stream_ready: true,
            compute_stream_ready: true, superstep_stream_ready: true},
        metrics: {cpu_cores: role === 'MASTER' ? 0.12000000000000001 : 0.42, rss_bytes: 1288490189},
        metric_status: observed});
    return {status: 'DEGRADED', main_cluster_status: 'DEGRADED', reason: 'cluster_not_ready',
        observed_at: now, stale: false,
        sources: {server: {...observed, status: 'UP'}, pd: {...observed, status: 'DEGRADED'},
            stores: {...observed, status: 'DEGRADED'}}, facts: {pd_leader: 'pd-mobile-1'},
        nodes: [mainNode('SERVER', 1), mainNode('SERVER', 2),
            ...[1, 2, 3].map(n => mainNode('PD', n)), ...[1, 2, 3].map(n => mainNode('STORE', n))],
        vermeer: {configured: true, availability: 'AVAILABLE', status: 'UP', stale: false,
            observed_at: now, last_success_at: now, registered_workers: 1, ready_workers: 1,
            master: computeNode('MASTER'), workers: [computeNode('WORKER')]}};
}
const task = { id: 80001, task_name: 'g.V().limit(100002)', task_type: 'gremlin', task_status: 'failed', task_create: now - 49000, task_update: now - 45602 };
const taskResult = { ...task, task_result: 'org.apache.hugegraph.exception.LimitExceedException: Task result size 77849617 exceeded limit 16777216 bytes' };
const exactTaskId = '9223372036854775807';
const exactTaskPath = '/graphspaces/soc_graph/graphs/hugegraph/async-tasks';
const rawTaskEnvelope = data => JSON.stringify({status: 200, data})
    .replace(`"id":"${exactTaskId}"`, `"id":${exactTaskId}`);
function pageResult(records, selected) { return { records, total: records.length, current: 1, size: 100, pages: 1, selected: records.find(x => x.name === selected) ?? null }; }
const importTaskName = '共同导入_01';
const partialImportMessage = '导入失败。Server 已确认 2 次顶点写入和 1 次边写入；失败的请求也可能已成功。已有数据可能被覆盖，未自动回滚。请检查图数据和备份后再重试';
function sessionFixture(state, method) {
    if (method !== 'GET') return {status: 405, message: 'Unexpected fixture session method'};
    if (!state.auth || !state.loggedIn) return {status: 401, message: 'Fixture session requires authenticated login'};
    return {status: 200, data: {idle_timeout_seconds: 172800, min_idle_seconds: 900,
        max_idle_seconds: 604800, activity_scope: 'fixture-smoke-admin-login'}};
}
function queryFixture(method, pathname, body, truncated = false) {
    const prefix = '/graphspaces/', suffix = '/gremlin-query';
    const scope = pathname.startsWith(prefix) && pathname.endsWith(suffix)
        ? pathname.slice(prefix.length, -suffix.length) : '';
    const queries = {
        'DEFAULT/graphs/hugegraph': 'g.V()',
        'DEFAULT/graphs/default_only': 'g.V().limit(2)',
        'soc_graph/graphs/second': 'g.V().limit(2)',
    };
    if (!hasFixtureScope(scope)) return {status: 404};
    if (method === 'GET') return {status: 200, data: {vertexcount: null, edgecount: null}};
    if (method !== 'POST') return {status: 405};
    if (!queries[scope] || body?.content !== queries[scope] || body?.preview !== true) return {status: 400};
    const limited = scope !== 'DEFAULT/graphs/hugegraph';
    const graphName = scope.split('/').at(-1);
    const vertices = (limited ? [`${graphName}-1`, `${graphName}-2`] : ['1'])
        .map(id => ({id, label: 'Memory', properties: {name: id}}));
    return {status: 200, data: {type: 'VERTEX', graph_view: {vertices, edges: []},
        table_view: {header: ['id', 'label', 'properties'], rows: []}, json_view: {data: vertices},
        default_limit_applied: !limited, default_limit: 300, ...(truncated ? {properties_truncated: true,
            property_preview_limit: 256, property_preview_vertex_ids: ['1'], graph_truncated: true,
            result_truncated: true, result_limit: 1000} : {})}};
}
const cypherQuery = 'MATCH (a)-[r]->(b) RETURN a AS id, r AS rel, b.name AS `friend.name`, 1 AS type';
const scalarCypherQuery = 'RETURN 42 AS score LIMIT 1';
const invalidCypherQuery = 'MATCH (';
const cypherFailureMessage = 'Cypher fixture: incomplete pattern';
const cypherStart = {_type: 'node', _id: 'marko', _label: 'Memory', name: 'Marko'};
const cypherEdge = {_type: 'relationship', _id: 'knows-1', _label: 'knows', _outV: 'marko', _inV: 'vadas'};
const cypherRow = {id: cypherStart, rel: cypherEdge, 'friend.name': 'Vadas', type: 1};
const cypherRows = [cypherRow, cypherRow];
const cypherResult = {
    type: 'GENERAL',
    graph_view: {
        vertices: [{id: 'marko', label: 'Memory', properties: {name: 'Marko'}},
            {id: 'vadas', label: 'Memory', properties: {name: 'Vadas'}}],
        edges: [{id: 'knows-1', label: 'knows', source: 'marko', target: 'vadas', properties: {}}],
    },
    table_view: {header: Object.keys(cypherRow), rows: cypherRows},
    json_view: {data: cypherRows},
    default_limit_applied: true,
    default_limit: 300,
};
async function setup(browser, auth) {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, timezoneId: 'Asia/Taipei' });
    await context.addInitScript(() => localStorage.setItem('languageType', 'zh-CN'));
    const state = { auth, loggedIn: false, loginRequests: [], truncation: false, pendingDetail: null, graphGate: null, taskLookups: 0, taskSubmitted: false, partialImportRequests: 0,
        importNameChecks: [], importNameUnavailable: false,
        statisticsScenario: false,
        operationsOverview: null, extraCapabilities: [], schemaClones: [], schemaCloneEnabled: true,
        sessionSeconds: 172800, sessionUpdates: [], accountRole: null, ingestWizard: null };
    state.cypherEnabled = false;
    const capabilities = ['graphspaces_read', 'operations_health_read', 'operations_topology_read', ...(auth ? ['accounts_manage', 'model_settings_manage'] : [])];
    await context.route('**/api/v*/**', async (route) => {
        const req = route.request();
        const url = new URL(req.url());
        const p = url.pathname.replace(/^\/api\/v[\d.]+/, '');
        const method = req.method();
        if (state.exactTask && (p === exactTaskPath || p === `${exactTaskPath}/${exactTaskId}`)) {
            const exact = state.exactTask;
            const record = {...task, id: exactTaskId, task_status: 'success',
                task_name: `long-id-task-${exact.polls}`};
            const fulfill = (status, body) => route.fulfill({status, contentType: 'application/json', body});
            if (p === exactTaskPath && method === 'GET') {
                record.task_name = `long-id-task-${++exact.polls}`;
                await fulfill(200, rawTaskEnvelope(pageResult(exact.deleted ? [] : [record])));
            } else if (p === `${exactTaskPath}/${exactTaskId}` && method === 'GET') {
                await fulfill(200, rawTaskEnvelope({...record, task_result: '[42]'}));
            } else if (p === exactTaskPath && method === 'DELETE' && url.search === `?ids=${exactTaskId}`) {
                exact.deleteQueries.push(url.search);
                exact.deleted = exact.deleteQueries.length === 2;
                await fulfill(exact.deleted ? 200 : 400, exact.deleted ? rawTaskEnvelope(null)
                    : JSON.stringify({status: 400, message: '暂时无法删除任务'}));
            } else {
                unexpected.add(`${method} ${p}${url.search}`);
                await fulfill(404, JSON.stringify({status: 404}));
            }
            return;
        }
        // These responses must prove the submitted task's scope, not merely its URL suffix.
        if (/\/(?:async-tasks(?:\/|$)|gremlin-query\/async-task$)/.test(p)) {
            const prefix = '/graphspaces/soc_graph/graphs/hugegraph/';
            const endpoint = p.startsWith(prefix) ? p.slice(prefix.length) : '';
            const submission = endpoint === 'gremlin-query/async-task';
            const lookup = endpoint === 'async-tasks/ids';
            const result = endpoint === `async-tasks/${task.id}`;
            const list = endpoint === 'async-tasks';
            let body;
            if (submission && method === 'POST') {
                try { body = req.postDataJSON(); } catch (_) { /* Reject malformed fixture input. */ }
            }
            const valid = submission
                ? method === 'POST' && body?.content === task.task_name
                : state.taskSubmitted && method === 'GET' && (result || list ||
                    (lookup && url.searchParams.getAll('ids').length === 1 &&
                        url.searchParams.get('ids') === String(task.id)));
            if (!valid) {
                unexpected.add(`${method} ${p}${url.search}`);
                await route.fulfill({status: 404, contentType: 'application/json',
                    body: JSON.stringify({status: 404, message: 'Unexpected task fixture request'})});
                return;
            }
            if (submission) state.taskSubmitted = true;
        }
        let data;
        if (p === '/config')
            data = { pd_enabled: true, auth_enabled: auth, server_capabilities_verified: true, graph_create_enabled: true, schema_clone_enabled: state.schemaCloneEnabled, cypher_enabled: state.cypherEnabled };
        else if (p === '/auth/login') {
            const credentials = method === 'POST' ? req.postDataJSON() : null;
            state.loginRequests.push({method, credentials});
            const username = state.accountRole === 'SPACEADMIN' ? 'smoke_manager' : 'smoke_admin';
            state.loggedIn = method === 'POST' && credentials?.user_name === username &&
                credentials?.user_password === 'fixture-only-password';
            if (!state.loggedIn) {
                await route.fulfill({status: 401, contentType: 'application/json',
                    body: JSON.stringify({status: 401, message: 'Invalid fixture login'})});
                return;
            }
            data = {id: username, user_name: username, user_nickname: '测试管理员',
                is_superadmin: state.accountRole !== 'SPACEADMIN'};
        }
        else if (p === '/auth/context') {
            const admin = auth && state.loggedIn;
            if (admin && state.accountRole) {
                const superAdmin = state.accountRole === 'SUPERADMIN';
                await route.fulfill({json: {status: 200, data: {
                    mode: 'PD', role: state.accountRole,
                    capabilities: ['graphspaces_read', 'graphspace_members_manage',
                        ...(superAdmin ? ['accounts_manage'] : [])],
                    actions: {members: ['read', 'add'], accounts: superAdmin ? ['read', 'create'] : []},
                    scopes: {all_graphspaces: superAdmin, admin_graphspaces: ['DEFAULT']},
                }}});
                return;
            }
            data = { mode: auth ? 'AUTH' : 'NON_AUTH', role: admin ? 'SUPERADMIN' : 'ANONYMOUS', capabilities: auth && !admin ? [] : [...capabilities, ...state.extraCapabilities], actions: { graphspaces: admin ? ['create', 'read', 'update', 'delete'] : auth ? [] : ['read'], account: admin ? ['read', 'update'] : [] }, scopes: { all_graphspaces: admin } };
        }
        else if (p === '/auth/status')
            data = {};
        else if (p === '/auth/users/getpersonal')
            data = {user_name: 'smoke_admin', user_nickname: '测试管理员', user_description: 'None'};
        else if (p === '/auth/session') {
            let response = sessionFixture(state, 'GET');
            if (response.status === 200 && method === 'PUT') {
                const seconds = req.postDataJSON()?.idle_timeout_seconds;
                if (!Number.isInteger(seconds) || seconds < 900 || seconds > 30 * 86400) {
                    response = {status: 400, message: 'Invalid timeout'};
                } else {
                    state.sessionSeconds = seconds;
                    state.sessionUpdates.push(seconds);
                }
            } else if (method !== 'GET') {
                response = {status: 405};
            }
            if (response.status === 200) {
                response.data.idle_timeout_seconds = state.sessionSeconds;
                response.data.max_idle_seconds = 30 * 86400;
            }
            if (response.status !== 200) unexpected.add(`${method} ${p}`);
            await route.fulfill({status: response.status, contentType: 'application/json',
                body: JSON.stringify(response)});
            return;
        }
        else if (state.accountRole && method === 'GET'
                 && ['/auth/users', '/graphspaces/DEFAULT/auth/users',
                     '/graphspaces/DEFAULT/auth/users/spaceadmin'].includes(p))
            data = pageResult([]);
        else if (state.accountRole && method === 'GET'
                 && p.startsWith('/graphspaces/DEFAULT/auth/users/')) {
            const account = p.split('/').at(-1);
            const missing = account === 'missing-account';
            if (!missing && account !== 'request-failure') unexpected.add(`${method} ${p}`);
            // Hubble maps an unrelated upstream 404 to HTTP and business status 400.
            const body = missing
                ? {status: 400, data: {code: 'auth.account.not-exist'}, message: 'A message in another language'}
                : {status: 400, data: null, message: 'The user or group is not exist'};
            await route.fulfill({status: 400, json: body});
            return;
        }
        else if (p === '/auth/users/list')
            data = { users: [] };
        else if (p === '/graphspaces/list')
            data = { graphspaces: spaces.map(x => x.name) };
        else if (p === '/graphspaces')
            data = pageResult(spaces, url.searchParams.get('selected'));
        else if (/^\/graphspaces\/[^/]+$/.test(p)) {
            const s = spaces.find(x => x.name === p.split('/')[2]);
            if (method === 'PUT') {
                Object.assign(s, req.postDataJSON());
                data = s;
            }
            else if (state.pendingDetail && s.name === 'DEFAULT') {
                const pending = state.pendingDetail;
                state.pendingDetail = null;
                await pending;
                data = s;
            }
            else
                data = s;
        }
        else if (p.endsWith('/graphs')) {
            const graphSpace = p.split('/')[2];
            assert(graphsBySpace[graphSpace], `Unexpected graph-list scope: ${graphSpace}`);
            if (state.graphGate) {
                await state.graphGate;
            }
            data = pageResult(graphsBySpace[graphSpace].map(item => ({...item, graphspace: graphSpace})),
                url.searchParams.get('selected'));
        }
        else if (p === '/graphspaces/soc_graph/schematemplates' && method === 'GET')
            data = pageResult([]);
        else if (p.endsWith('/graph_read_mode'))
            data = { status: '1' };
        else if (p === '/vermeer')
            data = { enable: Boolean(state.statisticsScenario || state.operationsOverview?.vermeer?.configured),
                statistics_available: state.statisticsScenario };
        else if (method === 'GET' && [
            '/graphspaces/DEFAULT/graphs/hugegraph/algorithms/olap/capability',
            '/graphspaces/soc_graph/graphs/second/algorithms/olap/capability',
        ].includes(p))
            data = {available: true};
        else if (p === '/dashboard')
            data = { configured: false, available: false };
        else if (p.endsWith('/text2gql/config'))
            data = { available: false, custom_available: true, reason: 'not_configured' };
        // Exercise the UI's handling of a simulated partial-import failure.
        else if (method === 'POST' && p === '/graphspaces/DEFAULT/graphs/hugegraph/import') {
            state.partialImportRequests++;
            await route.fulfill({status: 200, contentType: 'application/json',
                body: JSON.stringify({status: 400, message: partialImportMessage})});
            return;
        }
        else if (state.statisticsScenario && p === '/graphspaces/soc_graph/graphs/second/statistics/vermeer'
                 && method === 'GET') {
            await route.fulfill({status: 400, contentType: 'application/json', body: JSON.stringify({status: 400,
                message: 'Load this graph from OLAP graph compute before collecting Vermeer statistics'})});
            return;
        }
        else if (p.endsWith('/schema/graphview')) {
            const response = state.ingestWizard && method === 'GET'
                && p === '/graphspaces/DEFAULT/graphs/hugegraph/schema/graphview'
                ? {status: 200, data: {vertices: [{name: 'Memory'}], edges: []}}
                : graphViewFixture(method, p);
            if (response.status !== 200) unexpected.add(`${method} ${p}`);
            await route.fulfill({status: response.status, contentType: 'application/json', body: JSON.stringify(response)});
            return;
        }
        else if (p.endsWith('/schema/edgelabels') || p.endsWith('/schema/propertykeys'))
            data = { records: [] };
        else if (p.endsWith('/schema/vertexlabels'))
            data = {records: [state.ingestWizard ? {name: 'Memory', id_strategy: 'AUTOMATIC',
                properties: [{name: 'name'}]} : {name: 'Memory', properties: ['name']}]};
        else if (p.endsWith('/execute-histories') || p.endsWith('/gremlin-collections'))
            data = { records: [], total: 0 };
        else if (p.endsWith('/gremlin-query/async-task'))
            data = { task_id: 80001 };
        else if (p.endsWith('/cypher')) {
            const query = url.searchParams.get('cypher');
            const valid = state.cypherEnabled && method === 'GET' &&
                p === '/graphspaces/DEFAULT/graphs/hugegraph/cypher' &&
                url.searchParams.get('preview') === 'true';
            if (valid && query === cypherQuery) {
                data = state.truncation ? {
                    ...cypherResult,
                    graph_view: {vertices: null, edges: null, truncated: true},
                    graph_truncated: true,
                } : cypherResult;
            } else if (valid && query === scalarCypherQuery) {
                const rows = [{score: 42}];
                data = {
                    type: 'GENERAL', graph_view: {vertices: null, edges: null},
                    table_view: {header: ['score'], rows}, json_view: {data: rows},
                };
            } else {
                const expectedFailure = valid && query === invalidCypherQuery;
                if (!expectedFailure) unexpected.add(`${method} ${p}${url.search}`);
                await route.fulfill({status: expectedFailure ? 400 : 404, contentType: 'application/json',
                    body: JSON.stringify({status: expectedFailure ? 400 : 404, message: cypherFailureMessage})});
                return;
            }
        }
        else if (p.endsWith('/gremlin-query')) {
            let body;
            try { body = req.postDataJSON(); } catch (_) { /* Invalid requests are rejected below. */ }
            const response = queryFixture(method, p, body, state.truncation);
            if (response.status !== 200) unexpected.add(`${method} ${p}`);
            await route.fulfill({status: response.status, contentType: 'application/json', body: JSON.stringify(response)});
            return;
        }
        else if (p.endsWith('/async-tasks/ids'))
            data = ++state.taskLookups < 3 ? [] : [task];
        else if (p.endsWith('/async-tasks/80001'))
            data = taskResult;
        else if (p.endsWith('/async-tasks'))
            data = pageResult([]); // The scheduler metadata must discover this task before the list does.
        else if (p === '/ingest/jobs/list' && method === 'GET' && url.searchParams.get('taskid') === '42')
            data = pageResult([{job_id: 7, job_status: 'SUCCEED', job_metrics: {total_count: 2,
                confirmed_vertex_writes: 1, confirmed_edge_writes: 0, avg_rate: 1, total_time: 2000}},
                {job_id: 8, job_status: 'SUCCEED', job_metrics: {total_count: 2, avg_rate: 1, total_time: 2000}}]);
        else if (state.ingestWizard && p === '/ingest/datasources/list' && method === 'GET') {
            state.ingestWizard.sourceLists++;
            data = pageResult(state.ingestWizard.sources);
        }
        else if (p === '/ingest/datasources/list' && method === 'GET' && state.datasourceDeletion) {
            state.datasourceDeletion.listCalls++;
            data = pageResult(state.datasourceDeletion.records);
        }
        else if (state.datasourceDeletion &&
                ((method === 'DELETE' && /^\/ingest\/datasources\/\d+$/.test(p)) ||
                 (method === 'POST' && p === '/ingest/datasources/delete'))) {
            const scenario = state.datasourceDeletion;
            const ids = method === 'DELETE' ? [Number(p.split('/').at(-1))] : req.postDataJSON();
            scenario.calls.push({method, ids});
            await scenario.gate;
            if (scenario.status === 200) {
                scenario.records = scenario.records.filter(item => !ids.includes(item.datasource_id));
            }
            const body = scenario.status === 429 ? '' : JSON.stringify({status: scenario.status});
            await route.fulfill({status: scenario.status, contentType: 'application/json', body});
            return;
        }
        else if (p === '/ingest/datasources/list' && method === 'GET')
            data = pageResult([{...fileImportSource,
                creator: auth ? 'smoke_admin' : '', create_time: '2026-10-31'}]);
        else if (state.ingestWizard && /^\/ingest\/datasources\/[134]$/.test(p) && method === 'GET') {
            const id = Number(p.split('/').at(-1));
            state.ingestWizard.detailRequests.push(id);
            const record = state.ingestWizard.sources.find(item => item.datasource_id === id);
            data = id === latestImportSource.datasource_id ? record : {...record, datasource_config: {type: 'HDFS'}};
        }
        else if (state.ingestWizard && p === '/ingest/schemas' && method === 'GET'
            && url.searchParams.get('datasource') === '4')
            data = ['name'];
        else if (state.ingestWizard && p === '/ingest/tasks/name-exists' && method === 'GET'
            && [...url.searchParams].length === 3
            && url.searchParams.get('graphspace') === 'DEFAULT'
            && url.searchParams.get('graph') === 'hugegraph'
            && url.searchParams.get('name') === 'import_fixture') {
            state.ingestWizard.nameChecks++;
            data = {exists: false};
        }
        else if (state.ingestWizard && p === '/ingest/tasks/list' && method === 'GET')
            data = pageResult([]);
        else if (state.ingestWizard && p === '/ingest/metrics/task' && method === 'GET') {
            const created = state.ingestWizard.requests.length;
            data = {total_realtime_size: 0, total_other_size: created,
                todo: {ONCE: created, CRON: 0, REALTIME: 0}, running: {ONCE: 0, CRON: 0, REALTIME: 0}};
        }
        else if (state.ingestWizard && p === '/ingest/tasks' && method === 'POST') {
            state.ingestWizard.requests.push(req.postDataJSON());
            data = {task_id: 41};
        }
        else if (p === '/operations/nodes')
            data = state.operationsOverview
                ? {items: state.operationsOverview.nodes, total: state.operationsOverview.nodes.length,
                    observed_at: now, stale: false, sources: state.operationsOverview.sources}
                : { items: [node(1), node(2), node(3)], total: 3, page: 1, page_size: 20, observed_at: now, stale: false, sources: { pd: source } };
        else if (p.startsWith('/operations/nodes/') && state.operationsOverview)
            data = {node: state.operationsOverview.nodes.find(item => item.id === decodeURIComponent(p.slice('/operations/nodes/'.length))),
                observed_at: now, stale: false, sources: state.operationsOverview.sources};
        else if (p === '/ingest/tasks/name-exists') {
            const {graphspace, graph, name} = Object.fromEntries(url.searchParams);
            const valid = method === 'GET' && [...url.searchParams].length === 3 &&
                graphspace === 'DEFAULT' && ['hugegraph', 'default_only'].includes(graph) && name === importTaskName;
            if (!valid) {
                unexpected.add(`${method} ${p}${url.search}`);
                await route.fulfill({status: 400, json: {status: 400, message: 'Unexpected task name lookup'}});
                return;
            }
            const unavailable = state.importNameUnavailable && graph === 'default_only';
            state.importNameChecks.push({graphspace, graph, name, status: unavailable ? 503 : 200});
            if (unavailable) {
                await route.fulfill({status: 503, json: {status: 503, message: 'Task name check unavailable'}});
                return;
            }
            data = {exists: graph === 'hugegraph'};
        }
        else if (p === '/ingest/datasources/1' && method === 'GET') {
            data = {datasource_id: 1, datasource_name: 'fixture-source', datasource_config: {type: 'FILE'}};
        }
        else if (p === '/ingest/schemas' && method === 'GET' && url.searchParams.get('datasource') === '1')
            data = ['fixture_id', 'fixture_name'];
        else if (p === '/operations/overview')
            data = state.operationsOverview ?? { sources: { pd: source }, observed_at: now, stale: false, nodes: [] };
        else if (p === '/graphspaces/DEFAULT/graphs/hugegraph/clone' && method === 'POST') {
            state.schemaClones.push(req.postDataJSON());
            data = {name: state.schemaClones.at(-1).name};
        }
        else if (p.endsWith('/is_auth'))
            data = { auth: false };
        else if (p.endsWith('/get'))
            data = { name: p.split('/')[4], nickname: '记忆图', ...(state.statisticsScenario ? {status: 'created'} : {}) };
        else {
            unexpected.add(`${method} ${p}`);
            data = {};
        }
        await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ status: 200, data }) });
    });
    const page = await context.newPage();
    page.on('pageerror', e => errors.push(e.message));
    page.setDefaultTimeout(12000);
    return { context, page, state };
}
async function screenshot(page, name, expectedErrorToasts = []) {
    await page.mouse.move(20, 20);
    await page.evaluate(() => {
        document.activeElement?.blur();
        window.scrollTo(0, 0);
        document.querySelectorAll('main, [role=main], .ant-layout-content')
            .forEach(element => element.scrollTo(0, 0));
    });
    if (name !== 'failure' && !name.startsWith('failure-')) {
        // Preserve the preview-details popover intentionally opened by its scenario.
        await page.getByRole('tooltip').filter({
            hasNotText: '可缩小查询范围或仅返回所需属性',
        }).first().waitFor({state: 'hidden'});
        const toasts = await page.locator('.ant-message-error').allTextContents();
        assert.deepEqual(toasts, expectedErrorToasts, 'Unexpected error toast: ' + toasts.join('; '));
    }
    await page.screenshot({path: path.join(output, name + '.png'), fullPage: true, animations: 'disabled'});
}
async function waitForInputValue(page, input, expected) {
    await input.waitFor({state: 'attached'});
    await page.waitForFunction(([element, value]) => element.value === value,
        [await input.elementHandle(), expected]);
}
async function check(name, fn) {
    const started = performance.now();
    const elapsed = () => Math.round(performance.now() - started) + ' ms';
    console.log('START ' + name);
    try {
        await fn();
        checks.push({ name, status: 'passed' });
        console.log('PASS ' + name + ' (' + elapsed() + ')');
    } catch (e) {
        checks.push({ name, status: 'failed', error: e.message });
        console.log('FAIL ' + name + ' (' + elapsed() + '): ' + e.message);
        throw e;
    }
}
async function openVertexDraft(page, draftName) {
    await page.getByRole('button', {name: /^创\s*建$/}).click();
    const dialog = page.getByRole('dialog', {name: '创建顶点类型'});
    const name = dialog.getByPlaceholder('允许出现中英文、数字、下划线');
    await name.fill(draftName);
    const strategy = dialog.getByRole('combobox', {name: 'ID策略'});
    const primaryKeys = dialog.getByText('主键属性', {exact: true});
    await primaryKeys.waitFor();
    await strategy.press('ArrowDown');
    // Ant Design virtualizes options. Navigate the combobox instead of
    // clicking through the transient popup layout.
    const listbox = page.locator(`[id=${JSON.stringify(await strategy.getAttribute('aria-controls'))}]`);
    const automatic = listbox.getByRole('option', {name: '自动生成', exact: true});
    await automatic.waitFor({state: 'attached'});
    await strategy.press('ArrowDown');
    assert.equal(await strategy.getAttribute('aria-activedescendant'), await automatic.getAttribute('id'));
    await strategy.press('Enter');
    await primaryKeys.waitFor({state: 'hidden'});
    await dialog.getByRole('button', {name: /^选择图标: /}).click();
    const iconPicker = dialog.getByRole('dialog', {name: '选择图标', exact: true});
    await iconPicker.getByRole('button', {name: 'user', exact: true}).press('Enter');
    return {dialog, name, submit: dialog.getByRole('button', {name: /确\s*定/})};
}

async function openPropertyDraft(page, draftName) {
    await page.getByRole('button', {name: /^创\s*建$/}).click();
    const dialog = page.getByRole('dialog', {name: '创建属性'});
    const name = dialog.getByPlaceholder('例如：created_at');
    await name.fill(draftName);
    // The fading Ant Design spinner can outlive the pending state and change the accessible name.
    return {dialog, name, submit: dialog.locator('button.ant-btn-primary:not(.ant-btn-loading)')};
}

async function main() {
    output = process.env.HUBBLE_UI_EVIDENCE_DIR || fs.mkdtempSync(path.join(os.tmpdir(), 'hubble-deployment-ui-'));
    fs.mkdirSync(output, {recursive: true});
    const {chromium} = await loadPlaywright();
    const browser = await chromium.launch({ headless: true, executablePath: chromiumExecutablePath(), args: ['--no-sandbox'] });
    async function login({page, state}) {
        await page.goto(base + '/graphspace');
        await page.getByRole('textbox', { name: '用户名', exact: true }).fill('smoke_admin');
        await page.locator('input[type=password]').fill('fixture-only-password');
        const loginResponse = page.waitForResponse(response => new URL(response.url()).pathname.endsWith('/auth/login') && response.request().method() === 'POST');
        await page.getByRole('button', { name: /登\s*录/ }).click();
        const response = await loginResponse;
        await response.finished();
        assert.equal(response.status(), 200);
        assert.deepEqual(state.loginRequests, [{method: 'POST', credentials: {user_name: 'smoke_admin', user_password: 'fixture-only-password'}}]);
        assert.equal(state.loggedIn, true);
        await page.getByTestId('graphspace-page-title').waitFor();
        assert(await page.locator('a[href="/account"]').isVisible());
    }

    async function workbench({page, state}) {
        await check('authenticated login and GraphSpace/account visibility', async () => {
            await login({page, state});
            await screenshot(page, 'graphspace-authenticated');
        });
        await check('GraphSpace account lookup distinguishes missing accounts from request failures', async () => {
            for (const role of ['SUPERADMIN', 'SPACEADMIN']) {
                const fixture = await setup(browser, true);
                try {
                    fixture.state.accountRole = role;
                    const accountPage = fixture.page;
                    await accountPage.goto(base + '/account');
                    await accountPage.getByRole('textbox', {name: '用户名', exact: true})
                        .fill(role === 'SPACEADMIN' ? 'smoke_manager' : 'smoke_admin');
                    await accountPage.locator('input[type=password]').fill('fixture-only-password');
                    await accountPage.getByRole('button', {name: /登\s*录/}).click();
                    if (role === 'SUPERADMIN') {
                        await accountPage.getByRole('tab', {name: 'GraphSpace 成员'}).click();
                    }
                    await accountPage.getByRole('button', {name: /添\s*加\s*成\s*员/}).click();
                    const dialog = accountPage.getByRole('dialog', {name: 'GraphSpace 成员'});
                    const field = dialog.getByRole('textbox', {name: '已有账号 ID'});
                    const create = dialog.getByRole('button', {name: '创建此账号'});
                    for (const account of ['request-failure', 'missing-account']) {
                        const result = accountPage.waitForResponse(response =>
                            response.url().endsWith(`/graphspaces/DEFAULT/auth/users/${account}`)
                            && response.request().method() === 'GET');
                        await field.fill(account);
                        await field.press('Tab');
                        const response = await result;
                        assert.equal(response.status(), 400);
                        const body = await response.json();
                        assert.equal(body.status, 400);
                        assert.equal(body.data?.code, account === 'missing-account' ? 'auth.account.not-exist' : undefined);
                        if (account === 'request-failure') {
                            await dialog.getByText('无法确认账号是否存在，请检查连接后重试。').waitFor();
                            assert.equal(await create.count(), 0);
                        }
                    }
                    if (role === 'SUPERADMIN') {
                        await dialog.getByText('账号不存在，可创建此账号后继续分配权限。').waitFor();
                        await screenshot(accountPage, 'account-missing-superadmin');
                        await create.click();
                        const createDialog = accountPage.getByRole('dialog', {name: '创建账号'});
                        await waitForInputValue(accountPage, createDialog.locator('input').first(), 'missing-account');
                    } else {
                        await dialog.getByText('账号不存在，请联系超级管理员创建新用户后再分配权限。').waitFor();
                        assert.equal(await create.count(), 0);
                        await screenshot(accountPage, 'account-missing-graphspace-admin');
                    }
                } finally {
                    await fixture.context.close();
                }
            }
        });
        await check('Dashboard opens from navigation and operations without a false popup failure', async () => {
            const requests = [];
            const dashboard = createServer((request, response) => {
                if (request.url !== '/monitor/machine') {
                    response.writeHead(404).end();
                    return;
                }
                requests.push({referer: request.headers.referer ?? ''});
                response.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
                response.end('<!doctype html><title>Dashboard fixture</title><h1>Dashboard fixture</h1>');
            });
            await once(dashboard.listen(0, '127.0.0.1'), 'listening');
            const address = `127.0.0.1:${dashboard.address().port}`;
            const monitorUrl = `http://${address}/monitor/machine`;
            const dashboardUrl = '**/api/v1.3/dashboard';
            let available = true;
            const dashboardRoute = route => route.fulfill({status: 200, json: {status: 200,
                data: {configured: true, available, address: ` ${address} `, protocol: 'http'},
            }});
            const name = '外部高级 Dashboard';
            const link = page.getByRole('link', {name, exact: true});
            const button = page.getByRole('button', {name, exact: true});

            await page.route(dashboardUrl, dashboardRoute);
            try {
                for (const [source, keyboard] of [['/navigation', false], ['/operations/overview', true]]) {
                    await page.goto(base + source);
                    const entry = link.or(button);
                    await entry.waitFor();
                    const opening = page.context().waitForEvent('page', {timeout: 12000});
                    opening.catch(() => {});
                    if (keyboard) {
                        await entry.click({trial: true});
                        await entry.press('Enter');
                    }
                    else await entry.click();
                    const monitor = await opening;
                    try {
                        await monitor.getByRole('heading', {name: 'Dashboard fixture', exact: true}).waitFor();
                        assert.equal(monitor.url(), monitorUrl);
                        assert.deepEqual(await monitor.evaluate(() => ({
                            hasOpener: Boolean(window.opener), referrer: document.referrer,
                        })), {hasOpener: false, referrer: ''});
                        assert.equal(requests.at(-1)?.referer, '');
                        await page.evaluate(() => new Promise(resolve =>
                            requestAnimationFrame(() => requestAnimationFrame(resolve))));
                        assert.equal(await page.getByText(/Dashboard 窗口被拦截/).count(), 0,
                            `Opening Dashboard from ${source} must not report a popup failure`);
                        assert.equal(page.url(), base + source);
                        assert.equal(await link.getAttribute('href'), monitorUrl);
                        assert.equal(await link.getAttribute('target'), '_blank');
                        assert.equal(await link.getAttribute('rel'), 'noopener noreferrer');
                        await screenshot(page, keyboard ? 'dashboard-overview' : 'dashboard-navigation');
                    }
                    finally {
                        await monitor.close();
                    }
                }
                assert.equal(requests.length, 2);
                available = false;
                for (const source of ['/navigation', '/operations/overview']) {
                    await page.goto(base + source);
                    const unavailable = source === '/navigation'
                        ? page.getByRole('status').filter({hasText: /Dashboard 不可用/})
                        : page.getByLabel(/^外部高级 Dashboard: .*Dashboard 不可用/);
                    await unavailable.waitFor();
                    await button.waitFor();
                    assert.equal(await button.isEnabled(), false);
                    assert.equal(await link.count(), 0);
                    if (source === '/navigation') {
                        await screenshot(page, 'dashboard-unavailable');
                        const overview = page.waitForURL('**/operations/overview');
                        await page.getByRole('button', {name: '集群概览', exact: true}).click();
                        await overview;
                    }
                }
                assert.equal(requests.length, 2);
            }
            finally {
                await page.unroute(dashboardUrl, dashboardRoute);
                await new Promise(resolve => dashboard.close(resolve));
            }
        });
        await check('clone graph schema without graph data', async () => {
            state.schemaCloneEnabled = false;
            await page.goto(base + '/graphspace/DEFAULT');
            await page.getByRole('button', {name: /记忆图.*更多操作/}).click();
            assert.equal(await page.getByRole('menuitem', {name: '克隆 Schema', exact: true}).getAttribute('aria-disabled'), 'true');
            state.schemaCloneEnabled = true;
            await page.goto(base + '/graphspace/DEFAULT');
            await page.getByRole('button', {name: /记忆图.*更多操作/}).click();
            await page.getByRole('menuitem', {name: '克隆 Schema', exact: true}).click();
            const dialog = page.getByRole('dialog');
            assert(await dialog.getByText(/不复制顶点或边数据/).isVisible());
            await dialog.getByLabel('克隆图名称').fill('copy');
            await dialog.getByLabel('克隆图显示名称').fill('Copy');
            await screenshot(page, 'graph-schema-clone-dialog');
            const posted = page.waitForResponse(response => response.url().endsWith('/graphs/hugegraph/clone')
                && response.request().method() === 'POST');
            await dialog.getByRole('button', {name: /确\s*定/}).click();
            assert.equal((await posted).status(), 200);
            assert.deepEqual(state.schemaClones, [{graphspace: 'DEFAULT', name: 'copy', nickname: 'Copy', load_data: 0}]);
            await screenshot(page, 'graph-schema-cloned');
        });
        await check('import task selects file sources and submits Run Once', async () => {
            const choose = async (control, label) => {
                await control.click();
                await page.locator('.ant-select-dropdown:visible .ant-select-item-option-content')
                    .and(page.getByText(label, {exact: true})).click();
            };
            const baseForm = page.locator('form#base_form');
            const sourceInput = baseForm.locator('#base_form_datasource_id');
            // Ant Design may retain the exit spinner in the accessible name after loading ends.
            const baseNext = baseForm.locator('button[type=submit]:not(.ant-btn-loading)')
                .filter({hasText: /^下一步$/});
            const next = form => form.getByRole('button', {name: '下一步', exact: true});
            const selectAfterRejection = async (currentLabel, nextLabel, rejectedLabels) => {
                await baseNext.click();
                await page.getByText('请选择文件数据源后再创建导入任务。', {exact: true}).waitFor();
                assert.equal(state.ingestWizard.requests.length, 0);
                const sourceField = baseForm.locator('.ant-form-item')
                    .filter({has: page.locator('#base_form_datasource_id')});
                await sourceField.locator('.ant-select-content').and(page.getByText(currentLabel, {exact: true}))
                    .waitFor({state: 'hidden'});
                await sourceInput.click();
                const sourceChoices = page.locator('.ant-select-dropdown:visible .ant-select-item-option-content');
                const replacement = sourceChoices.and(page.getByText(nextLabel, {exact: true}));
                await replacement.waitFor();
                for (const label of rejectedLabels) {
                    assert.equal(await sourceChoices.and(page.getByText(label, {exact: true})).count(), 0, label);
                }
                await replacement.click();
            };
            state.ingestWizard = {sources: [legacyImportSource], sourceLists: 0,
                nameChecks: 0, detailRequests: [], requests: []};
            try {
                const sourcesLoaded = page.waitForResponse(response => new URL(response.url()).pathname
                    .endsWith('/ingest/datasources/list'));
                await page.goto(base + '/task/edit');
                await (await sourcesLoaded).finished();
                await sourceInput.click();
                await page.getByText('暂无文件数据源', {exact: true}).waitFor();
                assert.equal(await page.getByText('legacy-kafka', {exact: true}).count(), 0);
                await screenshot(page, 'ingest-no-file-source');

                state.ingestWizard.sources = [legacyImportSource, fileImportSource];
                await page.reload();
                await baseForm.getByText('fixture-source', {exact: true}).waitFor();
                await baseForm.getByRole('textbox', {name: '任务名称'}).fill('import_fixture');
                await choose(baseForm.locator('#base_form_ingestion_option_graphspace'), '默认图空间');
                await choose(baseForm.locator('#base_form_ingestion_option_graph'), '记忆图');
                // The list keeps reporting FILE after the details of the two earlier sources return HDFS.
                state.ingestWizard.sources.push(alternateImportSource);
                await selectAfterRejection(fileImportSource.datasource_name, alternateImportSource.datasource_name,
                    [fileImportSource.datasource_name]);
                state.ingestWizard.sources.push(latestImportSource);
                await selectAfterRejection(alternateImportSource.datasource_name, latestImportSource.datasource_name,
                    [fileImportSource.datasource_name, alternateImportSource.datasource_name]);
                assert.equal(state.ingestWizard.sourceLists, 4);
                assert.equal(await baseForm.getByRole('textbox', {name: '任务名称'}).inputValue(), 'import_fixture');
                await baseNext.click();
                const fields = page.locator('form#field_form');
                await fields.getByRole('treeitem', {name: /^name/}).locator('.ant-tree-checkbox').click();
                await fields.getByRole('button', {name: '请选择源端字段'}).click();
                await next(fields).click();

                const mapping = page.locator('form#mapping_form');
                await page.getByRole('button', {name: '新增顶点映射'}).click();
                const drawer = page.getByRole('dialog', {name: '创建顶点'});
                await choose(drawer.getByRole('combobox').first(), 'Memory');
                await drawer.getByRole('button', {name: '自动匹配'}).click();
                await drawer.getByRole('button', {name: /^确\s*认$/}).click();
                await drawer.waitFor({state: 'hidden'});
                await next(mapping).click();

                const schedule = page.locator('form#schedule_form');
                assert.equal(await schedule.getByRole('radio').count(), 1);
                assert(await schedule.getByRole('radio', {name: '执行一次'}).isChecked());
                await screenshot(page, 'ingest-run-once-schedule');
                const taskPageReady = ['/ingest/tasks/list', '/ingest/metrics/task'].map(endpoint =>
                    page.waitForResponse(response => new URL(response.url()).pathname.endsWith(endpoint)
                        && response.request().method() === 'GET'));
                await schedule.getByRole('button', {name: /^确\s*认$/}).click();
                await page.waitForURL(base + '/task');
                for (const response of await Promise.all(taskPageReady)) {
                    assert.equal(response.status(), 200);
                    await response.finished();
                }
                assert.equal(state.ingestWizard.requests.length, 1);
                const request = state.ingestWizard.requests[0];
                assert.deepEqual(state.ingestWizard.detailRequests, [1, 3, 4]);
                // Selecting the graph validates the name, then each of the three submissions does so again.
                assert.equal(state.ingestWizard.nameChecks, 4);
                assert.equal(request.task_name, 'import_fixture');
                assert.equal(request.datasource_id, 4);
                assert.equal(request.task_schedule_type, 'ONCE');
                const input = request.ingestion_mapping.structs[0].input;
                assert.equal(input.type, 'FILE');
                assert.deepEqual(input.header, ['name']);
                assert.deepEqual(request.ingestion_mapping.structs[0].vertices[0].field_mapping,
                    {name: 'name'});
            }
            finally { state.ingestWizard = null; }
        });
        await check('profile displays stored remarks and saves a 30-day session', async () => {
            await page.goto(base + '/profile');
            await page.getByTestId('profile-surface').waitFor();
            await page.getByText('None', {exact: true}).waitFor();
            await page.locator('label.ant-radio-button-wrapper').filter({hasText: /^天$/}).click();
            const input = page.getByRole('spinbutton', {name: '闲置退出（天）'});
            await input.fill('30');
            const updated = page.waitForResponse(response => response.url().endsWith('/auth/session')
                && response.request().method() === 'PUT');
            await page.getByRole('button', {name: /保\s*存/}).click();
            assert.equal((await updated).status(), 200);
            assert.deepEqual(state.sessionUpdates, [30 * 86400]);
            await page.locator('label.ant-radio-button-wrapper').filter({hasText: /^小时$/}).click();
            assert.equal(await page.getByRole('spinbutton', {name: '闲置退出（小时）'}).inputValue(), '720');
            await screenshot(page, 'profile-session-units');
        });
        const checkFavoriteGraphSwitch = async (section, favoriteType, screenshotName) => {
            const source = '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/gremlin-collections';
            const destination = '/api/v1.3/graphspaces/DEFAULT/graphs/default_only/gremlin-collections';
            const routePattern = url => [source, destination].some(endpoint => (
                url.pathname === endpoint || url.pathname.startsWith(endpoint + '/')
            ));
            const sourceName = '记忆图收藏';
            const destinationName = '专属图收藏';
            let releaseSource;
            const sourceGate = new Promise(resolve => { releaseSource = resolve; });
            let sourceReads = 0;
            let destinationReads = 0;
            let sourceDeleted = false;
            let destinationDeleted = false;
            const fixture = async route => {
                const request = route.request();
                const url = new URL(request.url());
                const pathname = url.pathname;
                if (request.method() === 'DELETE' && pathname === source + '/31') {
                    await sourceGate;
                    sourceDeleted = true;
                }
                else if (request.method() === 'DELETE' && pathname === destination + '/32') {
                    destinationDeleted = true;
                }
                else if (request.method() === 'GET' && (pathname === source || pathname === destination)) {
                    assert.equal(url.searchParams.get('type'), favoriteType);
                    const isSource = pathname === source;
                    if (isSource) sourceReads += 1;
                    else destinationReads += 1;
                    const records = (isSource ? sourceDeleted : destinationDeleted) ? [] : [{
                        id: isSource ? 31 : 32, name: isSource ? sourceName : destinationName,
                        content: favoriteType === 'ALGORITHM' ? 'PageRank' : 'g.V().limit(1)', create_time: now,
                    }];
                    await route.fulfill({json: {status: 200, data: pageResult(records)}});
                    return;
                }
                else {
                    unexpected.add(`${request.method()} ${pathname}`);
                    await route.fulfill({status: 404, json: {status: 404}});
                    return;
                }
                await route.fulfill({json: {status: 200, data: {}}});
            };
            const row = name => page.getByRole('row').filter({hasText: name});
            const favorites = page.getByRole('tab', {name: '收藏的查询', exact: true});
            const deleteFavorite = async name => {
                await row(name).getByRole('button', {name: /删\s*除/}).click();
                await page.getByRole('dialog').getByRole('button', {name: /确\s*认/}).click();
            };
            await page.route(routePattern, fixture);
            try {
                await page.goto(`${base}/${section}/DEFAULT/hugegraph`);
                await assertUsableControl(favorites);
                await favorites.click();
                await row(sourceName).waitFor();
                await Promise.all([deleteFavorite(sourceName), page.waitForRequest(request => (
                    request.method() === 'DELETE' && new URL(request.url()).pathname === source + '/31'
                ))]);

                const graphSelector = page.getByRole('combobox', {name: '当前图', exact: true});
                await graphSelector.click();
                await page.getByRole('option', {name: /默认空间专属图/}).waitFor({state: 'attached'});
                await graphSelector.press('ArrowDown');
                await graphSelector.press('Enter');
                await page.waitForURL(`**/${section}/DEFAULT/default_only`);
                await favorites.click();
                await row(destinationName).waitFor();
                const before = sourceReads;
                releaseSource();
                await page.getByText('删除成功', {exact: true}).waitFor();
                await page.evaluate(() => new Promise(resolve => requestAnimationFrame(resolve)));
                assert.equal(sourceReads, before, 'Late source mutation must not refetch source favorites');
                assert(await row(destinationName).isVisible());

                const destinationBefore = destinationReads;
                await deleteFavorite(destinationName);
                await row(destinationName).waitFor({state: 'hidden'});
                await page.getByRole('cell', {name: '暂无数据'}).waitFor();
                assert.equal(destinationReads, destinationBefore + 1, 'Current graph mutation must refresh favorites');
                await screenshot(page, screenshotName);
            }
            finally {
                releaseSource();
                await page.unroute(routePattern, fixture);
            }
        };
        await check('late algorithm favorites keep the selected graph', () =>
            checkFavoriteGraphSwitch('algorithms', 'ALGORITHM', 'algorithm-favorite-scope'));
        await check('late query favorites keep the selected graph', () =>
            checkFavoriteGraphSwitch('gremlin', 'GREMLIN', 'query-favorite-scope'));
        await check('GraphSpace title date and header whitespace navigate exactly to selected space', async () => {
            const card = () => page.locator('.ant-card').filter({ has: page.getByText('记忆库', { exact: true }) }).first();
            for (const target of ['date', 'title', 'whitespace', 'enter']) {
                await page.goto(base + '/graphspace');
                await card().waitFor();
                if (target === 'date')
                    await card().getByText(/2026-10-15/).click();
                else if (target === 'title')
                    await card().getByText('记忆库', { exact: true }).click();
                else if (target === 'enter')
                    await card().getByText('进入图空间', {exact: true}).click();
                else
                    // This case intentionally checks the noninteractive header hit area.
                    await card().locator('.ant-card-head').click({ position: { x: 12, y: 12 } });
                await page.waitForURL('**/graphspace/soc_graph');
            }
        });
        await check('dense schema card keeps type names readable and opens the full schema', async () => {
            await page.goto(base + '/graphspace');
            const space = page.locator('.ant-card').filter({has: page.getByText('默认图空间', {exact: true})}).first();
            await space.getByText('GraphSpace 名称：DEFAULT', {exact: true}).waitFor();
            await space.getByRole('link', {name: '进入图空间'}).click();
            await page.waitForURL('**/graphspace/DEFAULT');
            const card = page.locator('.ant-card').filter({hasText: '默认空间专属图'}).first();
            await card.getByText('类型较多，点击查看完整关系图', {exact: true}).waitFor();
            for (const name of ['person', 'city', 'company', 'project', 'lives_in', 'works_at', 'owns']) {
                assert(await card.getByText(name, {exact: true}).isVisible(), `${name} is not visible`);
            }
            await screenshot(page, 'dense-schema-card');
            await card.getByRole('button', {name: '查看 默认空间专属图 的 Schema'}).click();
            await page.waitForURL('**/graphspace/DEFAULT/graph/default_only/meta');
        });
        await check('schema list retries the same page and a failed save preserves the draft', async () => {
            const schemaUrl = /\/api\/v1\.3\/graphspaces\/DEFAULT\/graphs\/hugegraph\/schema\/vertexlabels(?:\?|$)/;
            const pages = [];
            const saves = [];
            const draftName = '待恢复顶点';
            let releaseFailure;
            const failure = new Promise(resolve => { releaseFailure = resolve; });
            const handleSchema = async route => {
                const request = route.request();
                const reply = (status, data, message) => route.fulfill({
                    status, json: {status, data, message},
                });
                if (request.method() === 'POST') {
                    saves.push(request.postDataJSON());
                    if (saves.length === 1) {
                        await failure;
                        return route.abort('failed');
                    }
                    if (saves.length === 2) return reply(503, null, '保存暂时不可用');
                    return reply(200, {name: draftName});
                }
                const pageNo = new URL(request.url()).searchParams.get('page_no');
                if (request.method() !== 'GET' || pageNo === null) return route.fallback();
                pages.push(pageNo);
                if (!['1', '2'].includes(pageNo) || (pageNo === '2' && pages.length === 2)) {
                    return reply(503, null, '列表暂时不可用');
                }
                return reply(200, {total: 20, records: [{
                    name: saves.length === 3 ? draftName : (pageNo === '1' ? '第一页顶点' : '第二页顶点'),
                    properties: [], property_indexes: [], primary_keys: [], id_strategy: 'AUTOMATIC',
                }]});
            };

            await page.route(schemaUrl, handleSchema);
            try {
                await page.goto(base + '/graphspace/DEFAULT/graph/hugegraph/meta');
                await page.getByText('列表模式', {exact: true}).click();
                await page.getByRole('tab', {name: '顶点类型', exact: true}).click();
                await page.getByText('第一页顶点', {exact: true}).waitFor();
                await page.locator('.ant-pagination-item-2').click();
                await page.getByRole('button', {name: '重试 Schema 数据'}).click();
                await page.getByText('第二页顶点', {exact: true}).waitFor();
                assert.deepEqual(pages, ['1', '2', '2']);
                await page.getByText('请求失败：列表暂时不可用', {exact: true}).waitFor({state: 'hidden'});

                const {dialog, name, submit} = await openVertexDraft(page, draftName);
                const pending = page.waitForRequest(request => schemaUrl.test(request.url()) && request.method() === 'POST');
                await submit.click();
                await pending;
                await submit.dispatchEvent('click');
                releaseFailure();
                await page.getByText('操作失败，请检查服务连接后重试。', {exact: true}).waitFor();
                await dialog.locator('.ant-btn-loading').waitFor({state: 'hidden'});
                assert.equal(await name.inputValue(), draftName);
                assert(await dialog.getByRole('button', {name: /取\s*消/}).isEnabled());
                assert.equal(saves.length, 1);
                assert.equal(saves[0].id_strategy, 'AUTOMATIC');
                await screenshot(page, 'failure-schema-save-retry');

                await submit.click();
                const serviceError = page.getByText('保存暂时不可用', {exact: true});
                await serviceError.waitFor();
                await dialog.locator('.ant-btn-loading').waitFor({state: 'hidden'});
                assert.equal(await name.inputValue(), draftName);

                await submit.click();
                await dialog.waitFor({state: 'hidden'});
                await page.getByText(draftName, {exact: true}).waitFor();
                assert.deepEqual(saves, [saves[0], saves[0], saves[0]]);
                assert.deepEqual(pages, ['1', '2', '2', '1']);
                await page.locator('.ant-message-error').first().waitFor({state: 'hidden'});
                await screenshot(page, 'schema-save-recovered');
            }
            finally {
                releaseFailure();
                await page.unroute(schemaUrl, handleSchema);
            }
        });
        await check('GraphSpace menu edit does not navigate and current quota is editable', async () => {
            await page.goto(base + '/graphspace');
            const card = page.locator('.ant-card').filter({ has: page.getByText('记忆库', { exact: true }) }).first();
            await card.getByRole('button', { name: '更多' }).click();
            assert(new URL(page.url()).pathname === '/graphspace');
            await page.getByRole('menuitem', { name: '编辑', exact: true }).click();
            await page.getByRole('dialog').waitFor();
            const quota = page.getByRole('dialog').locator('input[id$="_storage_limit"]');
            await waitForInputValue(page, quota, '10');
            await page.getByRole('dialog').getByText('高级部署与资源限制', { exact: true }).click();
            assert(await quota.isEditable());
            await quota.fill('25');
            assert.equal(await quota.inputValue(), '25');
            assert(new URL(page.url()).pathname === '/graphspace');
            await screenshot(page, 'graphspace-edit');
            await page.getByRole('button', { name: /取\s*消/ }).click();
        });
        await check('late GraphSpace details cannot overwrite a newly opened editor', async () => {
            await page.goto(base + '/graphspace');
            let release;
            state.pendingDetail = new Promise(resolve => release = resolve);
            const staleResponse = page.waitForResponse(response => new URL(response.url()).pathname.endsWith('/graphspaces/DEFAULT') && response.request().method() === 'GET');
            const staleRequest = page.waitForRequest(request => new URL(request.url()).pathname.endsWith('/graphspaces/DEFAULT') && request.method() === 'GET');
            const defaultCard = page.locator('.ant-card').filter({ has: page.getByText('默认图空间', { exact: true }) }).first();
            await defaultCard.getByRole('button', { name: '更多' }).click();
            await page.getByRole('menuitem', { name: '编辑', exact: true }).click();
            await staleRequest;
            assert(await page.getByRole('button', { name: /保\s*存/ }).isDisabled());
            await page.getByRole('button', { name: /取\s*消/ }).click();
            const nextCard = page.locator('.ant-card').filter({ has: page.getByText('记忆库', { exact: true }) }).first();
            await nextCard.getByRole('button', { name: '更多' }).click();
            await page.getByRole('menuitem', { name: '编辑', exact: true }).click();
            const name = page.getByRole('dialog').getByPlaceholder('例如：demo_space（全局唯一）', {exact: true});
            await waitForInputValue(page, name, 'soc_graph');
            release();
            await (await staleResponse).finished();
            await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
            assert.equal(await name.inputValue(), 'soc_graph');
            assert.equal(await page.getByRole('dialog').locator('input[id$="_storage_limit"]').inputValue(), '10');
            await page.getByRole('button', { name: /取\s*消/ }).click();
        });
        await check('import task name validation follows the selected graph', async () => {
            const schemaPath = '**/api/v1.3/graphspaces/DEFAULT/graphs/{hugegraph,default_only}/schema/graphview';
            const schemaReady = route => route.request().method() === 'GET'
                ? route.fulfill({json: {status: 200, data: {vertices: [{id: 'person', label: 'person'}], edges: []}}})
                : route.fallback();
            await page.route(schemaPath, schemaReady);
            try {
                await page.goto(base + '/gremlin/DEFAULT/hugegraph');
                await page.getByRole('button', {name: '执行查询', exact: true}).waitFor();
                await page.goto(base + '/task/edit');
                await page.getByText(/当前目标：DEFAULT \/ hugegraph/).waitFor();

                const name = page.getByRole('textbox', {name: /任务名称/});
                const form = page.locator('form').filter({has: name});
                const graph = form.locator('[id$="_ingestion_option_graph"]');
                const next = form.getByRole('button', {name: '下一步', exact: true});
                await name.fill(importTaskName);
                await name.press('Tab');
                await form.getByText('任务名重复', {exact: true}).waitFor();
                assert.equal(await name.getAttribute('aria-invalid'), 'true');
                const duplicate = await form.ariaSnapshot();
                await screenshot(page, 'import-task-name-duplicate');

                state.importNameUnavailable = true;
                await graph.click();
                await page.locator('.ant-select-dropdown:visible').getByText('默认空间专属图', {exact: true}).click();
                await page.getByText(/当前目标：DEFAULT \/ default_only/).waitFor();
                await form.getByText('重名检查失败', {exact: true}).waitFor();
                assert.equal(await name.inputValue(), importTaskName);
                const unavailable = await form.ariaSnapshot();
                await screenshot(page, 'import-task-name-unavailable');

                state.importNameUnavailable = false;
                await next.click();
                await page.getByRole('heading', {name: '选择源端字段', exact: true}).waitFor();
                await page.getByText('fixture_name', {exact: true}).waitFor();
                assert.deepEqual(state.importNameChecks, [
                    {graphspace: 'DEFAULT', graph: 'hugegraph', name: importTaskName, status: 200},
                    {graphspace: 'DEFAULT', graph: 'default_only', name: importTaskName, status: 503},
                    {graphspace: 'DEFAULT', graph: 'default_only', name: importTaskName, status: 200},
                ]);
                const nextStep = await page.getByRole('heading', {name: '选择源端字段', exact: true}).ariaSnapshot();
                fs.writeFileSync(path.join(output, 'import-task-name-validation.aria.yml'),
                    [duplicate, unavailable, nextStep].join('\n---\n'));
                await screenshot(page, 'import-task-name-available');
            }
            finally {
                state.importNameUnavailable = false;
                await page.unroute(schemaPath, schemaReady);
            }
        });
        await check('Graph context switches via actual header selectors', async () => {
            await page.goto(base + '/gremlin/DEFAULT/hugegraph');
            const execute = page.getByRole('button', {name: '执行查询', exact: true});
            await execute.waitFor();
            const spaceSelector = page.getByRole('combobox', { name: '当前 GraphSpace', exact: true });
            await spaceSelector.click();
            // Ant Design virtualizes options; its accessible option nodes are not click targets.
            await page.getByRole('option', {name: /记忆库/}).waitFor({state: 'attached'});
            await spaceSelector.press('ArrowDown');
            await spaceSelector.press('Enter');
            await page.waitForURL('**/gremlin?selectGraphspace=soc_graph');
            await execute.waitFor({state: 'detached'});
            const graphSelector = page.getByRole('combobox', { name: '当前图', exact: true });
            await graphSelector.click();
            await page.getByRole('option', {name: /测试图/}).waitFor({state: 'attached'});
            await graphSelector.press('ArrowDown');
            const ready = page.waitForResponse(response => response.request().method() === 'GET'
                && new URL(response.url()).pathname === '/api/v1.3/graphspaces/soc_graph/graphs/second/schema/propertykeys');
            await graphSelector.press('Enter');
            await page.waitForURL('**/gremlin/soc_graph/second');
            await (await ready).finished();
            // URL changes precede context/draft restoration. Wait for the public
            // action to be enabled and stable before editing the new graph's draft.
            await execute.click({trial: true});
            await page.locator('.cm-content').fill('g.V().limit(2)');
            await execute.click();
            await page.getByRole('group', {name: '节点：当前结果 2；全图总数未获取', exact: true}).waitFor();
            await screenshot(page, 'graph-context-switch');

            await page.goto(base + '/algorithms/DEFAULT/hugegraph');
            const olap = page.getByRole('tab', {name: 'OLAP 全图计算', exact: true});
            await olap.click();
            await page.waitForURL('**/algorithms/DEFAULT/hugegraph?engine=olap');
            await spaceSelector.click();
            await page.getByRole('option', {name: /记忆库/}).waitFor({state: 'attached'});
            await spaceSelector.press('ArrowDown');
            await spaceSelector.press('Enter');
            await page.waitForURL('**/algorithms?selectGraphspace=soc_graph&engine=olap');
            await olap.waitFor({state: 'detached'});
            await graphSelector.click();
            await page.getByRole('option', {name: /测试图/}).waitFor({state: 'attached'});
            await graphSelector.press('ArrowDown');
            await graphSelector.press('Enter');
            await page.waitForURL('**/algorithms/soc_graph/second?engine=olap');
            await olap.waitFor();
            assert.equal(await olap.getAttribute('aria-selected'), 'true');
        });
        await check('partial import failure shows acknowledged writes and recovery guidance', async () => {
            await page.goto(base + '/gremlin/DEFAULT/hugegraph');
            const upload = page.locator('input[type=file]');
            await upload.waitFor({state: 'attached'});
            assert(await upload.isEnabled());
            await upload.setInputFiles({name: 'import.json',
                mimeType: 'application/json', buffer: Buffer.from('{"vertices":[],"edges":[]}')});
            await page.getByRole('dialog', {name: '确认导入图数据'}).getByRole('button', {name: /确\s*认/}).click();
            await page.getByText(partialImportMessage, {exact: true}).waitFor();
            assert.equal(state.partialImportRequests, 1);
            await screenshot(page, 'import-failure-progress');
        });
        await check('canvas JSON upload targets the selected graph import endpoint', async () => {
            const expectedPath = '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/import';
            const payload = JSON.stringify({vertices: [{id: '1', label: 'Memory', properties: {name: '1'}}], edges: []});
            let uploads = 0;
            const handler = async route => {
                const request = route.request();
                assert.equal(new URL(request.url()).pathname, expectedPath);
                assert.equal(request.method(), 'POST');
                assert.match(request.headers()['content-type'], /^multipart\/form-data; boundary=/);
                assert(request.postData().includes(payload), 'Multipart request must contain the exported JSON');
                uploads++;
                await route.fulfill({status: 200, contentType: 'application/json',
                    body: JSON.stringify({status: 200, data: JSON.parse(payload)})});
            };
            await page.route('**/api/v*/**/import', handler);
            try {
                await page.goto(base + '/gremlin/DEFAULT/hugegraph');
                await page.getByText('尚未执行图查询，点击执行查询查看结果', {exact: true}).waitFor();
                const upload = page.locator('input[type=file]').first();
                await upload.setInputFiles({name: 'canvas.json', mimeType: 'application/json', buffer: Buffer.from(payload)});
                const dialog = page.getByRole('dialog', {name: '确认导入图数据'});
                await dialog.getByText(/导入会向 DEFAULT \/ hugegraph 写入点和边/).waitFor();
                await dialog.getByRole('button', {name: /取\s*消/}).click();
                assert.equal(uploads, 0, 'Cancelling must not upload or write graph data');
                await dialog.waitFor({state: 'hidden'});
                await upload.setInputFiles({name: 'canvas.json', mimeType: 'application/json', buffer: Buffer.from(payload)});
                await dialog.getByRole('button', {name: /确\s*认/}).click();
                await page.getByText('导入成功', {exact: true}).first().waitFor();
                assert.equal(uploads, 1);
            }
            finally {
                await page.unroute('**/api/v*/**/import', handler);
            }
        });
        const verifyLateCanvasUpload = async ({space, graph, graphLabel, navigation = 'selector', resultStatus = 200}) => {
            let release;
            let received;
            let delayedResponse;
            const requestReceived = new Promise(resolve => { received = resolve; });
            const gate = new Promise(resolve => { release = resolve; });
            const payload = {vertices: [{id: 'late-A', label: 'Memory', properties: {name: 'A'}}], edges: []};
            const newerPayload = {vertices: [{id: 'newer-B', label: 'Memory', properties: {name: 'B'}}], edges: []};
            const handler = async route => {
                const request = route.request();
                assert.equal(new URL(request.url()).pathname,
                    '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/import');
                const delayed = request.postData().includes('filename="older.json"');
                if (delayed) {
                    const body = resultStatus === 200
                        ? {status: 200, data: payload, message: 'Success'}
                        : {status: resultStatus, message: partialImportMessage};
                    delayedResponse = gate.then(() => route.fulfill({status: resultStatus,
                        contentType: 'application/json', body: JSON.stringify(body)}));
                    received(request);
                    return delayedResponse;
                }
                assert(request.postData().includes('filename="newer.json"'));
                await route.fulfill({status: 200, contentType: 'application/json',
                    body: JSON.stringify({status: 200, data: newerPayload})});
            };
            await page.route('**/api/v*/**/import', handler);
            try {
                const graphSelector = page.getByRole('combobox', {name: '当前图', exact: true});
                const spaceSelector = page.getByRole('combobox', {name: '当前 GraphSpace', exact: true});
                const chooseOption = async (selector, label) => {
                    await selector.click();
                    const option = page.locator('.ant-select-dropdown:not(.ant-select-dropdown-hidden) .ant-select-item-option')
                        .getByText(label, {exact: true});
                    await option.click();
                    await option.waitFor({state: 'hidden'});
                };
                const chooseGraph = label => chooseOption(graphSelector, label);
                const originalRoute = '/gremlin/DEFAULT/hugegraph';
                const nextRoute = `/gremlin/${space}/${graph}`;
                const schemaRoute = `/graphspace/${space}/schema`;
                if (navigation === 'schema-history') {
                    await page.goto(base + schemaRoute);
                    await chooseOption(spaceSelector, 'DEFAULT');
                    await page.waitForURL('**/graphspace/DEFAULT');
                    await chooseGraph('记忆图');
                    await page.waitForURL('**/graphspace/DEFAULT/graph/hugegraph/detail');
                    await page.locator(`nav a[href="${originalRoute}"]`).click();
                    await page.waitForURL('**' + originalRoute);
                } else if (navigation === 'history') {
                    await page.goto(base + nextRoute);
                    await chooseGraph('记忆图');
                    await page.waitForURL('**' + originalRoute);
                } else {
                    await page.goto(base + originalRoute);
                }
                await page.getByText('尚未执行图查询，点击执行查询查看结果', {exact: true}).waitFor();
                const upload = page.locator('input[type=file]').first();
                await upload.setInputFiles({
                    name: 'older.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(payload)),
                });
                const dialog = page.getByRole('dialog', {name: '确认导入图数据'});
                await dialog.getByRole('button', {name: /确\s*认/}).click();
                const uploadRequest = await requestReceived;
                await dialog.waitFor({state: 'hidden'});

                await upload.setInputFiles({name: 'newer.json', mimeType: 'application/json',
                    buffer: Buffer.from(JSON.stringify(newerPayload))});
                await dialog.getByRole('button', {name: /确\s*认/}).click();
                const success = page.locator('.ant-message').getByText('导入成功', {exact: true});
                await success.waitFor();
                await success.waitFor({state: 'hidden'});
                assert.equal(uploadRequest.failure(), null);
                const warning = page.getByText('导入结果未确认，请先检查 DEFAULT / hugegraph 再重试', {exact: true});
                const confirmed = page.locator('.ant-message-success')
                    .getByText('已成功导入至 DEFAULT / hugegraph', {exact: true});
                if (navigation === 'schema-history') {
                    await page.evaluate(() => window.history.go(-3));
                    await page.waitForURL('**' + schemaRoute);
                    await warning.waitFor();
                    assert.equal(await warning.count(), 1, 'History to another GraphSpace schema must warn once');
                    return;
                }
                if (navigation === 'same-graph-link' || navigation === 'settled-after-link') {
                    const route = '/algorithms/DEFAULT/hugegraph';
                    await page.locator(`nav a[href="${route}"]`).click();
                    await page.waitForURL('**' + route);
                    await page.getByRole('tab', {name: 'OLAP 全图计算', exact: true}).waitFor();
                    assert.equal(await warning.count(), 0, 'An analysis page change on the same graph must not warn');
                    if (navigation === 'settled-after-link') {
                        release();
                        const response = await uploadRequest.response();
                        assert(response, 'The import must be able to settle after the canvas unmounts');
                        assert.equal(await response.finished(), null);
                        const [expected, unexpectedNotice] = resultStatus === 200
                            ? [confirmed, warning] : [warning, confirmed];
                        await expected.waitFor();
                        assert.equal(await expected.count(), 1, 'A detached settlement must show its outcome once');
                        assert.equal(await unexpectedNotice.count(), 0);
                        await expected.waitFor({state: 'hidden'});
                    }
                    await chooseGraph('默认空间专属图');
                    await page.waitForURL('**/algorithms/DEFAULT/default_only');
                    await page.getByRole('tab', {name: 'OLAP 全图计算', exact: true}).waitFor();
                    if (navigation === 'same-graph-link') {
                        await warning.waitFor();
                        assert.equal(await warning.count(), 1, 'The later graph change must show the original import warning');
                        assert.equal(uploadRequest.failure(), null);
                        release();
                        const response = await uploadRequest.response();
                        assert.equal(await response.finished(), null);
                    } else {
                        assert.equal(await warning.count(), 0, 'A settled import must not warn on the next graph change');
                    }
                    await page.evaluate(() => new Promise(resolve =>
                        requestAnimationFrame(() => requestAnimationFrame(resolve))));
                    if (navigation === 'same-graph-link') {
                        assert.equal(await warning.count(), 1, 'A previously reported import must not warn on settlement');
                    }
                    const confirmsEarlierWarning = navigation === 'same-graph-link' && resultStatus === 200;
                    if (confirmsEarlierWarning) await confirmed.waitFor();
                    assert.equal(await confirmed.count(), confirmsEarlierWarning ? 1 : 0,
                        'Only a successful response may confirm an earlier warning');
                    assert.equal(await success.count(), 0, 'The departed canvas must not publish its late result');
                    return;
                }
                if (space === 'DEFAULT' && navigation === 'selector') {
                    await chooseGraph('记忆图');
                    assert.equal(new URL(page.url()).pathname, originalRoute);
                    assert.equal(await warning.count(), 0, 'Selecting the current graph must not warn');
                    assert.equal(uploadRequest.failure(), null);
                } else if (space !== 'DEFAULT') {
                    await spaceSelector.click();
                    await page.getByRole('option', {name: /记忆库/}).waitFor({state: 'attached'});
                    await spaceSelector.press('ArrowDown');
                    await spaceSelector.press('Enter');
                    await page.waitForURL(`**/gremlin?selectGraphspace=${space}`);
                    await warning.waitFor();
                    assert.equal(await warning.count(), 1, 'A GraphSpace switch must show one warning');
                }
                const endpoint = `/api/v1.3/graphspaces/${space}/graphs/${graph}`;
                const ready = page.waitForResponse(response => response.request().method() === 'GET'
                    && new URL(response.url()).pathname === endpoint + '/schema/propertykeys');
                if (navigation === 'history') await page.goBack();
                else await chooseGraph(graphLabel);
                await page.waitForURL('**' + nextRoute);
                if (space === 'DEFAULT') {
                    await warning.waitFor();
                    assert.equal(await warning.count(), 1, 'A graph switch must show one warning for the old import');
                }
                await (await ready).finished();
                const execute = page.getByRole('button', {name: '执行查询', exact: true});
                await execute.click({trial: true});
                await page.locator('.cm-content').fill('g.V().limit(2)');
                const query = page.waitForResponse(response => response.request().method() === 'POST'
                    && new URL(response.url()).pathname === endpoint + '/gremlin-query');
                await execute.click();
                assert.equal((await query).status(), 200);
                const result = page.getByRole('group', {name: '节点：当前结果 2；全图总数未获取', exact: true});
                await result.waitFor();
                release();
                const response = await uploadRequest.response();
                const completionError = response && await response.finished();
                if (!response || completionError) {
                    assert.equal(uploadRequest.failure()?.errorText, 'net::ERR_ABORTED');
                }
                await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
                assert(await result.isVisible(), 'The current graph result must survive the old upload response');
                assert.equal(await page.getByText('导入成功', {exact: true}).count(), 0);
                if (space === 'DEFAULT') {
                    await warning.waitFor({state: 'hidden'});
                    if (navigation === 'history') await page.goForward();
                    else await chooseGraph('记忆图');
                    await page.waitForURL('**' + originalRoute);
                    assert.equal(await page.getByText(/^导入结果未确认/).count(), 0,
                        'A graph change without an active upload must not warn');
                }
            }
            finally {
                release();
                await delayedResponse;
                await page.unroute('**/api/v*/**/import', handler);
            }
        };
        await check('late canvas upload cannot replace the newly selected graph result', async () => {
            await verifyLateCanvasUpload({space: 'soc_graph', graph: 'second', graphLabel: '测试图'});
            await verifyLateCanvasUpload({space: 'DEFAULT', graph: 'default_only', graphLabel: '默认空间专属图'});
            await verifyLateCanvasUpload({space: 'DEFAULT', graph: 'default_only', navigation: 'history'});
            await verifyLateCanvasUpload({space: 'DEFAULT', graph: 'hugegraph', navigation: 'same-graph-link'});
            await verifyLateCanvasUpload({
                space: 'DEFAULT', graph: 'hugegraph', navigation: 'same-graph-link', resultStatus: 400,
            });
            await verifyLateCanvasUpload({space: 'DEFAULT', graph: 'hugegraph', navigation: 'settled-after-link'});
            await verifyLateCanvasUpload({
                space: 'DEFAULT', graph: 'hugegraph', navigation: 'settled-after-link', resultStatus: 400,
            });
            await verifyLateCanvasUpload({space: 'soc_graph', navigation: 'schema-history'});
        });
    }

    async function queryAndCanvas({page, state}) {
        await login({page, state});
        await check('query and algorithm retain vertex labels when edge metadata fails', async () => {
            const fields = [];
            for (const [entry, space, graph, vertexLabel] of [
                ['gremlin', 'DEFAULT', 'hugegraph', 'query_fixture_person'],
                ['algorithms', 'soc_graph', 'second', 'algorithm_fixture_person'],
            ]) {
                const prefix = "/api/v1.3/graphspaces/" + space + "/graphs/" + graph;
                const edgePath = prefix + '/schema/edgelabels';
                const vertexPath = prefix + '/schema/vertexlabels';
                const algorithmPath = prefix + '/algorithms/oltp/allshortestpaths';
                const routeMatch = url => [edgePath, vertexPath, algorithmPath].includes(url.pathname);
                let release;
                const pendingLabels = new Promise(resolve => { release = resolve; });
                const fixture = async route => {
                    const request = route.request();
                    const url = new URL(request.url());
                    if (url.pathname === algorithmPath) {
                        assert.equal(request.method(), 'POST');
                        const {source, target} = request.postDataJSON();
                        assert.deepEqual([source, target], ['1', '2']);
                        await route.fulfill({json: {status: 200, data: {graph_view: {
                            vertices: [{id: '1', label: vertexLabel, properties: {}}],
                            edges: [],
                        }}}});
                        return;
                    }
                    assert.equal(request.method(), 'GET');
                    assert.equal(url.searchParams.get('page_size'), '-1');
                    await pendingLabels;
                    if (url.pathname === edgePath) {
                        await route.abort('failed');
                        return;
                    }
                    await route.fulfill({json: {status: 200, data: {records: [{
                        name: vertexLabel, id_strategy: 'CUSTOMIZE_STRING', properties: [],
                    }]}}});
                };
                await page.route(routeMatch, fixture);
                try {
                    // Hold both responses until both requests have been sent.
                    await Promise.all([
                        page.waitForRequest(request => new URL(request.url()).pathname === edgePath),
                        page.waitForRequest(request => new URL(request.url()).pathname === vertexPath),
                        page.goto(base + '/' + entry + '/' + space + '/' + graph),
                    ]);
                    release();

                    if (entry === 'gremlin') {
                        await page.locator('.cm-content').fill('g.V()');
                        await page.getByRole('button', {name: '执行查询', exact: true}).click();
                    } else {
                        await page.getByPlaceholder('算法查询', {exact: true}).fill('查找最短路径');
                        const shortest = page.getByText('查找最短路径', {exact: true}).first();
                        await shortest.click();
                        await page.getByPlaceholder(/1:marko/).fill('1');
                        await page.getByPlaceholder(/2:lop/).fill('2');
                        const panel = shortest.locator('xpath=ancestor::*[contains(@class,"ant-collapse-item")][1]');
                        await panel.getByRole('button', {name: '运行', exact: true}).click();
                    }
                    await page.getByRole('group', {name: '节点：当前结果 1；全图总数未获取', exact: true}).waitFor();
                    // The failed edge request can leave a fading message layer over the hover menu.
                    // Wait before opening it so an intercepted pointer cannot close the menu.
                    await page.locator('.ant-message-list-content:visible').first().waitFor({state: 'hidden'});
                    await page.getByRole('button', {name: /新建$/}).hover();
                    await page.getByRole('menuitem', {name: '新增顶点', exact: true}).click();
                    const drawer = page.getByRole('dialog', {name: '添加顶点', exact: true});
                    const labels = drawer.getByRole('combobox', {name: /顶点类型/});
                    await labels.click();
                    await page.getByRole('option', {name: vertexLabel, exact: true}).waitFor({state: 'attached'});
                    await labels.press('Enter');
                    await drawer.getByPlaceholder('请输入ID值', {exact: true}).waitFor();
                    fields.push(await drawer.ariaSnapshot());
                    await page.locator('.ant-message-error').waitFor({state: 'hidden'});
                    await screenshot(page, entry + '-parallel-schema-labels');
                    await drawer.getByRole('button', {name: /取\s*消/}).click();
                }
                finally {
                    release();
                    await page.unroute(routeMatch, fixture);
                }
            }
            fs.writeFileSync(path.join(output, 'parallel-schema-labels.aria.yml'), fields.join('\n---\n'));
        });
        await check('unloaded Vermeer statistics gives a scoped graph compute entry', async () => {
            state.statisticsScenario = true;
            await page.goto(base + '/graphspace/soc_graph');
            const card = page.locator('.ant-card').filter({has: page.getByTitle('soc_graph-测试图', {exact: true})});
            await card.waitFor();
            const select = card.getByRole('button', {name: '选择点边统计来源'});
            await assertUsableControl(select);
            await select.click();
            await page.getByRole('menuitem', {name: '图计算统计（已加载快照）'}).click();
            const guidance = card.getByRole('status');
            await guidance.getByText('请先将此图加载到 Vermeer，再采集图计算统计', {exact: true}).waitFor();
            const open = guidance.getByRole('link', {name: '前往图计算', exact: true});
            await assertUsableControl(open);
            await screenshot(page, 'vermeer-statistics-load-guidance');
            await open.click();
            await page.waitForURL('**/algorithms/soc_graph/second?engine=olap');
            await page.getByRole('button', {name: '加载到图计算', exact: true}).waitFor();
            assert.equal(await page.getByRole('tab', {name: 'OLAP 全图计算'}).getAttribute('aria-selected'), 'true');
            state.statisticsScenario = false;
        });
        await check('generated query editor keeps undo after failure and cancellation', async () => {
            const endpoint = '**/DEFAULT/graphs/hugegraph/';
            const generated = 'g.V().limit(3)';
            const held = [Promise.withResolvers(), Promise.withResolvers()];
            const requests = [];
            let generations = 0;
            const config = route => route.fulfill({
                json: {status: 200, data: {available: true, custom_available: true, model: 'fixture model'}},
            });
            const stream = route => {
                assert.equal(route.request().postDataJSON().source, 'shared');
                generations++;
                return route.fulfill({contentType: 'text/event-stream', body: 'data: '
                    + JSON.stringify({type: 'result', query: generated, language: 'gremlin', valid: true}) + '\n\n'});
            };
            const query = async route => {
                if (route.request().method() !== 'POST') return route.fallback();
                const attempt = requests.push(route.request().postDataJSON().content);
                if (attempt === 1) {
                    return route.fulfill({json: {status: 200, data: {type: 'VERTEX',
                        graph_view: {vertices: [], edges: []}, table_view: {header: [], rows: []},
                        json_view: {data: []}}}});
                }
                assert(attempt <= 3);
                await held[attempt - 2].promise;
                if (attempt === 3) return route.abort().catch(() => {});
                return route.fulfill({status: 503,
                    json: {status: 503, message: 'Fixture query temporarily unavailable'}});
            };
            const routes = [['text2gql/config', config], ['text2gql/stream', stream], ['gremlin-query', query]];
            for (const [suffix, handler] of routes) await page.route(endpoint + suffix, handler);
            try {
                await page.goto(base + '/gremlin/DEFAULT/hugegraph');
                const editor = page.getByRole('textbox', {name: 'Gremlin 查询编辑器'});
                const textEquals = expected => page.waitForFunction(value => (
                    [...document.querySelectorAll('.cm-editor .cm-line')]
                        .map(line => line.textContent).join('\n') === value
                ), expected);
                const waitingForQuery = () => page.waitForRequest(request => (
                    request.method() === 'POST' && request.url().endsWith('/gremlin-query')
                ));
                const editable = enabled => page.waitForFunction(value => (
                    document.querySelector('.cm-content')?.getAttribute('contenteditable') === String(value)
                ), enabled);
                const undo = await page.evaluate(() => (
                    navigator.platform.includes('Mac') ? 'Meta+z' : 'Control+z'
                ));
                const previous = 'g.V().limit(10)';
                await editable(true);
                await editor.focus();
                await page.keyboard.press('ControlOrMeta+a');
                await page.keyboard.insertText(previous);
                await textEquals(previous);
                for (let i = 'g.V()'.length; i < previous.length; i++) {
                    await page.keyboard.press('Shift+ArrowLeft');
                }
                await page.keyboard.press('Backspace');
                await textEquals('g.V()');
                await page.locator('#text2gql-question').fill('Show fixture vertices');
                await Promise.all([
                    waitingForQuery(),
                    page.getByRole('button', {name: '生成并查询'}).click(),
                ]);
                await textEquals(generated);
                await editable(true);
                await editor.focus();
                await page.keyboard.press(undo);
                assert.equal((await page.locator('.cm-editor .cm-line').allTextContents()).join('\n'), generated);

                for (const [index, suffix] of ['.count()', '.id()'].entries()) {
                    const expected = generated + suffix;
                    await editor.focus();
                    await page.keyboard.press('End');
                    await page.keyboard.insertText(suffix);
                    await textEquals(expected);
                    await page.keyboard.press('Shift+ArrowLeft');
                    const originalView = await page.locator('.cm-editor').elementHandle();
                    await Promise.all([waitingForQuery(), page.keyboard.press('Control+Enter')]);
                    await editable(false);
                    assert.equal(await editor.getAttribute('aria-readonly'), 'true');
                    assert.equal(await originalView.evaluate(node => node.isConnected), true);
                    await page.keyboard.insertText('blocked');
                    await page.keyboard.press(undo);
                    await page.keyboard.press('Control+Enter');
                    await textEquals(expected);
                    assert.deepEqual(requests, [generated, generated + '.count()', generated + '.id()'].slice(0, index + 2));
                    if (index === 0) {
                        held[0].resolve();
                        await page.getByText(/Fixture query temporarily unavailable/).first().waitFor();
                        await editable(true);
                        assert.equal(await editor.evaluate(node => node === document.activeElement), true);
                    }
                    else {
                        await page.locator('#queryBar').getByRole('button', {name: /^取\s*消$/}).click();
                        await page.getByText(/已取消等待和后续自动执行/).waitFor();
                    }
                    await editable(true);
                    assert.equal(await originalView.evaluate(node => node.isConnected), true);
                    assert.equal(await editor.evaluate(node => node === document.activeElement), true);
                    await page.waitForFunction(() => getSelection().toString() === ')');
                    await page.keyboard.press(undo);
                    await textEquals(generated);
                    await page.screenshot({path: path.join(output,
                        `query-editor-after-${index === 0 ? 'failure' : 'cancel'}.png`)});
                }
                assert.equal(generations, 1);
            }
            finally {
                for (const gate of held) gate.resolve();
                for (const [suffix, handler] of routes) await page.unroute(endpoint + suffix, handler);
            }
        });
        await check('core query actions are usable at desktop and compact widths', async () => {
            for (const width of [1440, 1024]) {
                await page.setViewportSize({width, height: 1000});
                const ready = page.waitForResponse(response => response.request().method() === 'GET'
                    && new URL(response.url()).pathname === '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/schema/propertykeys');
                await page.goto(base + '/gremlin/DEFAULT/hugegraph');
                await (await ready).finished();
                await page.getByText('尚未执行图查询，点击执行查询查看结果', {exact: true}).waitFor();
                await page.locator('.cm-content').fill('g.V()');
                const run = page.getByRole('button', {name: '执行查询', exact: true});
                const clear = page.getByRole('button', {name: /^清\s*空$/});
                await assertUsableControl(run);
                await assertUsableControl(clear);
                await assertNoHorizontalOverflow(page);
                await screenshot(page, `query-core-${width}`);
                await run.click();
                await page.getByRole('group', {name: '节点：当前结果 1；全图总数未获取', exact: true}).waitFor();
                await clear.click();
                await page.locator('.cm-content .cm-placeholder').waitFor({state: 'visible'});
                assert.equal(await run.isEnabled(), false);
            }
            await page.setViewportSize({width: 1440, height: 1000});
        });
        await check('adjacent search ignores outdated edge schema and preserves LONG values', async () => {
            const scope = '**/api/v*/graphspaces/DEFAULT/graphs/hugegraph';
            const searchPatterns = [`${scope}/schema/**`, `${scope}/gremlin-query`];
            const requests = [];
            let currentEdgeRequests = 0;
            let releaseOldEdge;
            const oldEdge = new Promise(resolve => { releaseOldEdge = resolve; });
            const serveSearch = async route => {
                const request = route.request();
                const endpoint = new URL(request.url()).pathname.split('/graphs/hugegraph/')[1];
                let data;
                if (endpoint === 'schema/propertykeys') {
                    data = {records: [
                        {name: 'counter', data_type: 'LONG'}, {name: 'retired', data_type: 'TEXT'},
                        {name: 'score', data_type: 'INT'}, {name: 'rating', data_type: 'BYTE'},
                    ]};
                }
                else if (endpoint === 'schema/vertexlabels/Memory/link') {
                    data = ['previous', 'current'];
                }
                else if (endpoint === 'schema/edgelabels/previous') {
                    await oldEdge;
                    data = {properties: [{name: 'retired'}]};
                }
                else if (endpoint === 'schema/edgelabels/current') {
                    if (++currentEdgeRequests === 1) {
                        await route.fulfill({json: {status: 503}});
                        return;
                    }
                    data = {properties: [{name: 'counter'}, {name: 'score'}, {name: 'rating'}]};
                }
                else if (endpoint === 'gremlin-query' && request.method() === 'PUT') {
                    requests.push(request.postData());
                    data = {graph_view: {vertices: [], edges: []}};
                }
                else {
                    await route.fallback();
                    return;
                }
                await route.fulfill({json: {status: 200, data}});
            };
            for (const pattern of searchPatterns) {
                await page.route(pattern, serveSearch);
            }
            try {
                const loadSearchGraph = async () => {
                    await page.goto(base + '/gremlin/DEFAULT/hugegraph');
                    await page.locator('.cm-content').fill('g.V()');
                    await page.getByRole('button', {name: '执行查询', exact: true}).click();
                };
                await loadSearchGraph();
                const canvas = page.getByRole('region', {name: '图画布', exact: true});
                const nodeImage = path.join(output, 'adjacent-search-node.png');
                const openSearch = async () => {
                    await canvasReady(page, canvas, nodeImage);
                    const node = await findNode(page, canvas, label => label.includes('Memory'), nodeImage);
                    await page.mouse.click(node.x, node.y, {button: 'right'});
                    await canvas.locator('..').getByRole('menuitem', {name: '查询', exact: true}).click();
                    const drawer = page.locator('.ant-drawer-open').filter({has: page.locator('#edge_label')});
                    await drawer.waitFor({state: 'visible'});
                    return drawer;
                };
                const selectOption = async (drawer, field, value) => {
                    const input = drawer.locator(`#${field}`);
                    await input.click();
                    const listId = await input.getAttribute('aria-controls');
                    const list = page.locator(`[id=${JSON.stringify(listId)}]`);
                    await page.locator('.ant-select-dropdown').filter({has: list}).locator('.ant-select-item-option')
                        .getByText(value, {exact: true}).click();
                };
                const enterCondition = async (drawer, property, value) => {
                    await selectOption(drawer, 'direction', 'OUT');
                    await drawer.getByRole('button', {name: '添加属性', exact: true}).click();
                    await selectOption(drawer, 'conditions_0_key', property);
                    await selectOption(drawer, 'conditions_0_operator', '等于');
                    await drawer.locator('#conditions_0_value').fill(value);
                };
                const drawer = await openSearch();
                const searchButton = {name: /^筛\s*选$/};
                await Promise.all([
                    selectOption(drawer, 'edge_label', 'previous'),
                    page.waitForRequest(request => request.url().endsWith('/edgelabels/previous'), {timeout: 15000}),
                ]);
                assert.equal(await drawer.getByRole('button', searchButton).isDisabled(), true);
                await Promise.all([
                    selectOption(drawer, 'edge_label', 'current'),
                    page.waitForResponse(response => response.url().endsWith('/edgelabels/current'), {timeout: 15000}),
                ]);
                const oldResponse = page.waitForResponse(response => response.url().endsWith('/edgelabels/previous'));
                releaseOldEdge();
                await oldResponse;
                const submit = drawer.getByRole('button', searchButton);
                const failureToast = page.locator('.ant-message-error').getByText('获取边信息失败', {exact: true});
                await failureToast.waitFor();
                assert.equal(await page.locator('.ant-message-error').count(), 1);
                const retry = drawer.getByRole('button', {name: '重试边信息', exact: true});
                await assertUsableControl(retry);
                assert.equal(await submit.isDisabled(), true);
                assert.equal(await drawer.getByRole('button', {name: '添加属性', exact: true}).isDisabled(), true);
                await Promise.all([
                    retry.click(),
                    page.waitForResponse(response => response.url().endsWith('/edgelabels/current'), {timeout: 15000}),
                ]);
                assert.equal(currentEdgeRequests, 2);
                await enterCondition(drawer, 'counter', '');
                await assertUsableControl(submit);
                await submit.click();
                const valueField = drawer.locator('.ant-form-item').filter({has: page.locator('#conditions_0_value')});
                const valueError = valueField.locator('.ant-form-item-explain-error:visible');
                await valueError.first().waitFor();
                assert.equal(await valueError.count(), 1);
                assert.equal(await valueError.first().textContent(), '请输入值');
                assert.equal(requests.length, 0);
                await drawer.locator('#conditions_0_value').fill('9223372036854775808');
                await drawer.getByText(/请输入 -9223372036854775808 到 9223372036854775807/).waitFor();
                assert.equal(requests.length, 0);
                await failureToast.waitFor({state: 'hidden'});
                await screenshot(page, 'adjacent-search-invalid-long');
                await drawer.locator('#conditions_0_value').fill('   ');
                await valueError.filter({hasText: '值不能为空字符'}).waitFor();
                await valueError.filter({hasText: /请输入 -9223372036854775808 到 9223372036854775807/})
                    .waitFor({state: 'hidden'});
                assert.deepEqual(await valueError.allTextContents(), ['值不能为空字符']);
                assert.equal(requests.length, 0);

                for (const value of ['9007199254740992', '9007199254740993']) {
                    if (requests.length) {
                        await loadSearchGraph();
                    }
                    const activeDrawer = requests.length ? await openSearch() : drawer;
                    if (requests.length) {
                        await selectOption(activeDrawer, 'edge_label', 'current');
                        await enterCondition(activeDrawer, 'counter', value);
                    }
                    else {
                        await activeDrawer.locator('#conditions_0_value').fill(value);
                    }
                    await Promise.all([
                        activeDrawer.getByRole('button', searchButton).click(),
                        page.waitForResponse(response => (response.request().method() === 'PUT'
                            && response.url().endsWith('/gremlin-query')), {timeout: 15000}),
                    ]);
                    assert.ok(requests.at(-1).includes(`"value":${value}`), 'LONG must be an exact JSON number');
                    assert.equal(JSON.parse(requests.at(-1)).edge_label, 'current');
                    await activeDrawer.waitFor({state: 'hidden'});
                }
                assert.equal(requests.length, 2);
                assert.notEqual(requests[0], requests[1]);

                await loadSearchGraph();
                const numericDrawer = await openSearch();
                await selectOption(numericDrawer, 'edge_label', 'current');
                await enterCondition(numericDrawer, 'score', '0');
                assert.equal(await numericDrawer.locator('#conditions_0_value').getAttribute('role'), 'spinbutton');
                await numericDrawer.getByRole('button', {name: '添加属性', exact: true}).click();
                await selectOption(numericDrawer, 'conditions_1_key', 'rating');
                await selectOption(numericDrawer, 'conditions_1_operator', '等于');
                const byteInput = numericDrawer.locator('#conditions_1_value');
                await byteInput.fill('-12');
                assert.equal(await byteInput.getAttribute('role'), 'spinbutton');
                await Promise.all([
                    numericDrawer.getByRole('button', searchButton).click(),
                    page.waitForResponse(response => (response.request().method() === 'PUT'
                        && response.url().endsWith('/gremlin-query')), {timeout: 15000}),
                ]);
                assert.equal(requests.length, 3);
                assert.deepEqual(JSON.parse(requests.at(-1)).conditions, [
                    {key: 'score', operator: 'eq', value: 0},
                    {key: 'rating', operator: 'eq', value: -12},
                ]);
                await numericDrawer.waitFor({state: 'hidden'});
            }
            finally {
                releaseOldEdge();
                for (const pattern of searchPatterns) {
                    await page.unroute(pattern, serveSearch);
                }
            }
        });
        await check('Cypher preserves rows in the table and JSON and can recover from failure', async () => {
            state.cypherEnabled = true;
            await page.goto(base + '/gremlin/DEFAULT/hugegraph?language=cypher');
            const editor = page.locator('.cm-content');
            const run = page.getByRole('button', {name: '执行查询', exact: true});
            await editor.fill(cypherQuery);
            await assertUsableControl(run);
            await run.click();
            await page.getByRole('group', {name: '节点：当前结果 2；全图总数未获取', exact: true}).waitFor();
            await page.getByRole('group', {name: '边：当前结果 1；全图总数未获取', exact: true}).waitFor();
            await screenshot(page, 'cypher-record-graph');

            const tableTab = page.getByRole('tab', {name: /表格/});
            await tableTab.focus();
            await page.keyboard.press('Enter');
            assert.equal(await tableTab.getAttribute('aria-selected'), 'true');
            const resultPanel = async tab => {
                const controls = await tab.getAttribute('aria-controls');
                assert.ok(controls);
                return page.getByRole('tabpanel').and(page.locator(`[id=${JSON.stringify(controls)}]`));
            };
            const tablePanel = await resultPanel(tableTab);
            assert.deepEqual(await tablePanel.getByRole('columnheader').allTextContents(),
                ['id', 'rel', 'friend.name', 'type']);
            const rows = tablePanel.locator('tbody > tr[data-row-key]');
            assert.equal(await rows.count(), 2);
            assert.notEqual(await rows.nth(0).getAttribute('data-row-key'), await rows.nth(1).getAttribute('data-row-key'));
            for (const row of await rows.all()) {
                assert.deepEqual(await row.getByRole('cell').allTextContents(),
                    [JSON.stringify(cypherStart), JSON.stringify(cypherEdge), 'Vadas', '1']);
            }
            fs.writeFileSync(path.join(output, 'cypher-record-table.aria.yml'), await tablePanel.ariaSnapshot());
            await screenshot(page, 'cypher-record-table');

            const jsonTab = page.getByRole('tab', {name: /JSON/});
            await jsonTab.click();
            assert.equal(await jsonTab.getAttribute('aria-selected'), 'true');
            const jsonPanel = await resultPanel(jsonTab);
            assert.deepEqual(await jsonPanel.locator('.json-viewer-key').filter({hasText: '"friend.name"'}).allTextContents(),
                ['"friend.name": ', '"friend.name": ']);
            await screenshot(page, 'cypher-record-json');

            await editor.fill(invalidCypherQuery);
            await run.click();
            await page.getByRole('tabpanel', {name: /图$/})
                .getByText(cypherFailureMessage, {exact: true}).waitFor();
            assert.equal(await page.locator('.json-viewer').count(), 0);
            await screenshot(page, 'cypher-record-error');

            await editor.fill(cypherQuery);
            await run.click();
            await page.getByRole('group', {name: '节点：当前结果 2；全图总数未获取', exact: true}).waitFor();
            await jsonTab.click();
            await jsonPanel.locator('.json-viewer-key').filter({hasText: '"friend.name"'}).first().waitFor();
            assert.equal(await jsonPanel.locator('.json-viewer-key').filter({hasText: '"friend.name"'}).count(), 2);
            state.cypherEnabled = false;
        });
        await check('routine query limit is quiet canvas note without unknown totals', async () => {
            await page.goto(base + '/gremlin/DEFAULT/hugegraph');
            await page.locator('.cm-content').fill('g.V()');
            await page.getByRole('button', { name: '执行查询', exact: true }).click();
            await page.getByText('已自动限制为 300 条', { exact: true }).waitFor();
            await page.getByRole('group', { name: '节点：当前结果 1；全图总数未获取', exact: true }).waitFor();
            await page.getByRole('group', { name: '边：当前结果 0；全图总数未获取', exact: true }).waitFor();
            assert.equal(await page.getByRole('alert').count(), 0);
            assert.equal(await page.getByText('/不可用', { exact: false }).count(), 0);
            await screenshot(page, 'query-routine-limit');
        });
        await check('truncation is compact with details on demand', async () => {
            state.truncation = true;
            await page.getByRole('button', { name: '执行查询', exact: true }).click();
            await page.getByText(/部分属性为只读预览/).waitFor();
            assert.equal(await page.getByRole('alert').count(), 0);
            await screenshot(page, 'query-truncated');
            await page.getByRole('button', {name: '预览说明', exact: true}).click();
            const previewRows = page.getByText('查询预览返回 1 条结果', {exact: true});
            await previewRows.waitFor();
            await page.getByText('可缩小查询范围或仅返回所需属性。异步任务也受 Server 结果大小限制', {exact:true}).waitFor();
            assert.equal(await page.getByText('已自动限制为 300 条', {exact: true}).isVisible(), false);
            assert.equal(await page.getByRole('alert').count(), 0);
            await page.screenshot({
                path: path.join(output, 'query-preview-details.png'), fullPage: true, animations: 'disabled',
            });
            assert.equal(await previewRows.isVisible(), true);
            await page.getByText('表格', {exact:true}).click();
            assert.equal(await page.getByText(/关联图为部分预览/).isVisible(), false);
            assert.equal(await page.getByRole('alert').count(), 0);

            state.cypherEnabled = true;
            await page.goto(base + '/gremlin/DEFAULT/hugegraph?language=cypher');
            const editor = page.locator('.cm-content');
            const execute = page.getByRole('button', {name: '执行查询', exact: true});
            await editor.fill(cypherQuery);
            await execute.click();
            const graphPanel = page.getByRole('tabpanel', {name: /图$/});
            await graphPanel.getByText('查询结果预览', {exact: true}).waitFor();
            const graphNotice = /关联图为部分预览/;
            await graphPanel.getByText(graphNotice).waitFor();
            fs.writeFileSync(path.join(output, 'query-empty-graph-limit.aria.yml'), await graphPanel.ariaSnapshot());
            await screenshot(page, 'query-empty-graph-limit');

            await page.getByRole('tab', {name: /表格/}).click();
            const tablePanel = page.getByRole('tabpanel', {name: /表格/});
            await tablePanel.getByRole('columnheader', {name: 'friend.name', exact: true}).waitFor();
            assert.equal(await tablePanel.getByText(graphNotice).count(), 0);
            await page.getByRole('tab', {name: /JSON/}).click();
            const jsonPanel = page.getByRole('tabpanel', {name: /JSON/});
            await jsonPanel.locator('.json-viewer-key').filter({hasText: '"friend.name"'}).first().waitFor();
            assert.equal(await jsonPanel.getByText(graphNotice).count(), 0);

            await editor.fill(scalarCypherQuery);
            await execute.click();
            await graphPanel.getByText(/"score": 42/).waitFor();
            assert.equal(await graphPanel.getByText(graphNotice).count(), 0);
            assert.equal(await graphPanel.getByRole('button', {name: '预览说明', exact: true}).count(), 0);
            await screenshot(page, 'query-scalar-no-graph-notice');
            state.cypherEnabled = false;
            state.truncation = false;
        });
        await check('canvas filtering preserves edges between exact large vertex IDs', async () => {
            const queryUrl = '**/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/gremlin-query';
            const propertiesUrl = '**/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/schema/propertykeys*';
            const properties = route => route.fulfill({json: {
                status: 200, data: {records: [{name: 'aliases', data_type: 'TEXT', cardinality: 'LIST'}]},
            }});
            // Keep unquoted integers on the HTTP wire so the browser runs the real JSONbig decoder.
            const body = `{"status":200,"data":{"type":"VERTEX","graph_view":{"vertices":[
                {"id":9007199254740992,"label":"保留"},{"id":9007199254740994,"label":"保留"},
                {"id":9007199254740993,"label":"排除"},{"id":"9007199254740992","label":"排除"},
                {"id":0,"label":"a.b","properties":{"aliases":["other","a.b"]}},
                {"id":"0","label":"acb","properties":{"aliases":["acb","a","b"]}}],
                "edges":[
                {"id":"preserved","source":9007199254740992,"target":9007199254740994,"label":"保留连线",
                 "~style":{"color":"#ff00ff","thickness":"THICK"}},
                {"id":"adjacent","source":9007199254740993,"target":9007199254740994,"label":"排除相邻整数",
                 "~style":{"color":"#00ff00","thickness":"THICK"}},
                {"id":"text","source":"9007199254740992","target":9007199254740994,"label":"排除同拼写文本",
                 "~style":{"color":"#00ffff","thickness":"THICK"}},
                {"id":"zero","source":0,"target":9007199254740994,"label":"整数零",
                 "~style":{"color":"#ff0000","thickness":"THICK"}},
                {"id":"text-zero","source":"0","target":9007199254740994,"label":"文本零",
                 "~style":{"color":"#ffff00","thickness":"THICK"}}]},
                "table_view":{"header":[],"rows":[]},"json_view":{"data":[]}}}`;
            const query = route => {
                if (route.request().method() !== 'POST') return route.fallback();
                assert.deepEqual(route.request().postDataJSON().content, 'g.V()');
                return route.fulfill({status: 200, contentType: 'application/json', body});
            };
            const edgeColors = {
                preserved: [255, 0, 255],
                adjacent: [0, 255, 0],
                text: [0, 255, 255],
                zero: [255, 0, 0],
                'text-zero': [255, 255, 0],
            };
            const waitForEdges = async (...expected) => {
                const host = page.locator('[data-hubble-graph]');
                await host.waitFor();
                await page.waitForFunction(([element, colors, visible]) => {
                    const entries = Object.entries(colors);
                    const counts = new Map(entries.map(([id]) => [id, 0]));
                    for (const canvas of element.querySelectorAll('.graph-canvas-surface canvas')) {
                        if (canvas.clientWidth < element.clientWidth / 2) continue; // Exclude the minimap.
                        const surface = canvas.getContext('2d');
                        if (!surface || !canvas.width || !canvas.height) continue;
                        const {data} = surface.getImageData(0, 0, canvas.width, canvas.height);
                        for (let offset = 0; offset < data.length; offset += 4) {
                            if (data[offset + 3] < 100) continue;
                            for (const [id, [r, g, b]] of entries) {
                                if (Math.abs(data[offset] - r) < 32 && Math.abs(data[offset + 1] - g) < 32
                                    && Math.abs(data[offset + 2] - b) < 32) {
                                    counts.set(id, counts.get(id) + 1);
                                }
                            }
                        }
                    }
                    return [...counts].every(([id, count]) => visible.includes(id) ? count > 4 : count === 0);
                }, [await host.elementHandle(), edgeColors, expected]);
            };
            await page.route(queryUrl, query);
            await page.route(propertiesUrl, properties);
            try {
                await page.goto(base + '/gremlin/DEFAULT/hugegraph');
                await page.locator('.cm-content').fill('g.V()');
                await page.getByRole('button', {name: '执行查询', exact: true}).click();
                await waitForEdges(...Object.keys(edgeColors));
                await page.getByRole('button').filter({hasText: /^筛选$/u}).click();
                const drawer = page.getByRole('dialog', {name: '筛选'});
                const add = drawer.getByRole('button', {name: '添加表达式', exact: true});
                const apply = drawer.getByRole('button', {name: /^筛\s*选$/u});
                const select = async (form, field, value) => {
                    // The drawer and virtualized popup can move between pointer down and up.
                    // Commit only the requested active option on this specific combobox.
                    const fieldInput = page.locator(`[role="combobox"][id$="_${field}"]`);
                    const input = form.locator(fieldInput);
                    await input.press('ArrowDown');
                    await input.and(page.locator('[aria-activedescendant]')).waitFor({state: 'attached'});
                    const visited = new Set();
                    for (;;) {
                        const id = await input.getAttribute('aria-activedescendant');
                        assert.ok(id && !visited.has(id), `Missing ${field} option: ${value}`);
                        visited.add(id);
                        const option = page.locator(`[role="option"][id=${JSON.stringify(id)}]`);
                        if (await option.getAttribute('aria-label') === value) break;
                        await input.press('ArrowDown');
                    }
                    await input.press('Enter');
                    await form.locator('.ant-select').filter({has: fieldInput})
                        .getByText(value, {exact: true}).waitFor();
                };
                const form = number => drawer.locator(`form[id="form_${number}"]`);
                await add.click();
                const anchor = form(1);
                await select(anchor, 'op_type', '点类型');
                await select(anchor, 'rule', '=');
                await anchor.getByPlaceholder('值', {exact: true}).fill('保留');
                await apply.click();
                await waitForEdges('preserved');
                await drawer.locator('.ant-drawer-close').click();
                await drawer.waitFor({state: 'hidden'});
                await screenshot(page, 'canvas-large-id-filter');

                await page.getByRole('button').filter({hasText: /^筛选$/u}).click();
                await add.click();
                await drawer.getByRole('radio', {name: 'or', exact: true}).check();
                const expression = form(2);
                await select(expression, 'op_type', '点类型');
                await select(expression, 'rule', 'contains');
                const value = expression.getByPlaceholder('值', {exact: true});
                await value.fill('a.b');
                await apply.click();
                await waitForEdges('preserved', 'zero');

                await select(anchor, 'op_type', '点ID');
                await assertUsableControl(anchor.getByRole('combobox', {name: 'ID 值类型', exact: true}));
                await select(anchor, 'data_type', '整数');
                await select(anchor, 'rule', '=');
                await anchor.getByPlaceholder('值', {exact: true}).fill('9007199254740994');
                await select(expression, 'op_type', '点ID');
                await expression.getByRole('textbox', {name: '值', exact: true}).waitFor();
                for (const [type, cases] of [
                    ['整数', [['9007199254740992', 'preserved'], ['9007199254740993', 'adjacent'], ['0', 'zero']]],
                    ['文本', [['9007199254740992', 'text'], ['0', 'text-zero']]],
                ]) {
                    await select(expression, 'data_type', type);
                    await select(expression, 'rule', '=');
                    if (type === '整数') {
                        await value.fill('1.5');
                        await apply.click();
                        await drawer.getByText('请输入整数 ID', {exact: true}).waitFor();
                        assert.equal(await value.getAttribute('aria-invalid'), 'true');
                        await waitForEdges('preserved', 'zero');
                    }
                    for (const [id, edge] of cases) {
                        await value.fill(id);
                        await apply.click();
                        await waitForEdges(edge);
                        if (edge === 'adjacent') await screenshot(page, 'canvas-typed-id-filter');
                    }
                }
                await select(expression, 'data_type', '整数');
                await select(expression, 'rule', 'contains');
                await value.fill('0993');
                await apply.click();
                await waitForEdges('adjacent');
                await select(expression, 'rule', 'not contains');
                await value.fill('0993');
                await apply.click();
                await waitForEdges('preserved', 'text', 'zero', 'text-zero');
                await select(expression, 'op_type', '点属性');
                await select(expression, 'property', 'aliases');
                await select(expression, 'rule', 'contains');
                await value.fill('a.b');
                await apply.click();
                await waitForEdges('zero');
                await value.fill('a,b');
                await apply.click();
                await waitForEdges();
                await drawer.locator('.ant-drawer-close').click();
                await drawer.waitFor({state: 'hidden'});
            }
            finally {
                await page.unroute(queryUrl, query);
                await page.unroute(propertiesUrl, properties);
            }
        });
    }

    async function tasksAndOperations({page, state}) {
        await login({page, state});
        await check('async task ID remains visible in the selected graph and failure is actionable', async () => {
            await page.goto(base + '/gremlin/soc_graph/hugegraph');
            await page.getByRole('button', { name: '切换异步任务', exact: true }).click();
            await page.locator('.cm-content').fill('g.V().limit(100002)');
            await page.getByRole('button', { name: '提交任务', exact: true }).click();
            await page.getByRole('button', { name: '查看任务进度', exact: true }).click();
            await page.waitForURL('**/asyncTasks/soc_graph/hugegraph?taskId=80001&submitted=1');
            await page.getByText('任务 Server #80001 已提交，正在同步状态', { exact: true }).waitFor();
            await page.getByText(/服务端已接受任务，正在每秒查询任务状态/).waitFor();
            assert.equal(await page.getByText('Server #80001', { exact: true }).count(), 0);
            await screenshot(page, 'async-task-submitted');
            await page.getByText('Server #80001', { exact: true }).waitFor();
            assert(state.taskLookups >= 3, `Expected delayed exact-ID polling, got ${state.taskLookups} lookups`);
            await page.getByText('查看原因', { exact: true }).click();
            await page.getByText('任务执行失败', { exact: true }).waitFor();
            assert.equal(await page.getByText('查看完整结果', { exact: true }).count(), 0);
            await page.getByText('任务结果超过服务端限制', { exact: true }).waitFor();
            await page.getByText(/结果大小为 74\.24 MiB，服务端上限为 16\.00 MiB/).waitFor();
            await page.getByText(/减少返回条数或仅返回需要的属性后重新提交/).waitFor();
            await page.getByRole('link', { name: '调整查询', exact: true }).waitFor();
            await screenshot(page, 'async-task-result-limit');
            await page.getByRole('link', {name: '调整查询', exact: true}).click();
            await page.waitForURL('**/gremlin/soc_graph/hugegraph?language=gremlin');
        });
        await check('long async task selection and deletion use the exact Server ID', async () => {
            state.exactTask = {polls: 0, deleteQueries: [], deleted: false};
            await page.goto(base + '/asyncTasks/soc_graph/hugegraph');
            const row = page.getByRole('row', {name: new RegExp(`Server #${exactTaskId}`)});
            const checkbox = row.getByRole('checkbox');
            const view = row.getByRole('button', {name: '查看结果', exact: true});
            await assertUsableControl(view);
            await checkbox.check();
            await view.click();
            const link = page.getByRole('link', {name: '查看完整结果', exact: true});
            await link.waitFor();
            const nextPoll = state.exactTask.polls + 1;
            await row.getByText(`long-id-task-${nextPoll}`, {exact: true}).waitFor();
            assert.equal(await checkbox.isChecked(), true);
            assert.equal(await row.getByRole('button', {name: '收起结果'}).getAttribute('aria-expanded'), 'true');
            assert.equal(await link.getAttribute('href'), `/asyncTasks/result/soc_graph/hugegraph/${exactTaskId}`);
            const batchDelete = page.getByRole('button', {name: '批量删除', exact: true});
            const confirmDelete = async () => {
                await batchDelete.click();
                await page.getByRole('dialog').getByRole('button', {name: /^确\s*认$/}).click();
            };
            await assertUsableControl(batchDelete);
            const [failedDelete] = await Promise.all([
                page.waitForResponse(response => new URL(response.url()).pathname.endsWith(exactTaskPath) &&
                    response.request().method() === 'DELETE'),
                confirmDelete(),
            ]);
            assert.equal(failedDelete.status(), 400);
            await page.getByText(/暂时无法删除任务/).waitFor();
            assert.deepEqual(state.exactTask.deleteQueries, [`?ids=${exactTaskId}`]);
            assert.equal(await checkbox.isChecked(), true);
            assert.equal(await link.isVisible(), true);
            await screenshot(page, 'async-task-exact-delete-retry', ['请求失败：暂时无法删除任务']);
            await confirmDelete();
            await row.waitFor({state: 'hidden'});
            assert.deepEqual(state.exactTask.deleteQueries, [`?ids=${exactTaskId}`, `?ids=${exactTaskId}`]);
            state.exactTask = null;
        });
        await check('PD unmapped metrics have localized three-node source diagnostics', async () => {
            await page.goto(base + '/operations/nodes?type=PD&source=pd#operations-source-diagnostics');
            await page.locator('summary').filter({hasText: '检查地址与修复方法'}).click();
            await page.getByText('最近拓扑采集成功', { exact: false }).waitFor();
            await page.getByText('配置的 PD 端点样本', {exact: true}).waitFor();
            await page.getByText(/不代表某个节点或整个集群的总量/).waitFor();
            await page.getByText('12.5%', {exact: true}).waitFor();
            const repair = await page.locator('details.operations-diagnostic-details').filter({
                has: page.locator('summary').filter({hasText: '检查地址与修复方法'}),
            }).innerText();
            for (const detail of ['hugegraph-hubble.properties', 'pd.server', 'server.protocol', 'restUrl']) {
                assert(repair.includes(detail), `Missing actionable PD repair detail: ${detail}`);
            }
            assert(/重启[^。]*Hubble|Hubble[^。]*重启/.test(repair), 'Missing Hubble restart guidance');
            await page.getByText('尚未采集节点系统指标', { exact: false }).first().waitFor();
            assert.equal(await page.getByText(/来源可能在发现节点前/).count(), 0);
            await page.getByText('http://pd-service:8620', { exact: true }).waitFor();
            await page.getByText(/未归属节点的 PD 采集端点:\s*1/).waitFor();
            await page.getByText(/Hubble 只采集一个匹配的 PD 成员的系统指标/).waitFor();
            await page.getByText('没有匹配节点', { exact: true }).waitFor();
            await page.getByText('0 / 3', { exact: true }).waitFor();
            for (const member of source.diagnostics.pd_metric_mapping.members) {
                await page.getByText(member.origin, { exact: true }).waitFor();
            }
            await page.setViewportSize({width: 1440, height: 1600});
            await screenshot(page, 'pd-unmapped-diagnostics');
            await page.setViewportSize({width: 1440, height: 1000});
            const filters = page.locator('.operations-filters');
            const search = filters.getByRole('textbox', {name: '搜索节点名称'});
            const submit = filters.getByRole('button', {name: '搜索', exact: true});
            await search.fill('pd-2');
            await Promise.all([
                page.waitForRequest(req => {
                    const url = new URL(req.url());
                    return url.pathname.endsWith('/operations/nodes') &&
                        url.searchParams.get('query') === 'pd-2';
                }),
                submit.click(),
            ]);
            assert.equal(new URL(page.url()).searchParams.get('query'), 'pd-2');
            await page.setViewportSize({width: 375, height: 1000});
            await submit.scrollIntoViewIfNeeded();
            const bounds = await submit.boundingBox();
            assert(bounds && bounds.x >= 0 && bounds.x + bounds.width <= 375,
                'Node search button must remain visible on a narrow screen');
            await page.setViewportSize({width: 1440, height: 1000});
        });
        await check('node details isolate same-tab navigation and retain only same-node stale data', async () => {
            state.operationsOverview = mobileOverviewFixture();
            state.extraCapabilities = ['operations_metrics_read'];
            const [previous, next] = state.operationsOverview.nodes;
            const nextPath = `/operations/nodes/${next.id}`;
            const nextApi = new RegExp(`/api/v1\\.3${nextPath}(?:\\?|$)`);
            let release;
            const pending = new Promise(resolve => { release = resolve; });
            let attempts = 0;
            let delayedResponse;
            const unavailable = route => route.fulfill({
                status: 503, json: {status: 503, message: '测试节点暂不可用'},
            });
            const handleNext = async route => {
                attempts += 1;
                if (attempts === 2) return route.fallback();
                if (attempts === 1) {
                    delayedResponse = pending.then(() => unavailable(route));
                    return delayedResponse;
                }
                return unavailable(route);
            };
            await page.route(nextApi, handleNext);
            try {
                await page.goto(base + `/operations/nodes/${previous.id}`);
                const previousHeading = page.getByRole('heading', {name: previous.name, exact: true});
                const nextHeading = page.getByRole('heading', {name: next.name, exact: true});
                await previousHeading.waitFor();
                const requestedNext = page.waitForRequest(request => nextApi.test(request.url()));
                // Deliver a same-document history event to the mounted application router.
                await page.evaluate(target => {
                    history.replaceState(history.state, '', target);
                    dispatchEvent(new PopStateEvent('popstate', {state: history.state}));
                }, nextPath);
                await requestedNext;
                await previousHeading.waitFor({state: 'hidden'});
                assert.equal(new URL(page.url()).pathname, nextPath);
                assert.equal(await nextHeading.count(), 0);

                release();
                await page.getByText('该节点不可用，或已不属于当前授权快照。', {exact: true}).waitFor();
                assert.equal(await previousHeading.count(), 0);
                await page.getByRole('button', {name: /^重\s*试$/}).click();
                await nextHeading.waitFor();

                await page.getByRole('button', {name: /^刷\s*新$/}).click();
                await page.locator('.operations-node-detail .operations-overall-status')
                    .getByText('数据已过期', {exact: true}).waitFor();
                assert(await nextHeading.isVisible());
                assert.equal(await previousHeading.count(), 0);
                await screenshot(page, 'operations-same-node-stale');
            }
            finally {
                release();
                await delayedResponse;
                await page.unroute(nextApi, handleNext);
                state.operationsOverview = null;
                state.extraCapabilities = [];
            }
        });
        await check('optional node diagnostics preserve access and search focus', async () => {
            const endpoints = {
                context: /\/api\/v1\.3\/auth\/context(?:\?|$)/,
                nodes: /\/api\/v1\.3\/operations\/nodes(?:\?|$)/,
                overview: /\/api\/v1\.3\/operations\/overview(?:\?|$)/,
            };
            for (const health of [false, true]) {
                const reads = {context: 0, nodes: 0, overview: 0};
                let topology = true;
                const reply = (route, status, data) => route.fulfill({status, json: {status, data}});
                const handlers = {
                    context: route => {
                        reads.context += 1;
                        return reply(route, 200, {mode: 'AUTH', role: 'SUPERADMIN',
                            capabilities: ['graphspaces_read', ...(topology ? ['operations_topology_read'] : []),
                                ...(health ? ['operations_health_read'] : [])]});
                    },
                    nodes: route => {
                        reads.nodes += 1;
                        return topology ? reply(route, 200, {items: [node(1)], total: 1, observed_at: now})
                            : reply(route, 403);
                    },
                    overview: route => {
                        reads.overview += 1;
                        // Bound a broken client's remount loop while still exercising a real HTTP 403.
                        return reads.overview === 1 ? reply(route, 403) : reply(route, 200, {sources: {}});
                    },
                };
                for (const name of Object.keys(endpoints)) await page.route(endpoints[name], handlers[name]);
                try {
                    const query = health ? '?source=pd&page=1' : '?source=pd';
                    await page.goto(base + `/operations/nodes${query}#operations-source-diagnostics`);
                    const row = page.getByRole('link', {name: /PD 1/});
                    await row.waitFor();
                    const diagnostics = page.getByRole('region', {name: '来源诊断'});
                    await diagnostics.getByText('不可用', {exact: true}).waitFor();
                    assert.deepEqual(reads, {context: 1, nodes: 1, overview: health ? 1 : 0});
                    assert(await row.isVisible());
                    await page.waitForFunction(() => document.activeElement.id === 'operations-source-diagnostics');

                    const search = page.getByRole('textbox', {name: '搜索节点名称'});
                    await search.click();
                    await search.pressSequentially('pd-1', {delay: 20});
                    assert.equal(await search.inputValue(), 'pd-1');
                    assert(await search.evaluate(input => input === document.activeElement));

                    const refresh = page.getByRole('button', {name: /^刷\s*新$/});
                    if (health) {
                        topology = false;
                        await refresh.click();
                        await page.getByText('无权访问', {exact: true}).waitFor();
                        assert.deepEqual(reads, {context: 2, nodes: 2, overview: 1});
                        assert.equal(await row.count(), 0);
                    }
                    else {
                        const refreshed = page.waitForResponse(response => endpoints.nodes.test(response.url())
                            && new URL(response.url()).searchParams.get('refresh') === 'true');
                        await refresh.click();
                        await refreshed;
                        await diagnostics.getByText('不可用', {exact: true}).waitFor();
                        assert(await refresh.evaluate(button => button === document.activeElement));
                        assert.deepEqual(reads, {context: 1, nodes: 2, overview: 0});
                    }
                }
                finally {
                    for (const name of Object.keys(endpoints)) await page.unroute(endpoints[name], handlers[name]);
                }
            }
        });
        await check('query and built-in algorithm statistics show measured zero without a zero denominator', async () => {
            const queryUrl = '**/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/gremlin-query';
            const crosspointsUrl = '**/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/algorithms/oltp/crosspoints';
            const largeId = '9007199254740993000';
            const ids = [0, JSON.rawJSON(largeId)];
            const vertices = ids.map(id => ({id, label: 'Memory', properties: {name: '孤立节点'}}));
            const graphView = {vertices, edges: [], statistics: {
                isolated_vertices: ids, isolated_edges: [], vertex_label: [{label: 'Memory', count: 2}],
                edge_label: [], highest_degree_vertices: ids.map(id => ({id, degree: 0})),
            }};
            const query = route => {
                if (route.request().method() !== 'POST') return route.fallback();
                const reply = queryFixture('POST', '/graphspaces/DEFAULT/graphs/hugegraph/gremlin-query',
                    route.request().postDataJSON());
                if (reply.status === 200) {
                    reply.data.graph_view = graphView;
                    reply.data.json_view = {data: vertices};
                }
                return route.fulfill({status: reply.status, json: reply});
            };
            // The Crosspoints response contains the intersection vertices, without returning their traversed edges.
            const crosspoints = route => {
                const request = route.request();
                if (request.method() !== 'POST') return route.fallback();
                const body = request.postDataJSON();
                assert.equal(String(body.source), '1');
                assert.equal(String(body.target), '2');
                return route.fulfill({status: 200, json: {status: 200, data: {graph_view: graphView}}});
            };
            await page.addInitScript(() => {
                window.statisticsRatios = new Set();
                const original = CanvasRenderingContext2D.prototype.fillText;
                CanvasRenderingContext2D.prototype.fillText = function (label, ...args) {
                    if (/^\d+ \/ \d+$/.test(label)) window.statisticsRatios.add(label);
                    return original.call(this, label, ...args);
                };
            });
            const checkGraphStatistics = async artifact => {
                await page.getByRole('button', {name: /统\s*计$/}).click();
                await page.getByRole('radiogroup', {name: '统计视图'}).getByText('图统计', {exact: true}).click();
                await page.getByText('孤立边', {exact: true}).waitFor();
                await page.waitForFunction(() => window.statisticsRatios.has('2 / 2'));
                assert(!await page.evaluate(() => window.statisticsRatios.has('0 / 0')),
                    'Chart rendered an invalid 0 / 0 label for the nodes-only result');
                await page.getByRole('group', {name: '孤立边'}).getByText('0', {exact: true}).waitFor();
                await page.getByRole('group', {name: '关联点'}).getByText('统计数量不可用', {exact: true}).waitFor();
                await screenshot(page, artifact);
                await page.getByRole('radiogroup', {name: '统计视图'}).getByText('标签统计', {exact: true}).click();
                const degrees = page.locator('.ant-collapse-item').filter({
                    has: page.getByText('节点权重Top10', {exact: true}),
                });
                const zero = degrees.getByRole('listitem').first();
                await zero.waitFor();
                assert.equal(await zero.getByText('0', {exact: true}).count(), 2);
                await degrees.getByText(largeId, {exact: true}).waitFor();
            };
            await page.route(queryUrl, query);
            await page.route(crosspointsUrl, crosspoints);
            try {
                await page.goto(base + '/gremlin/DEFAULT/hugegraph');
                await page.locator('.cm-content').fill('g.V()');
                await page.getByRole('button', {name: '执行查询', exact: true}).click();
                await checkGraphStatistics('graph-statistics-query');

                await page.goto(base + '/algorithms/DEFAULT/hugegraph');
                const name = 'Crosspoints';
                await page.getByPlaceholder('算法查询', {exact: true}).fill(name);
                const header = page.locator('.ant-collapse-header').filter({
                    has: page.getByRole('link', {name: /^Crosspoints /}),
                });
                await header.getByText(name, {exact: true}).click();
                const form = header.locator('..');
                await form.getByLabel('source', {exact: true}).fill('1');
                await form.getByLabel('target', {exact: true}).fill('2');
                await header.locator('button.ant-btn-primary').click();
                await checkGraphStatistics('graph-statistics-oltp');
            }
            finally {
                await page.unroute(crosspointsUrl, crosspoints);
                await page.unroute(queryUrl, query);
            }
        });
        await check('mobile operations preserves readable main tiers and Store-row compute access', async () => {
            state.operationsOverview = mobileOverviewFixture();
            state.extraCapabilities = ['operations_metrics_read'];
            for (const width of [1440, 375]) {
                await page.setViewportSize({width, height: 900});
                await page.goto(base + '/operations/overview?view=nodes');
                const section = page.getByRole('region', {name: 'Vermeer 计算集群'});
                const entry = section.getByRole('button', {name: '查看计算集群', exact: true});
                await entry.waitFor();
                const layout = await section.evaluate(element => {
                    const sectionBox = element.getBoundingClientRect();
                    const buttonBox = element.querySelector('button').getBoundingClientRect();
                    return {sectionWidth: sectionBox.width, buttonWidth: buttonBox.width,
                        sectionLeft: sectionBox.left, buttonLeft: buttonBox.left};
                });
                assert(Math.abs(layout.sectionWidth - layout.buttonWidth) <= 1
                    && Math.abs(layout.sectionLeft - layout.buttonLeft) <= 1,
                'List-mode compute entry must fill its separate section instead of floating right');
                await assertNoHorizontalOverflow(page);
                await assertUsableControl(entry);
                await entry.click();
                await page.locator('.operations-vermeer-workbench').waitFor();
                await page.getByRole('button', {name: '返回主集群', exact: true}).click();
                await section.waitFor();
            }
            for (const width of [320, 375]) {
                await page.setViewportSize({width, height: 900});
                await page.goto(base + '/operations/overview');
                const topology = page.locator('.operations-main-topology');
                await topology.waitFor();
                assert.equal(await topology.locator('.operations-tier').count(), 3);
                assert.equal(await topology.locator('.operations-topology-node').count(), 8);
                await assertNoHorizontalOverflow(page);
                const cards = await topology.locator('.operations-topology-node').evaluateAll(nodes =>
                    nodes.map(element => {
                        const box = element.getBoundingClientRect();
                        const copy = element.querySelector('.operations-node-copy');
                        const range = document.createRange();
                        range.selectNodeContents(copy);
                        const text = range.getBoundingClientRect();
                        return {width: box.width, height: box.height, copyWidth: copy.clientWidth,
                            textInside: text.left >= box.left && text.right <= box.right + 1};
                    }));
                assert(cards.every(card => card.width >= 112 && card.height >= 44
                    && card.copyWidth >= 70 && card.textInside), 'Mobile main cards must remain readable');
                const peerLayout = await topology.evaluate(element => {
                    const stores = element.querySelector('.tier-store').getBoundingClientRect();
                    const entry = element.querySelector('.operations-vermeer-summary').getBoundingClientRect();
                    return {storeRight: stores.right, storeBottom: stores.bottom,
                        entryLeft: entry.left, entryBottom: entry.bottom};
                });
                assert(peerLayout.entryLeft > peerLayout.storeRight
                    && Math.abs(peerLayout.entryBottom - peerLayout.storeBottom) <= 1,
                'Vermeer must stay beside the Store layer without adding a fourth tier');
                await screenshot(page, `operations-mobile-${width}`);
                const mainNode = topology.locator('.tier-server .operations-topology-node').first();
                const target = await mainNode.getAttribute('href');
                await assertUsableControl(mainNode);
                await mainNode.click();
                await page.waitForURL(base + target);
                await page.getByRole('heading', {name: state.operationsOverview.nodes[0].name, exact: true}).waitFor();
                await page.locator('.operations-node-detail .operations-page-header button').first().click();
                await topology.waitFor();
                if (width === 375) {
                    const store = topology.locator('.tier-store .operations-topology-node').first();
                    await store.click();
                    const process = page.getByRole('region', {name: 'Store 进程生命周期'});
                    await process.getByText('已启动', {exact: true}).waitFor();
                    await process.getByText(/不能证明 PD 成员状态、分区健康或读写已就绪/).waitFor();
                    await page.getByRole('region', {name: '服务就绪状态'}).getByText('未就绪', {exact: true}).waitFor();
                    await page.locator('.operations-node-detail .operations-page-header button').first().click();
                    await topology.waitFor();
                }
                const summary = page.getByRole('button', {name: '查看计算集群', exact: true});
                await assertUsableControl(summary);
                await summary.click();
                await page.locator('.operations-vermeer-workbench').waitFor();
                assert.equal(await page.locator('.operations-vermeer-node').count(), 2);
                assert.equal(await page.getByText('已采集 2 / 2 个节点', {exact: true}).count(), 2);
                assert.deepEqual(await page.locator('.operations-vermeer-resource-fact strong').allTextContents(),
                    ['0.54 核', '2.6 GB']);
                await assertNoHorizontalOverflow(page);
                await screenshot(page, `operations-mobile-compute-${width}`);
                await page.getByRole('button', {name: '返回主集群', exact: true}).click();
                await topology.waitFor();
                assert.equal(new URL(page.url()).searchParams.get('service'), null);
            }
            // More than three Servers renders an overflow marker; its stem must
            // not dangle after the Server-layer branch was removed.
            const server = state.operationsOverview.nodes.find(node => node.type === 'SERVER');
            state.operationsOverview.nodes.push(...[3, 4].map(index => ({...server,
                id: `server-mobile-${index}`, name: `Server overflow ${index}`})));
            await page.setViewportSize({width: 1440, height: 1000});
            await page.goto(base + '/operations/overview');
            const serverOverflow = page.locator('.tier-server .operations-topology-overflow');
            await serverOverflow.waitFor({state: 'visible'});
            assert.equal(await serverOverflow.evaluate(element =>
                getComputedStyle(element, '::before').display), 'none');
            state.operationsOverview = null;
            state.extraCapabilities = [];
            await page.setViewportSize({width: 1440, height: 1000});
        });
        await check('403 bursts revoke old permissions until the trailing context arrives', async () => {
            // The Playwright clock controls the whole browser context.
            const {context, page} = await setup(browser, true);
            await page.clock.install();
            await page.goto(base + '/graphspace');
            await page.getByRole('textbox', {name: '用户名', exact: true}).fill('smoke_admin');
            await page.locator('input[type=password]').fill('fixture-only-password');
            await page.getByRole('button', {name: /登\s*录/}).click();
            await page.getByTestId('graphspace-page-title').waitFor();

            const authPath = '/api/v1.3/auth/context';
            const isAuthContext = request => new URL(request.url()).pathname === authPath;
            const queryPrefix = '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/';
            const deniedPaths = ['execute-histories', 'gremlin-collections', 'schema/propertykeys']
                .map(endpoint => queryPrefix + endpoint);
            const account = page.locator('a[href="/account"]');
            const operations = page.locator('a[href="/operations/overview"]');
            await Promise.all([
                page.waitForResponse(response => isAuthContext(response.request())),
                ...deniedPaths.map(endpoint => page.waitForResponse(response => new URL(response.url()).pathname === endpoint)),
                page.goto(base + '/gremlin/DEFAULT/hugegraph'),
            ]);
            await account.waitFor({state: 'visible'});
            await operations.waitFor({state: 'visible'});
            await page.evaluate(() => {
                let events = 0;
                window.addEventListener('hubble:auth-revalidate', () => {
                    document.documentElement.dataset.fixtureAuthRevalidations = String(++events);
                });
            });
            const downgraded = {status: 200, data: {
                mode: 'AUTH', role: 'USER', capabilities: ['graphspaces_read', 'operations_health_read'],
                actions: {graphspaces: ['read'], account: []}, scopes: {all_graphspaces: false},
            }};
            const gate = () => {
                let release;
                const waiting = new Promise(resolve => { release = resolve; });
                return {release, waiting};
            };
            const laterDenials = new Map(deniedPaths.slice(1).map(endpoint => [endpoint, gate()]));
            const obsoleteContext = gate();
            const latestContext = gate();
            const intercepted = new Set(deniedPaths);
            let contextRequests = 0;
            const fixtureScope = url => url.pathname === authPath || deniedPaths.includes(url.pathname);
            const fixture = async route => {
                const request = route.request();
                const pathname = new URL(request.url()).pathname;
                assert.equal(request.method(), 'GET');
                if (pathname === authPath) {
                    if (++contextRequests === 1) {
                        await obsoleteContext.waiting;
                        // The browser normally cancels this request before fixture cleanup.
                        if (!request.failure()) await route.abort('aborted');
                    } else {
                        await latestContext.waiting;
                        await route.fulfill({json: downgraded});
                    }
                } else if (intercepted.delete(pathname)) {
                    await laterDenials.get(pathname)?.waiting;
                    await route.fulfill({status: 403, json: {status: 403, message: 'Permission denied'}});
                } else {
                    await route.fallback();
                }
            };
            await page.route(fixtureScope, fixture);
            try {
                await page.locator('.cm-content').fill('g.V()');
                const first = page.waitForRequest(isAuthContext);
                const pendingDenials = [...laterDenials.keys()].map(endpoint =>
                    page.waitForRequest(request => new URL(request.url()).pathname === endpoint));
                await page.getByRole('button', {name: '执行查询', exact: true}).click();
                const [obsolete, ...denied] = await Promise.all([first, ...pendingDenials]);
                await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 10_000);
                await account.waitFor({state: 'hidden'});
                await operations.waitFor({state: 'hidden'});
                assert.equal(contextRequests, 1);

                const canceled = page.waitForEvent('requestfailed', request => request === obsolete);
                const replacement = page.waitForRequest(isAuthContext);
                for (const request of denied) {
                    laterDenials.get(new URL(request.url()).pathname).release();
                    assert.equal((await request.response()).status(), 403);
                }
                // Wait for the browser to process all three denials before the 40ms timer can fire.
                await page.locator('html[data-fixture-auth-revalidations="3"]').waitFor({state: 'attached'});
                assert.equal(contextRequests, 1);
                await page.clock.runFor(39);
                assert.equal(contextRequests, 1);
                await page.clock.runFor(1);
                const [aborted] = await Promise.all([canceled, replacement]);
                assert.match(aborted.failure().errorText, /ERR_ABORTED/);
                assert.equal(await account.count(), 0);
                assert.equal(await operations.count(), 0);
                await page.clock.resume();
                await screenshot(page, 'auth-revalidation-stale-context');

                latestContext.release();
                await operations.waitFor({state: 'visible'});
                assert.equal(await account.count(), 0);
                assert.equal(contextRequests, 2, 'The two later 403s must cause only one replacement GET');
                await screenshot(page, 'auth-revalidation-restored-operations');
            }
            finally {
                for (const denial of laterDenials.values()) denial.release();
                obsoleteContext.release();
                latestContext.release();
                await page.unroute(fixtureScope, fixture);
                await context.close();
            }
        });
    }

    async function algorithmsAndImports({page, state}) {
        await login({page, state});
        const anonymous = await setup(browser, false);
        await check('anonymous GraphSpaces visible with account and mutation actions hidden', async () => {
            await anonymous.page.goto(base + '/graphspace');
            await anonymous.page.getByTestId('graphspace-page-title').waitFor();
            assert.equal(await anonymous.page.locator('a[href="/account"]').count(), 0);
            assert.equal(await anonymous.page.getByRole('button', { name: '创建图空间', exact: true }).count(), 0);
            for (const mode of ['图模式', '列表模式']) {
                await anonymous.page.getByText(mode, { exact: true }).click();
                const container = mode === '图模式' ? '.ant-card' : 'tbody tr';
                for (const nickname of ['默认图空间', '记忆库']) {
                    const item = anonymous.page.locator(container).filter({has: anonymous.page.getByText(nickname, {exact: true})});
                    await item.waitFor({state: 'visible'});
                }
                assert.equal(await anonymous.page.getByRole('button', { name: '更多', exact: true }).count(), 0);
                assert.equal(await anonymous.page.getByText('编辑', { exact: true }).count(), 0);
                assert.equal(await anonymous.page.getByText('删除', { exact: true }).count(), 0);
            }
            await anonymous.page.getByText('图模式', { exact: true }).click();
            await screenshot(anonymous.page, 'graphspace-anonymous');
        });
        await check('advanced OLTP forms send the selected edge-step filters', async () => {
            const pathPrefix = '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/algorithms/oltp/';
            const requests = new Map();
            const lowerSkipDegreeError = "The skipped degree must be in [0, 800000], but got '900000'";
            let useLowerSkipDegreeLimit = false;
            const literalLabels = ['knows', 'edge,comma', ' leading', '`42`', 'edge_`23`_x'];
            const cases = [
                {title: '查找所有路径（POST，高级版）', endpoint: 'advancedPaths', degree: 7,
                    groups: ['sources', 'targets'], fields: ['step_label', 'max_degree', 'step_properties']},
                {title: 'Jaccard Similarity（POST）', endpoint: 'jaccardSimilarity_post', degree: 14,
                    groups: [], fields: ['step_label', 'step_max_degree', 'step_properties']},
                {title: '(指定顶点集)查找最短路径', endpoint: 'multinodeshortestpath', degree: 21,
                    groups: ['vertices'], fields: ['step_label', 'step_max_degree']},
                {title: '模版路径查询', endpoint: 'templatepaths', degree: 28,
                    groups: ['sources', 'targets'], fields: ['steps_0_labels', 'steps_0_max_degree', 'steps_0_properties']},
                {title: '自定义路径查询', endpoint: 'customizedpaths', degree: 137,
                    groups: ['sources'], fields: ['steps_0_labels', 'steps_0_max_degree', 'steps_0_properties']},
                {title: 'Customized Crosspoints', endpoint: 'customizedcrosspoints', degree: 137,
                    groups: ['sources'],
                    fields: ['path_patterns_steps_0_labels', 'path_patterns_steps_0_max_degree', 'path_patterns_steps_0_properties']},
            ];
            const pattern = '**' + pathPrefix + '*';
            const capture = route => {
                const request = route.request();
                const endpoint = new URL(request.url()).pathname.slice(pathPrefix.length);
                assert.equal(request.method(), 'POST');
                assert(cases.some(item => item.endpoint === endpoint));
                const body = request.postDataJSON();
                requests.set(endpoint, body);
                if (useLowerSkipDegreeLimit && endpoint === 'customizedpaths' && body.steps[0].skip_degree > 800_000) {
                    return route.fulfill({status: 200, json: {status: 400, message: lowerSkipDegreeError}});
                }
                return route.fulfill({status: 200, json: {
                    status: 200, data: {graph_view: {vertices: [], edges: []}, jaccardsimilarity: {}},
                }});
            };
            const field = (panel, id) => panel.locator(`[id="${id}"]`);
            const setJsonMode = async (checkbox, checked) => {
                if (await checkbox.isChecked() !== checked) {
                    await checkbox.press('Space');
                }
                const state = checked ? ':checked' : ':not(:checked)';
                await checkbox.and(page.locator(state)).waitFor();
            };
            const openGroup = async (panel, name) => {
                const group = panel.getByRole('button', {name: name + ':', exact: false});
                if (await group.getAttribute('aria-expanded') === 'false') {
                    await group.press('Enter');
                    assert.equal(await group.getAttribute('aria-expanded'), 'true');
                }
            };
            await page.route(pattern, capture);
            try {
                for (const {title, endpoint, degree, groups, fields} of cases) {
                    await page.goto(base + '/algorithms/DEFAULT/hugegraph?engine=oltp');
                    await page.getByPlaceholder('算法查询', {exact: true}).fill(title);
                    const panel = page.locator('.ant-collapse-item').filter({has: page.getByText(title, {exact: true})});
                    await panel.getByText(title, {exact: true}).click();
                    for (const group of groups) {
                        await openGroup(panel, group);
                        const ids = group === 'vertices' ? '1:marko,2:vadas' : group === 'sources' ? '1:marko' : '2:vadas';
                        await field(panel, group + '_ids').fill(ids);
                    }
                    if (endpoint === 'jaccardSimilarity_post') await field(panel, 'vertex').fill('1:marko');
                    if (endpoint === 'advancedPaths') await field(panel, 'max_depth').fill('2');
                    const weighted = endpoint === 'customizedpaths';
                    const crosspoints = endpoint === 'customizedcrosspoints';
                    const group = endpoint === 'advancedPaths' || endpoint === 'multinodeshortestpath' ? 'step' : 'steps';
                    await openGroup(panel, crosspoints ? 'path_patterns' : group);
                    const jsonMode = panel.getByRole('checkbox', {name: '以 JSON 数组输入标签', exact: true});
                    const names = endpoint === 'advancedPaths'
                        ? ['knows', ' created', '`42`', '[]', '[pending]', '["foo"]'] : literalLabels;
                    if (endpoint !== 'advancedPaths') await setJsonMode(jsonMode, true);
                    await field(panel, fields[0]).fill(endpoint === 'advancedPaths' ? names.join(',') : JSON.stringify(names));
                    await field(panel, fields[1]).fill(String(degree));
                    if (fields[2]) await field(panel, fields[2]).fill('weight=0.25');
                    if (weighted) {
                        await field(panel, 'steps_0_weight_by').fill('`42`');
                        await field(panel, 'steps_0_default_weight').fill('0.5');
                        await field(panel, 'steps_0_skip_degree').fill('900000');
                    }
                    if (endpoint === 'templatepaths') {
                        await field(panel, 'steps_0_max_times').fill('2');
                        await panel.getByRole('button', {name: /Add$/u}).click();
                        await field(panel, 'steps_1_max_degree').fill('');
                    }
                    const run = panel.locator('button.ant-btn-primary:not(.ant-btn-loading)');
                    const submit = async () => {
                        const response = page.waitForResponse(item => item.request().method() === 'POST' &&
                            new URL(item.url()).pathname === pathPrefix + endpoint);
                        await run.click();
                        const result = await response;
                        assert.equal(result.status(), 200);
                        return (await result.json()).status;
                    };
                    assert.equal(await submit(), 200);
                    const body = requests.get(endpoint);
                    const step = crosspoints ? body.path_patterns[0].steps[0] : (body.step ?? body.steps[0]);
                    assert.deepEqual(step.labels, names, endpoint);
                    assert.equal(step.degree, degree, endpoint);
                    assert.equal(step.direction, 'BOTH', endpoint);
                    assert.equal(step.skip_degree, crosspoints ? undefined : weighted ? 900_000 : 0, endpoint);
                    assert(!['label', 'max_degree', 'labels_as_json'].some(key => Object.hasOwn(step, key)), endpoint);
                    assert(!Object.hasOwn(body, 'max_degree'), endpoint);
                    if (fields[2]) assert.deepEqual(step.properties, {weight: 0.25}, endpoint);
                    if (!crosspoints) {
                        const skipId = endpoint === 'advancedPaths' ? 'step_skip_degree'
                            : fields[1].replace(/max_degree$/u, 'skip_degree');
                        const skip = field(panel, skipId);
                        const errors = panel.locator(`[id="${skipId}_help"] .ant-form-item-explain-error`);
                        const integerError = '请输入整数';
                        const rangeError = '请输入 [0, 10000000] 的整数';
                        const disabledRun = run.and(page.locator(':disabled'));

                        await skip.fill('1.5');
                        await errors.getByText(integerError, {exact: true}).first().waitFor();
                        assert.deepEqual(await errors.allTextContents(), [integerError], endpoint);
                        await disabledRun.waitFor();

                        await skip.fill('-1');
                        await errors.getByText(rangeError, {exact: true}).waitFor();
                        // allTextContents includes hidden messages until the exit animation removes them.
                        await errors.filter({hasText: integerError}).waitFor({state: 'detached'});
                        assert.deepEqual(await errors.allTextContents(), [rangeError], endpoint);
                        await disabledRun.waitFor();
                        assert.equal(requests.get(endpoint), body);

                        await skip.fill(String(step.skip_degree));
                        await run.and(page.locator(':enabled')).waitFor();
                    }
                    if (weighted) {
                        assert.equal(step.weight_by, '`42`');
                        assert.equal(step.default_weight, 0.5);
                        assert.equal(step.sample, 100);

                        const skip = field(panel, 'steps_0_skip_degree');
                        await skip.fill('10000001');
                        await panel.getByText('请输入 [0, 10000000] 的整数', {exact: true}).waitFor();
                        await panel.locator('button.ant-btn-primary:disabled:not(.ant-btn-loading)').waitFor();
                        assert.equal(requests.get(endpoint), body);

                        // Model a server that enforces the lower limit without changing the UI contract.
                        useLowerSkipDegreeLimit = true;
                        await skip.fill('900000');
                        assert.equal(await submit(), 400);
                        assert.equal(requests.get(endpoint).steps[0].skip_degree, 900_000);
                        const failure = page.getByRole('alert').filter({
                            has: page.getByRole('heading', {name: '查询失败', exact: true}),
                        });
                        await failure.getByText(lowerSkipDegreeError, {exact: true}).waitFor();
                        await skip.fill('800000');
                        assert.equal(await submit(), 200);
                        const recovered = requests.get(endpoint);
                        assert.equal(recovered.steps[0].skip_degree, 800_000);
                        await failure.waitFor({state: 'hidden'});
                        await page.getByText('当前算法没有可显示的图结果', {exact: true}).waitFor();
                        useLowerSkipDegreeLimit = false;

                        await skip.fill('0');
                        await field(panel, fields[1]).fill('37');
                        await panel.getByText('最大度数不能小于采样数，设为 -1 表示不限制', {exact: true}).waitFor();
                        await panel.locator('button.ant-btn-primary:disabled:not(.ant-btn-loading)').waitFor();
                        assert.equal(requests.get(endpoint), recovered);

                        await field(panel, fields[1]).fill('');
                        await field(panel, 'steps_0_skip_degree').fill('');
                        await field(panel, 'steps_0_sample').fill('');
                        await field(panel, fields[0]).fill('');
                        await submit();
                        const optional = requests.get(endpoint).steps[0];
                        assert(!['degree', 'labels', 'skip_degree', 'sample'].some(key => Object.hasOwn(optional, key)));
                    }
                    if (endpoint === 'templatepaths') {
                        assert.equal(step.max_times, 2);
                        assert(!Object.hasOwn(body.steps[1], 'degree') && !Object.hasOwn(body.steps[1], 'labels'));
                        await screenshot(page, 'oltp-template-step-filters');
                    }
                    if (endpoint === 'advancedPaths') {
                        const disabledRun = panel.locator('button.ant-btn-primary:disabled:not(.ant-btn-loading)');
                        await setJsonMode(jsonMode, true);
                        await field(panel, fields[0]).fill('["knows",4]');
                        await panel.getByText('请输入有效的 JSON 字符串数组，标签不能为空').waitFor();
                        await disabledRun.waitFor();
                        await setJsonMode(jsonMode, false);
                        await field(panel, fields[0]).fill('knows');
                        await field(panel, fields[1]).fill('0');
                        await disabledRun.waitFor();

                        const skip = field(panel, 'step_skip_degree');
                        await field(panel, fields[1]).fill('20000');
                        await skip.fill('15000');
                        await panel.getByText('跳过度数大于 0 时，最大度数必须有限且不能超过跳过度数').waitFor();
                        await disabledRun.waitFor();
                        await field(panel, fields[1]).fill('15000');
                        await submit();
                        assert.equal(requests.get(endpoint).step.skip_degree, 15000);

                        await field(panel, fields[1]).fill('-1');
                        await disabledRun.waitFor();
                        await skip.fill('0');
                        await submit();
                        assert.equal(requests.get(endpoint).step.degree, -1);

                        await field(panel, fields[1]).fill('');
                        await field(panel, fields[0]).fill('');
                        await submit();
                        const optional = requests.get(endpoint).step;
                        assert(!Object.hasOwn(optional, 'degree') && !Object.hasOwn(optional, 'labels'));
                    }
                }
            }
            finally {
                await page.unroute(pattern, capture);
            }
        });
        await check('algorithm search waits for selected graph in authenticated and anonymous modes', async () => {
            for (const item of [{page, state}, anonymous]) {
                let release;
                item.state.graphGate = new Promise(resolve => { release = resolve; });
                try {
                    await item.page.goto(base + '/algorithms/DEFAULT/hugegraph');
                    const search = item.page.getByPlaceholder('算法查询', {exact: true});
                    await search.waitFor({state: 'visible'});
                    assert(await search.isDisabled(), 'Search must be disabled while graph options are pending');
                    release();
                    const unrelated = item.page.getByText('查找所有路径（GET，基础版）', {exact: true}).first();
                    await unrelated.waitFor({state: 'visible'});
                    await search.fill('查找最短路径');
                    await item.page.getByText('查找最短路径', {exact: true}).first().waitFor({state: 'visible'});
                    await unrelated.waitFor({state: 'hidden'});
                    assert.equal(await search.inputValue(), '查找最短路径');
                }
                finally { release(); item.state.graphGate = null; }
            }
        });
        await check('anonymous schema save shows one error for each 401 and preserves the draft', async () => {
            const {page: anonymousPage} = anonymous;
            const metaPath = '/graphspace/DEFAULT/graph/hugegraph/meta';
            const denied = '当前图不允许保存 Schema';
            const rawDenial = `${denied} token=fixture-only-denial`;
            for (const [endpoint, tab, draftName, openDraft, denials] of [
                ['vertexlabels', '顶点类型', '匿名模式顶点', openVertexDraft, [401, 200]],
                ['propertykeys', '属性', 'anonymous_property', openPropertyDraft, [200]],
            ]) {
                const matchesSchema = url => url.pathname === `/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/schema/${endpoint}`;
                const payloads = [];
                const handleSave = route => {
                    const request = route.request();
                    if (request.method() === 'GET' && new URL(request.url()).searchParams.has('page_no')) {
                        return route.fulfill({status: 200, json: {status: 200, data: {records: [], total: 0}}});
                    }
                    if (request.method() !== 'POST') return route.fallback();
                    payloads.push(request.postDataJSON());
                    const status = denials[payloads.length - 1];
                    if (status) {
                        return route.fulfill({status,
                            json: {status: 401, message: rawDenial}});
                    }
                    return route.fulfill({status: 200, json: {status: 200, data: {name: draftName}}});
                };
                await anonymousPage.route(matchesSchema, handleSave);
                try {
                    await anonymousPage.goto(base + metaPath);
                    await anonymousPage.getByText('列表模式', {exact: true}).click();
                    await anonymousPage.getByRole('tab', {name: tab, exact: true}).click();
                    const {dialog, name, submit} = await openDraft(anonymousPage, draftName);
                    const errors = anonymousPage.locator('.ant-message-error');
                    for (const expectedStatus of denials) {
                        const [failedSave] = await Promise.all([
                            anonymousPage.waitForResponse(response =>
                                matchesSchema(new URL(response.url())) && response.request().method() === 'POST'),
                            submit.press('Enter'),
                        ]);
                        assert.equal(failedSave.status(), expectedStatus);
                        await errors.getByText(`${denied} token=[REDACTED]`, {exact: true}).waitFor();
                        assert.equal(await errors.count(), 1);
                        assert.equal(await anonymousPage.getByText(rawDenial, {exact: true}).count(), 0);
                        assert.equal(await name.inputValue(), draftName);
                        assert.equal(new URL(anonymousPage.url()).pathname, metaPath);
                        await errors.first().waitFor({state: 'hidden'});
                    }
                    await submit.press('Enter');
                    await dialog.waitFor({state: 'hidden'});
                    assert.deepEqual(payloads.slice(1), denials.map(() => payloads[0]));
                } finally {
                    await anonymousPage.unroute(matchesSchema, handleSave);
                }
            }
        });
        await check('algorithm forms preserve vertex IDs and validate a Computer query graph', async () => {
            const graphPath = '/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/algorithms/';
            const routePattern = '**' + graphPath + '**';
            const oltpRequests = [];
            const vertexPairBodies = [];
            const olapRequests = [];
            const algorithmRoute = route => {
                const request = route.request();
                const endpoint = new URL(request.url()).pathname;
                if (request.method() === 'GET' && endpoint === graphPath + 'olap/capability') {
                    return route.fulfill({status: 200, json: {status: 200, data: {available: true}}});
                }
                if (request.method() === 'POST' && endpoint === graphPath + 'oltp/allshortestpaths') {
                    oltpRequests.push(request.postDataJSON());
                    return route.fulfill({status: 200, json: {status: 200, data: {graph_view: {vertices: [], edges: []}}}});
                }
                if (request.method() === 'POST' && endpoint === graphPath + 'oltp/sameneighborsbatch') {
                    vertexPairBodies.push(request.postData());
                    return route.fulfill({status: 200, json: {status: 200, data: {graph_view: {vertices: [], edges: []}}}});
                }
                if (request.method() === 'POST' && endpoint === graphPath + 'olap') {
                    olapRequests.push(request.postDataJSON());
                    return route.fulfill({status: 200, json: {status: 400, message: '此环境仅验证表单请求'}});
                }
                return route.fallback();
            };
            const openAlgorithm = async title => {
                const titleText = page.getByText(title, {exact: true});
                const panel = page.locator('.ant-collapse-item').filter({has: titleText});
                await panel.getByText(title, {exact: true}).click();
                await panel.evaluate(async element => {
                    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
                    await Promise.allSettled(element.getAnimations({subtree: true}).map(animation => animation.finished));
                });
                return panel;
            };
            const run = panel => panel.locator('button.ant-btn-primary');
            const nearestHelp = page.locator('.ant-tooltip-container:visible').filter({hasText: /nearest 为 false/u});
            await page.route(routePattern, algorithmRoute);
            try {
                await page.goto(base + '/algorithms/DEFAULT/hugegraph?engine=oltp');
                const shortest = await openAlgorithm('查找最短路径');
                await shortest.getByLabel('source', {exact: true}).fill('left`42`side');
                await shortest.getByLabel('target', {exact: true}).fill('`23`');
                const pathResult = page.waitForResponse(response => response.request().method() === 'POST' &&
                    new URL(response.url()).pathname === graphPath + 'oltp/allshortestpaths');
                await run(shortest).click();
                await (await pathResult).finished();
                assert.equal(oltpRequests.length, 1);
                assert.equal(oltpRequests[0].source, 'left`42`side');
                assert.equal(oltpRequests[0].target, 23);
                assert.equal(oltpRequests[0].skip_degree, 0);

                const paddedSource = '  `42`  ';
                const paddedTarget = '  \\`9007199254740993`  ';
                await shortest.getByLabel('source', {exact: true}).fill(paddedSource);
                await shortest.getByLabel('target', {exact: true}).fill(paddedTarget);
                const literalResult = page.waitForResponse(response => response.request().method() === 'POST' &&
                    new URL(response.url()).pathname === graphPath + 'oltp/allshortestpaths');
                await run(shortest).click();
                await (await literalResult).finished();
                assert.equal(oltpRequests.length, 2);
                assert.equal(oltpRequests[1].source, paddedSource);
                assert.equal(oltpRequests[1].target, paddedTarget);

                const openRestoredShortest = async () => {
                    await page.reload();
                    return openAlgorithm('查找最短路径');
                };
                const onShortestResult = () => page.waitForResponse(response =>
                    response.request().method() === 'POST' &&
                    new URL(response.url()).pathname === graphPath + 'oltp/allshortestpaths');
                const restored = await openRestoredShortest();
                const restoredSource = restored.getByLabel('source', {exact: true});
                const restoredTarget = restored.getByLabel('target', {exact: true});
                assert.equal(await restoredSource.inputValue(), paddedSource);
                assert.equal(await restoredTarget.inputValue(), paddedTarget);
                const restoredRun = restored.getByRole('button', {name: '运行', exact: true});
                await restoredRun.click({trial: true, timeout: 3000});
                await screenshot(page, 'algorithm-restored-oltp-run');

                let response = onShortestResult();
                await restoredRun.click();
                await (await response).finished();
                await restoredRun.and(page.locator('button:not(.ant-btn-loading)')).click({trial: true});
                response = onShortestResult();
                await restoredSource.press('Control+Enter');
                await (await response).finished();
                assert.deepEqual(oltpRequests.slice(2), [oltpRequests[1], oltpRequests[1]],
                    'Restored drafts must submit without a keystroke and retain the original wire body');

                await restoredTarget.fill('');
                const invalid = await openRestoredShortest();
                assert.equal(await invalid.getByLabel('source', {exact: true}).inputValue(), paddedSource);
                assert.equal(await invalid.getByLabel('target', {exact: true}).inputValue(), '');
                await invalid.locator('button.ant-btn-primary:disabled').waitFor();
                await invalid.getByLabel('source', {exact: true}).press('Control+Enter');
                assert.equal(oltpRequests.length, 4, 'Incomplete drafts must not send an OLTP request');

                await page.getByRole('button', {name: '重置参数', exact: true}).click();
                const cleared = await openAlgorithm('查找最短路径');
                assert.equal(await cleared.getByLabel('source', {exact: true}).inputValue(), '');
                assert.equal(await cleared.getByLabel('target', {exact: true}).inputValue(), '');
                await cleared.locator('button.ant-btn-primary:disabled').waitFor();

                await page.getByPlaceholder('算法查询', {exact: true}).fill('Same Neighbors Batch');
                const neighbors = await openAlgorithm('Same Neighbors Batch');
                await neighbors.getByLabel('vertex_list', {exact: true}).fill(
                    '`1`, `2` , `9007199254740992`, `9007199254740993`, ' +
                    '`9223372036854775807`, `-9223372036854775808`, \\`9007199254740993`, vertex`42`west');
                const pairs = page.waitForResponse(response => response.request().method() === 'POST' &&
                    new URL(response.url()).pathname === graphPath + 'oltp/sameneighborsbatch');
                await run(neighbors).click();
                await (await pairs).finished();
                assert.equal(vertexPairBodies.length, 1);
                assert(vertexPairBodies[0].includes('"vertex_list":[[1,2],[9007199254740992,9007199254740993],' +
                    '[9223372036854775807,-9223372036854775808],["`9007199254740993`"," vertex`42`west"]]'),
                'Same Neighbors Batch must send exact numeric tokens and preserve literal IDs in the raw POST body: ' +
                    vertexPairBodies[0]);

                for (const title of ['K-out API（GET，基础版）', 'K-out API（POST，高级版）']) {
                    await page.goto(base + '/algorithms/DEFAULT/hugegraph?engine=oltp');
                    await page.getByPlaceholder('算法查询', {exact: true}).fill(title);
                    const panel = await openAlgorithm(title);
                    const helpIcon = panel.locator('label[for="nearest"] .ant-form-item-tooltip');
                    await helpIcon.scrollIntoViewIfNeeded();
                    await page.mouse.move(0, 0);
                    await helpIcon.hover();
                    await nearestHelp.waitFor();
                    assert.match(await nearestHelp.innerText(), /nearest 为 true/u);
                    if (title.includes('POST')) {
                        await nearestHelp.evaluate(element => Promise.allSettled(element.closest('.ant-tooltip')
                            .getAnimations({subtree: true}).map(animation => animation.finished)));
                        await page.screenshot({path: path.join(output, 'algorithm-nearest-help.png')});
                    }
                }

                await page.goto(base + '/algorithms/DEFAULT/hugegraph?engine=olap');
                await page.getByRole('button', {name: 'Computer 兼容入口（按需展开）'}).click();
                await page.getByPlaceholder('算法查询', {exact: true}).fill('Filter SubGraph Matching');
                const subgraph = await openAlgorithm('Filter SubGraph Matching');
                const queryGraph = subgraph.getByLabel('subgraph.query_graph_config', {exact: true});
                const example = await queryGraph.inputValue();
                assert(Array.isArray(JSON.parse(example)));
                await subgraph.locator('input[id="worker"]').fill('1');

                await queryGraph.fill('[{"id":"A",}]');
                await subgraph.getByText('请输入包含至少一个顶点的有效 JSON 数组').waitFor();
                assert(await run(subgraph).isDisabled());
                assert.equal(olapRequests.length, 0);

                await queryGraph.fill(example);
                await run(subgraph).click({trial: true});
                await screenshot(page, 'algorithm-query-graph-example');
                const submitted = page.waitForResponse(response => response.request().method() === 'POST' &&
                    new URL(response.url()).pathname === graphPath + 'olap');
                await run(subgraph).click();
                await (await submitted).finished();
                assert.equal(olapRequests.length, 1);
                assert.equal(olapRequests[0].algorithm, 'subgraph-match');
                const submittedGraph = olapRequests[0].params['subgraph.query_graph_config'];
                assert.doesNotMatch(submittedGraph, /[\r\n]/);
                assert.deepEqual(JSON.parse(submittedGraph), JSON.parse(example));

                await page.getByPlaceholder('算法查询', {exact: true}).fill('Triangle Count');
                const triangle = await openAlgorithm('Triangle Count');
                const edgeLimitKey = 'input.limit_edges_in_one_vertex';
                const edgeLimit = triangle.getByLabel(edgeLimitKey, {exact: true});
                assert.equal(await edgeLimit.inputValue(), '-1');
                await triangle.getByLabel('worker', {exact: true}).fill('2');
                for (const value of [undefined, '23', '']) {
                    if (value !== undefined) {
                        await edgeLimit.fill(value);
                    }
                    const result = page.waitForResponse(response => response.request().method() === 'POST' &&
                        new URL(response.url()).pathname === graphPath + 'olap');
                    await run(triangle).click();
                    await (await result).finished();
                }
                assert.deepEqual(olapRequests.slice(1), [-1, 23, null].map(value => ({
                    algorithm: 'triangle-count',
                    worker: 2,
                    params: {
                        'input.minimum_edges_use_superedge_cache': 100,
                        'bsp.max_super_step': 10,
                        ...(value === null ? {} : {[edgeLimitKey]: value}),
                    },
                })), 'Triangle Count must send the edge limit in Computer params and omit a cleared limit');

                const computerPanel = async title => {
                    const toggle = page.getByRole('button', {name: 'Computer 兼容入口（按需展开）'});
                    if (await toggle.getAttribute('aria-expanded') === 'false') {
                        await toggle.click();
                    }
                    await page.getByPlaceholder('算法查询', {exact: true}).clear();
                    return openAlgorithm(title);
                };
                const workerField = panel => panel.locator('input[id="worker"]');
                const computerRun = panel => panel.getByRole('button', {name: '运行', exact: true});
                for (const [title, algorithm] of [['PageRank', 'page-rank'], ['K-Core', 'kcore']]) {
                    await page.reload();
                    const draft = await computerPanel(title);
                    await workerField(draft).fill('3');
                    await computerRun(draft).click({trial: true});
                    await page.reload();
                    const restoredComputer = await computerPanel(title);
                    const worker = workerField(restoredComputer);
                    assert.equal(await worker.inputValue(), '3');
                    await computerRun(restoredComputer).click({trial: true, timeout: 3000});
                    const result = page.waitForResponse(response => response.request().method() === 'POST' &&
                        new URL(response.url()).pathname === graphPath + 'olap');
                    if (algorithm === 'page-rank') await computerRun(restoredComputer).click();
                    else await worker.press('Control+Enter');
                    await (await result).finished();
                    assert.equal(olapRequests.at(-1).algorithm, algorithm);
                    assert.equal(olapRequests.at(-1).worker, 3);

                    await worker.fill('');
                    await page.reload();
                    const incomplete = await computerPanel(title);
                    assert.equal(await workerField(incomplete).inputValue(), '');
                    await incomplete.locator('button.ant-btn-primary:disabled').waitFor();
                    assert(await computerRun(incomplete).isDisabled());
                    const requestsBeforeShortcut = olapRequests.length;
                    await workerField(incomplete).press('Control+Enter');
                    assert.equal(olapRequests.length, requestsBeforeShortcut);
                }
            }
            finally {
                await page.unroute(routePattern, algorithmRoute);
            }
        });
        await check('import write counts and datasource creator distinguish recorded and unknown values', async () => {
            for (const item of [{page, state}, anonymous]) {
                await item.page.goto(base + '/task/detail/42');
                const row = item.page.locator('tbody tr').filter({hasText: '7'}).first();
                await row.waitFor({state: 'visible'});
                const cells = row.locator('td');
                assert.equal((await cells.nth(2).innerText()).trim(), '2');
                assert.equal((await cells.nth(3).innerText()).trim(), '1');
                assert.equal((await cells.nth(4).innerText()).trim(), '0');
                const legacyCells = item.page.locator('tbody tr').filter({hasText: '8'}).first().locator('td');
                assert.equal((await legacyCells.nth(3).innerText()).trim(), '-');
                assert.equal((await legacyCells.nth(4).innerText()).trim(), '-');
                assert(await item.page.locator('thead').getByText('已确认写入顶点数', {exact: true}).isVisible());
                assert(await item.page.locator('thead').getByText('已确认写入边数', {exact: true}).isVisible());
                if (item.state.auth) await screenshot(item.page, 'import-write-metrics');
                await item.page.goto(base + '/source');
                const sourceRow = item.page.locator('tbody tr').filter({hasText: 'fixture-source'}).first();
                await sourceRow.waitFor({state: 'visible'});
                assert(await sourceRow.getByText(item.state.auth ? 'smoke_admin' : '未记录', {exact: true}).isVisible());
                if (item.state.auth) await screenshot(item.page, 'datasource-creator');
            }
        });
        await check('data-source deletion waits and preserves selection until success', async () => {
            const fixture = id => ({datasource_id: id, datasource_name: `delete-fixture-${id}`,
                datasource_config: {type: 'FILE'}, creator: 'smoke_admin'});
            const scenario = state.datasourceDeletion = {
                records: [fixture(71), fixture(72), fixture(73)], calls: [], listCalls: 0,
            };
            await page.goto(base + '/source');
            const row = id => page.locator('tbody tr').filter({hasText: `delete-fixture-${id}`});
            const selection = id => row(id).locator('input[type=checkbox]');
            for (const id of [71, 72, 73]) await selection(id).check();
            const dialog = page.getByRole('dialog', {name: '删除数据源'});
            const ok = dialog.getByRole('button', {name: /确\s*定/});
            const cancel = dialog.getByRole('button', {name: /取\s*消/});
            const warning = page.getByRole('dialog').filter({hasText: '请求过于频繁，请稍后重试。'});
            const requestMatches = (req, method, endpoint) => req.method() === method && req.url().endsWith(endpoint);
            const waitForResponse = (method, endpoint) =>
                page.waitForResponse(r => requestMatches(r.request(), method, endpoint));
            const confirmRequest = (method, endpoint) => Promise.all([
                page.waitForRequest(req => requestMatches(req, method, endpoint)), ok.click(),
            ]);
            const interactions = [
                {ids: [71], method: 'DELETE', endpoint: '/ingest/datasources/71',
                    open: () => row(71).getByRole('button', {name: /^删\s*除$/}).click()},
                {ids: [72, 73], method: 'POST', endpoint: '/ingest/datasources/delete',
                    open: () => page.getByRole('button', {name: '删除数据源', exact: true}).click()},
            ];
            for (const {ids, method, endpoint, open} of interactions) {
                const readCount = scenario.listCalls;
                const response = () => waitForResponse(method, endpoint);
                let release;
                scenario.gate = new Promise(resolve => { release = resolve; });
                scenario.status = 429;
                try {
                    await open();
                    await confirmRequest(method, endpoint);
                    assert(await dialog.isVisible());
                    assert(await cancel.isDisabled());
                    for (const id of ids) assert(await selection(id).isChecked());
                    assert.equal(scenario.listCalls, readCount);
                    if (method === 'DELETE') {
                        await page.waitForFunction(modal => getComputedStyle(modal).opacity === '1',
                            await dialog.elementHandle());
                        await screenshot(page, 'datasource-deletion-pending');
                    }
                    const throttled = response();
                    release();
                    assert.equal((await throttled).status(), 429);
                    await warning.getByRole('button', {name: '知道了', exact: true}).click();
                    await warning.waitFor({state: 'hidden'});
                    await page.waitForFunction(button => !button.disabled, await cancel.elementHandle());
                    assert.equal(await dialog.getByRole('alert').count(), 0);
                    for (const id of ids) assert(await selection(id).isChecked());
                    assert.equal(scenario.listCalls, readCount);
                    if (method === 'POST') {
                        scenario.status = 403;
                        const [forbidden] = await Promise.all([
                            response(), page.waitForRequest(req => req.url().endsWith('/auth/context')), ok.click(),
                        ]);
                        assert.equal(forbidden.status(), 403);
                        const alert = dialog.getByRole('alert');
                        await alert.waitFor({state: 'visible'});
                        assert.match(await alert.innerText(), /当前账号无权删除这些数据源/);
                        assert.equal(await page.locator('.ant-message-error').count(), 0);
                        for (const id of ids) assert(await selection(id).isChecked());
                        assert.equal(scenario.listCalls, readCount);
                    }
                    scenario.status = 200;
                    const [success] = await Promise.all([response(), ok.click()]);
                    assert.equal(success.status(), 200);
                    await dialog.waitFor({state: 'hidden'});
                    for (const id of ids) await row(id).waitFor({state: 'hidden'});
                    assert.equal(scenario.listCalls, readCount + 1);
                    if (method === 'DELETE') assert(await selection(72).isChecked());
                } finally {
                    release();
                }
            }
            assert.deepEqual(scenario.calls, [
                {method: 'DELETE', ids: [71]}, {method: 'DELETE', ids: [71]},
                {method: 'POST', ids: [72, 73]}, {method: 'POST', ids: [72, 73]}, {method: 'POST', ids: [72, 73]},
            ]);
            assert(await page.getByRole('button', {name: '删除数据源', exact: true}).isDisabled());

            scenario.records = [fixture(81)];
            await page.reload();
            await row(81).waitFor({state: 'visible'});
            await page.evaluate(() => {
                window.datasourcePermissionRechecks = 0;
                window.addEventListener('hubble:auth-revalidate', () => window.datasourcePermissionRechecks++);
            });
            const endpoint = '/ingest/datasources/81';
            for (const status of [401, 403, 429]) {
                let release;
                scenario.gate = new Promise(resolve => { release = resolve; });
                scenario.status = status;
                try {
                    await row(81).getByRole('button', {name: /^删\s*除$/}).click();
                    await confirmRequest('DELETE', endpoint);
                    const canceled = page.waitForEvent('requestfailed', {
                        predicate: req => requestMatches(req, 'DELETE', endpoint),
                    });
                    const reads = scenario.listCalls;
                    const identityReload = page.waitForResponse(r => r.request().method() === 'GET' &&
                        new URL(r.url()).pathname.endsWith('/ingest/datasources/list'));
                    await page.evaluate(value => {
                        const user = JSON.parse(sessionStorage.getItem('user_'));
                        user.id = `datasource-fixture-${value}`;
                        sessionStorage.setItem('user_', JSON.stringify(user));
                        window.dispatchEvent(new CustomEvent('hubble:user-change'));
                    }, status);
                    await identityReload;
                    await dialog.waitFor({state: 'hidden'});
                    release();
                    assert.equal((await canceled).failure().errorText, 'net::ERR_ABORTED');
                    assert.equal(new URL(page.url()).pathname, '/source');
                    assert.equal(scenario.listCalls, reads + 1);
                    assert.equal(await page.evaluate(() => window.datasourcePermissionRechecks), 0);
                    assert.equal(await warning.count(), 0);
                    assert.equal(await page.locator('.ant-message-notice').count(), 0);
                    await row(81).waitFor({state: 'visible'});
                } finally {
                    release();
                }
            }
        });
        await check('import history loads each server page and retries the selected page', async () => {
            const endpoint = '**/api/v*/ingest/jobs/list?**';
            const requests = [];
            const orderedIds = Array.from({length: 21}, (_, index) => 121 - index);
            const routePage = async route => {
                const request = route.request();
                const params = new URL(request.url()).searchParams;
                assert.equal(request.method(), 'GET');
                assert.equal(params.get('taskid'), '42');
                const current = Number(params.get('page_no') || '1');
                const size = Number(params.get('page_size') || '10');
                requests.push([params.get('page_no'), params.get('page_size')]);
                if (current === 2 && requests.filter(([number]) => number === '2').length === 1) {
                    await route.fulfill({status: 200, json: {status: 503, message: 'Fixture page unavailable'}});
                    return;
                }
                const records = orderedIds.slice((current - 1) * size, current * size)
                    .map(job_id => ({job_id, job_status: 'SUCCEED'}));
                await route.fulfill({status: 200, json: {
                    status: 200, data: {records, total: orderedIds.length, current, size},
                }});
            };
            const ids = page.locator('tbody tr[data-row-key] td:first-child');
            const expectRows = async expected => {
                await ids.filter({hasText: new RegExp('^' + expected[0] + '$')}).waitFor();
                assert.deepEqual((await ids.allTextContents()).map(Number), expected);
            };
            const pagination = page.locator('.ant-pagination');
            const selectPage = number => pagination.getByTitle(String(number), {exact: true}).click();
            await page.route(endpoint, routePage);
            try {
                await page.goto(base + '/task/detail/42');
                await expectRows(orderedIds.slice(0, 10));
                assert.deepEqual(requests[0], ['1', '10']);

                await pagination.getByTitle('2', {exact: true}).press('Enter');
                const retry = page.getByRole('button', {name: '重试执行记录', exact: true});
                await retry.waitFor();
                assert.equal(await ids.count(), 0);
                await retry.click();
                await expectRows(orderedIds.slice(10, 20));
                await screenshot(page, 'import-history-page-2');

                await selectPage(3);
                await expectRows(orderedIds.slice(20));

                await pagination.getByRole('combobox').click();
                await page.locator('.ant-select-item-option').filter({hasText: /^20/}).click();
                await expectRows(orderedIds.slice(0, 20));
                assert.deepEqual(requests, [['1', '10'], ['2', '10'], ['2', '10'], ['3', '10'], ['1', '20']]);
            }
            finally {
                await page.unroute(endpoint, routePage);
            }
        });
    }

    try {
        // Each group owns its session, routes and fixture state. Keep dependent checks
        // sequential within a group and finish all groups before collecting evidence.
        const groups = [workbench, queryAndCanvas, tasksAndOperations, algorithmsAndImports];
        const results = await Promise.allSettled(groups.map(async group => group(await setup(browser, true))));
        const failed = results.find(result => result.status === 'rejected');
        if (failed) throw failed.reason;
    }
    catch (e) {
        failure = e.message;
        console.error(e.stack);
        for (const [contextIndex, ctx] of browser.contexts().entries()) {
            for (const [pageIndex, p] of ctx.pages().entries()) {
                console.log('PAGE', p.url(), await p.locator('body').innerText());
                await screenshot(p, `failure-context-${contextIndex}-page-${pageIndex}`);
            }
        }
    }
    finally {
        fs.writeFileSync(path.join(output, 'browser-report.json'), JSON.stringify({ status: !failure && checks.every(x => x.status === 'passed') && !errors.length && !unexpected.size ? 'passed' : 'failed', observedAt: new Date().toISOString(), browserVersion: browser.version(), timezone: 'Asia/Taipei', scope: 'Actual Chromium UI against mocked API responses; not real-cluster acceptance', checks, unexpectedApi: [...unexpected], pageErrors: errors, failure }, null, 2) + '\n');
        await browser.close();
    }
    if (failure || checks.some(x => x.status === 'failed') || errors.length || unexpected.size)
        process.exitCode = 1;
}
if (require.main === module) {
    main().catch(error => { console.error(error.stack); process.exitCode = 1; });
}
module.exports = {sessionFixture, queryFixture, graphViewFixture, graphsBySpace};
