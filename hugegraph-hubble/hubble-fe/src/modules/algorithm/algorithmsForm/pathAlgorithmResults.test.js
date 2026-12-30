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


import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {ConfigProvider} from 'antd';
import {readPathResult} from './utils';
import AllPaths from './Oltp/AllPaths';
import CustomizedCrosspoints from './Oltp/CustomizedCrosspoints/Home';
import CustomizedPaths from './Oltp/CustomizedPaths/Home';
import JaccardSimilarityPost from './Oltp/JaccardSimilarityPost';
import KneighborPost from './Oltp/KneighborPost';
import MultiNodesShortestPath from './Oltp/MultiNodesShortestPath';
import TemplatePaths from './Oltp/TemplatePaths/Home';
import GraphAnalysisContext from '../../Context';
import {GRAPH_STATUS} from '../../../utils/constants';
import request from '../../../api/request';

jest.mock('./AlgorithmPanel', () => ({title, children}) => <div>{title}{children}</div>);
jest.mock('../../../api/request', () => ({__esModule: true, default: {post: jest.fn()}}));
jest.mock('react-i18next', () => ({
    ...jest.requireActual('react-i18next'),
    useTranslation: () => ({t: key => key}),
}));

const {LOADING, SUCCESS, FAILED} = GRAPH_STATUS;
const graph = {
    vertices: [
        {id: 'p1', label: 'person', properties: {age: 30}},
        {id: 'p2', label: 'person', properties: {age: 20}},
        {id: 'office', label: 'company', properties: {age: 30}},
    ],
    edges: [],
};
const forms = [
    ['Customized Paths', CustomizedPaths, 'customizedpaths', 'sources'],
    ['Multi Nodes Shortest Path', MultiNodesShortestPath, 'multinodeshortestpath', 'vertices'],
];
const endpoint = name => `/graphspaces/DEFAULT/graphs/hugegraph/algorithms/oltp/${name}`;
const placeholder = field => `analysis.algorithm.form.vertices_${field}_placeholder`;
const options = startNodes => ({endPointsId: {startNodes, endNodes: []}});

beforeEach(() => {
    request.post.mockReset();
    localStorage.clear();
    window.matchMedia = query => ({
        matches: false, media: query, addListener: jest.fn(), removeListener: jest.fn(),
        addEventListener: jest.fn(), removeEventListener: jest.fn(), dispatchEvent: jest.fn(),
    });
});

const renderForm = (Component, selectorName) => {
    const complete = jest.fn();
    const begin = jest.fn(() => complete);
    const {container} = render(
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'hugegraph'}}>
            <ConfigProvider theme={{token: {motion: false}}}>
                <Component handleFormSubmit={begin} updateCurrentAlgorithm={jest.fn()} />
            </ConfigProvider>
        </GraphAnalysisContext.Provider>
    );
    fireEvent.click(screen.getByText(`${selectorName}:`));
    const runButton = () => container.querySelector('button.ant-btn-primary');
    return {begin, complete, runButton};
};

const fill = (field, value) => fireEvent.change(screen.getByPlaceholderText(placeholder(field)), {
    target: {value},
});
const fillProperties = () => {
    fill('label', 'person');
    fill('properties', 'age=30');
};

const run = async button => {
    await waitFor(() => expect(button()).toBeEnabled());
    await act(async () => fireEvent.click(button()));
};

test.each(forms)('%s highlights the selected vertices in the returned graph', async (
    _, Component, algorithm, selector
) => {
    request.post.mockResolvedValue({status: 200, data: {
        graph_view: graph,
        path_endpoints: {sources: ['p2'], targets: ['office']},
    }});
    const {begin, complete, runButton} = renderForm(Component, selector);
    fillProperties();

    await run(runButton);
    expect(begin).toHaveBeenCalledWith(LOADING);
    expect(request.post).toHaveBeenCalledWith(endpoint(algorithm), expect.objectContaining({
        [selector]: {label: 'person', properties: {age: 30}},
    }));
    expect(complete).toHaveBeenCalledWith(SUCCESS, graph, undefined, options(['p1']));
    expect(runButton()).not.toHaveClass('ant-btn-loading');
});

