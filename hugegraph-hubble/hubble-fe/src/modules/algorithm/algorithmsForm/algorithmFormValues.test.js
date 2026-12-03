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

import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import FindShortestPath from './Oltp/FindShortestPath';
import SameNeighborsBatch from './Oltp/SameNeighborsBatch';
import FilterSubGraphMatching from './Olap/FilterSubGraphMatching';
import GraphAnalysisContext from '../../Context';
import request from '../../../api/request';
import chinese from '../../../i18n/resources/zh-CN/modules/analysis.json';

jest.mock('./AlgorithmPanel', () => ({title, children}) => <div>{title}{children}</div>);
jest.mock('../../../api/request', () => ({__esModule: true, default: {post: jest.fn()}}));
jest.mock('react-i18next', () => ({
    ...jest.requireActual('react-i18next'),
    useTranslation: () => ({t: key => key}),
}));

const renderForm = Component => render(
    <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'hugegraph'}}>
        <Component handleFormSubmit={() => jest.fn()} updateCurrentAlgorithm={jest.fn()} />
    </GraphAnalysisContext.Provider>
);

beforeEach(() => {
    localStorage.clear();
    request.post.mockReset().mockResolvedValue({status: 200, data: {}});
    window.matchMedia = jest.fn().mockReturnValue({matches: false, addListener: jest.fn(), removeListener: jest.fn()});
});

test.each([
    ['vertex`42`west', '`12`', 'vertex`42`west', 12],
    ['vertex`east`west', '\\`12`', 'vertex`east`west', '`12`'],
])('shortest path sends each ID according to its full input value', async (
    source, target, expectedSource, expectedTarget
) => {
    const {container} = renderForm(FindShortestPath);
    fireEvent.change(screen.getByLabelText('source', {exact: true}), {target: {value: source}});
    fireEvent.change(screen.getByLabelText('target', {exact: true}), {target: {value: target}});
    fireEvent.submit(container.querySelector('form'));

    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    const [endpoint, payload] = request.post.mock.calls[0];
    expect(endpoint).toMatch(/\/graphspaces\/DEFAULT\/graphs\/hugegraph\/algorithms\/oltp\//);
    expect(JSON.parse(JSON.stringify(payload))).toMatchObject({
        source: expectedSource, target: expectedTarget, capacity: 10000000, skip_degree: 0,
    });
});

test('neighbor batches preserve nested ID pairs and omit empty optional fields', async () => {
    const {container} = renderForm(SameNeighborsBatch);
    fireEvent.change(screen.getByLabelText('vertex_list', {exact: true}), {
        target: {value: 'left`17`side,`22`,0007,\\`22`'},
    });
    fireEvent.submit(container.querySelector('form'));

    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    const [, payload] = request.post.mock.calls[0];
    expect(payload.vertex_list).toEqual([['left`17`side', 22], ['0007', '`22`']]);
    expect(payload).not.toHaveProperty('label');
});

test('subgraph matching sends the built-in example as a valid JSON array string', async () => {
    const {container} = renderForm(FilterSubGraphMatching);
    const config = screen.getByLabelText('subgraph.query_graph_config', {exact: true});
    fireEvent.change(screen.getByLabelText('worker', {exact: true}), {target: {value: '1'}});
    fireEvent.submit(container.querySelector('form'));

    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    const [endpoint, payload] = request.post.mock.calls[0];
    expect(endpoint).toBe('/graphspaces/DEFAULT/graphs/hugegraph/algorithms/olap');
    expect(payload).toMatchObject({algorithm: 'subgraph-match', worker: 1, params: {
        'subgraph.query_graph_config': config.value,
    }});
    const graph = JSON.parse(payload.params['subgraph.query_graph_config']);
    expect(graph.length).toBeGreaterThan(1);
    const ids = new Set(graph.map(vertex => vertex.id));
    const edges = graph.flatMap(vertex => vertex.edges ?? []);
    expect(edges.length).toBeGreaterThan(0);
    expect(edges.every(edge => ids.has(edge.targetId))).toBe(true);
});

test.each(['[{"id":"A",}]', '{"id":"A"}', '[]', '[42]'])('subgraph matching blocks invalid graph input %s', async value => {
    const {container} = renderForm(FilterSubGraphMatching);
    fireEvent.change(screen.getByLabelText('worker', {exact: true}), {target: {value: '1'}});
    fireEvent.change(screen.getByLabelText('subgraph.query_graph_config', {exact: true}), {target: {value}});
    await act(async () => fireEvent.submit(container.querySelector('form')));
    expect(request.post).not.toHaveBeenCalled();
    expect(await screen.findByText('analysis.algorithm.olap.filter_subgraph_matching.invalid_query_graph_config'))
        .toBeVisible();
});

test('Chinese nearest help names the whole field for both values', () => {
    const {tooltip} = chinese.analysis.algorithm.nearest_item;
    expect(tooltip).toMatch(/nearest\s*为\s*true/u);
    expect(tooltip).toMatch(/nearest\s*为\s*false/u);
    expect(tooltip).not.toContain('\n');
});