test.each(forms)('%s highlights a numeric selector serialized as a LONG string', async (
    _, Component, algorithm, selector
) => {
    const graphView = {
        vertices: [
            {id: 'match', label: 'person', properties: {account: '2147483648'}},
            {id: 'other', label: 'person', properties: {account: '2147483648'}},
        ],
        edges: [],
    };
    request.post.mockResolvedValue({status: 200, data: {
        graph_view: graphView,
        path_endpoints: {sources: ['match'], targets: []},
    }});
    const {complete, runButton} = renderForm(Component, selector);
    fill('label', 'person');
    fill('properties', 'account=2147483648');

    await run(runButton);
    expect(request.post).toHaveBeenCalledWith(endpoint(algorithm), expect.objectContaining({
        [selector]: {label: 'person', properties: {account: 2147483648}},
    }));
    expect(complete).toHaveBeenCalledWith(SUCCESS, graphView, undefined, options(['match']));
});

test.each(forms.flatMap(form => ['a=b', 'a=b`12`', '`12`'].map(value => [...form, value])))(
    '%s preserves quoted endpoint properties', async (_, Component, algorithm, selector, value) => {
        const graphView = {
            vertices: [
                {id: 'match', label: 'person', properties: {tag: value}},
                {id: 'other', label: 'person', properties: {tag: 'a'}},
            ],
            edges: [],
        };
        request.post.mockResolvedValue({status: 200, data: {graph_view: graphView}});
        const {complete, runButton} = renderForm(Component, selector);
        fill('label', 'person');
        fill('properties', `tag='${value}'`);

        await run(runButton);
        expect(request.post).toHaveBeenCalledWith(endpoint(algorithm), expect.objectContaining({
            [selector]: {label: 'person', properties: {tag: value}},
        }));
        expect(complete).toHaveBeenCalledWith(SUCCESS, graphView, undefined, options(['match']));
    }
);

test.each(forms)('%s uses the submitted explicit IDs for highlights', async (_, Component, algorithm, selector) => {
    const explicitGraph = {...graph, vertices: [...graph.vertices, {id: 12, label: 'person', properties: {}}]};
    request.post.mockResolvedValue({status: 200, data: {
        graph_view: explicitGraph,
        path_endpoints: {sources: [], targets: []},
    }});
    const {complete, runButton} = renderForm(Component, selector);
    fill('ids', 'p2,`12`');

    await run(runButton);
    expect(request.post).toHaveBeenCalledWith(endpoint(algorithm), expect.objectContaining({
        [selector]: {ids: ['p2', 12]},
    }));
    expect(complete).toHaveBeenCalledWith(SUCCESS, explicitGraph, undefined, options(['p2', 12]));
});

test.each(forms)('%s completes an empty property selection', async (_, Component, _algorithm, selector) => {
    request.post.mockResolvedValue({status: 200, data: {}});
    const {complete, runButton} = renderForm(Component, selector);
    fillProperties();

    await run(runButton);
    expect(complete).toHaveBeenCalledWith(SUCCESS, {}, undefined, options([]));
    expect(runButton()).not.toHaveClass('ant-btn-loading');
});

test.each(forms)('%s can run again after an unreadable result', async (_, Component, _algorithm, selector) => {
    request.post.mockResolvedValueOnce({status: 200, data: {graph_view: {vertices: {invalid: true}, edges: []}}})
        .mockResolvedValueOnce({status: 200, data: {graph_view: graph}});
    const {complete, runButton} = renderForm(Component, selector);
    fillProperties();

    await run(runButton);
    expect(complete).toHaveBeenCalledWith(FAILED, {}, 'analysis.query_result.run_failed');
    expect(runButton()).not.toHaveClass('ant-btn-loading');
    await run(runButton);
    expect(complete).toHaveBeenLastCalledWith(SUCCESS, graph, undefined, options(['p1']));
});

const remainingForms = [
    ['All Paths', AllPaths, 'advancedPaths', true, {endPointsId: {startNodes: [12], endNodes: ['24', 25]}, pathNum: 3}],
    ['Template Paths', TemplatePaths, 'templatepaths', true, options([12, '24', 25])],
    ['Customized Crosspoints', CustomizedCrosspoints, 'customizedcrosspoints', false, options([12])],
];

const fillEndpoints = (hasTargets, fields) => {
    if (hasTargets) fireEvent.click(screen.getByText('targets:'));
    for (const [field, values] of Object.entries(fields)) {
        const inputs = screen.getAllByPlaceholderText(placeholder(field));
        fireEvent.change(inputs[0], {target: {value: values[0]}});
        if (hasTargets) fireEvent.change(inputs[1], {target: {value: values[1]}});
    }
};

test.each(remainingForms)('%s highlights sanitized endpoint IDs with their submitted types', async (
    _, Component, algorithm, hasTargets, resultOptions
) => {
    const vertices = [12, '12', 24, '24', 25, '25'].map(id => ({id, label: 'person', properties: {}}));
    const graphView = {vertices, edges: []};
    request.post.mockResolvedValue({status: 200, data: {graph_view: graphView, pathnum: 3}});
    const {begin, complete, runButton} = renderForm(Component, 'sources');
    fillEndpoints(hasTargets, {ids: ['`12`', '24,`25`']});

    await run(runButton);
    expect(begin).toHaveBeenCalledWith(LOADING);
    expect(request.post).toHaveBeenCalledWith(endpoint(algorithm), expect.objectContaining(
        hasTargets ? {sources: {ids: [12]}, targets: {ids: ['24', 25]}} : {sources: {ids: [12]}}
    ));
    expect(complete).toHaveBeenCalledWith(SUCCESS, graphView, undefined, resultOptions);
});

test.each([
    ['All Paths', AllPaths, 'advancedPaths', 'sources', true,
        {endPointsId: {startNodes: ['first'], endNodes: ['last']}, pathNum: 1}],
    ['Template Paths', TemplatePaths, 'templatepaths', 'sources', true, options(['first', 'last'])],
    ['Customized Crosspoints', CustomizedCrosspoints, 'customizedcrosspoints', 'sources', false, options(['first'])],
    ['Customized Paths', CustomizedPaths, 'customizedpaths', 'sources', false, options(['first'])],
    ['Multi Nodes Shortest Path', MultiNodesShortestPath, 'multinodeshortestpath', 'vertices', false,
        options(['first', 'last'])],
])('%s uses the vertices returned for a server-side predicate', async (
    _, Component, algorithm, selector, hasTargets, resultOptions
) => {
    const graphView = {
        vertices: [
            {id: 'first', label: 'person', properties: {age: 40}},
            {id: 'middle', label: 'person', properties: {age: 10}},
            {id: 'last', label: 'person', properties: {age: 50}},
        ],
        edges: [],
    };
    const response = {graph_view: graphView, path_endpoints: {sources: ['first'], targets: ['last']}, pathnum: 1};
    const invalidResults = [
        {...response, graph_view: {...graphView, vertices: {invalid: true}}},
        {...response, graph_view: {...graphView, edges: {invalid: true}}},
        {...response, path_endpoints: {...response.path_endpoints, sources: 'first'}},
        {...response, path_endpoints: {...response.path_endpoints, sources: [{}]}},
        {...response, path_endpoints: {...response.path_endpoints, targets: [null]}},
    ];
    invalidResults.forEach(data => request.post.mockResolvedValueOnce({status: 200, data}));
    request.post.mockResolvedValue({status: 200, data: response});
    const {complete, runButton} = renderForm(Component, selector);
    fillEndpoints(hasTargets, {label: ['person', 'person'], properties: ["age='P.gt(30)'", "age='P.gt(45)'"]});

    for (const _ of invalidResults) {
        await run(runButton);
        expect(complete).toHaveBeenLastCalledWith(FAILED, {}, 'analysis.query_result.run_failed');
        expect(runButton()).not.toHaveClass('ant-btn-loading');
    }
    await run(runButton);
    expect(request.post).toHaveBeenCalledWith(endpoint(algorithm), expect.objectContaining({
        [selector]: {label: 'person', properties: {age: 'P.gt(30)'}},
    }));
    expect(complete).toHaveBeenLastCalledWith(SUCCESS, graphView, undefined, resultOptions);
});

test.each([
    ['decimal', 10, ''],
    ['hexadecimal', 16, '0x'],
    ['binary', 2, '0b'],
    ['octal', 8, '0o'],
])('All Paths sends long %s endpoint IDs as exact JSON integers', async (_, radix, prefix) => {
    request.post.mockResolvedValue({status: 200, data: {graph_view: {vertices: [], edges: []}}});
    const {complete, runButton} = renderForm(AllPaths, 'sources');
    const source = 9007199254740993n;
    const target = 9223372036854775807n;
    const vertexId = id => `\`${prefix}${id.toString(radix)}\``;
    fillEndpoints(true, {ids: [`${vertexId(source)},007`, vertexId(target)]});

    await run(runButton);
    expect(request.post).toHaveBeenCalledTimes(1);
    const [url, body, config] = request.post.mock.lastCall;
    expect(url).toBe(endpoint('advancedPaths'));
    expect(body).toContain(`"sources":{"ids":[${source},"007"]}`);
    expect(body).toContain(`"targets":{"ids":[${target}]}`);
    expect(config.headers['Content-Type']).toMatch(/^application\/json/);
    expect(complete.mock.lastCall[3].endPointsId).toEqual({startNodes: [source, '007'], endNodes: [target]});
});

test.each(['`9223372036854775808`', '`0x8000000000000000`'])(
    'All Paths rejects out-of-range numeric ID %s before sending a request', async id => {
        const {complete, runButton} = renderForm(AllPaths, 'sources');
        fillEndpoints(true, {ids: [id, '`1`']});

        await run(runButton);
        expect(request.post).not.toHaveBeenCalled();
        expect(complete).toHaveBeenCalledWith(FAILED, {}, expect.any(String));
        expect(runButton()).not.toHaveClass('ant-btn-loading');
    }
);

test.each(remainingForms)('%s retries after an unreadable result and handles missing vertices', async (
    _, Component, algorithm, hasTargets
) => {
    request.post.mockResolvedValueOnce({status: 200, data: {graph_view: {vertices: {invalid: true}}}})
        .mockResolvedValueOnce({status: 200, data: {}});
    const {complete, runButton} = renderForm(Component, 'sources');
    fillEndpoints(hasTargets, {label: ['person', 'person'], properties: ['age=30', 'age=20']});

    await run(runButton);
    expect(complete).toHaveBeenCalledWith(FAILED, {}, 'analysis.query_result.run_failed');
    expect(runButton()).not.toHaveClass('ant-btn-loading');
    await run(runButton);
    const expected = algorithm === 'advancedPaths' ? {...options([]), pathNum: undefined} : options([]);
    expect(complete).toHaveBeenLastCalledWith(SUCCESS, {}, undefined, expected);
    expect(runButton()).not.toHaveClass('ant-btn-loading');
});

test.each(remainingForms)('%s releases Run after an upstream request fails', async (_, Component, _algorithm, hasTargets) => {
    request.post.mockRejectedValue({response: {status: 502, data: {message: 'Temporary upstream failure'}}});
    const {complete, runButton} = renderForm(Component, 'sources');
    fillEndpoints(hasTargets, {ids: ['`12`', '`25`']});

    await run(runButton);
    expect(complete).toHaveBeenCalledWith(FAILED, {}, 'Temporary upstream failure');
    expect(runButton()).not.toHaveClass('ant-btn-loading');
});

test('Jaccard preserves a quoted equals sign in the edge filter and omits a cleared filter', async () => {
    request.post.mockResolvedValue({status: 200, data: {}});
    const {runButton} = renderForm(JaccardSimilarityPost, 'steps');
    fireEvent.change(screen.getByLabelText('vertex'), {target: {value: 'source'}});
    const properties = screen.getByLabelText('properties');
    fireEvent.change(properties, {target: {value: "tag='a=b'"}});
    await run(runButton);
    expect(request.post).toHaveBeenCalledWith(endpoint('jaccardSimilarity_post'), expect.objectContaining({
        step: expect.objectContaining({properties: {tag: 'a=b'}}),
    }));

    fireEvent.change(properties, {target: {value: ''}});
    await run(runButton);
    expect(request.post.mock.lastCall[1].step).not.toHaveProperty('properties');
});

test('K-neighbor preserves a quoted equals sign in both edge and vertex filters', async () => {
    request.post.mockResolvedValue({status: 200, data: {}});
    const {runButton} = renderForm(KneighborPost, 'steps');
    fireEvent.change(screen.getByLabelText('source'), {target: {value: 'source'}});
    const [edgeProperties, vertexProperties] = screen.getAllByLabelText('properties');
    fireEvent.change(edgeProperties, {target: {value: "tag='a=b'"}});
    fireEvent.change(vertexProperties, {target: {value: "tag='c=d'"}});
    await run(runButton);
    expect(request.post).toHaveBeenCalledWith(endpoint('kneighbor_post'), expect.objectContaining({
        steps: expect.objectContaining({
            edge_steps: [{properties: {tag: 'a=b'}}],
            vertex_steps: [{properties: {tag: 'c=d'}}],
        }),
    }));

    fireEvent.change(edgeProperties, {target: {value: ''}});
    await run(runButton);
    const {steps} = request.post.mock.lastCall[1];
    expect(steps).not.toHaveProperty('edge_steps');
    expect(steps.vertex_steps).toEqual([{properties: {tag: 'c=d'}}]);
});

test('reads typed path endpoints without losing precision or merging text IDs', () => {
    const id = '9007199254740993';
    const {endpoints} = readPathResult({path_endpoints: {
        sources: [id], targets: ['legacy'],
        typed_sources: [{id, numeric: true}, {id, numeric: false}],
    }});
    expect(endpoints).toEqual({sources: [BigInt(id), id], targets: ['legacy']});
});
