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
import FusiformSimilarity from './Oltp/FusiformSimilarity';
import OltpItem from './Oltp/OltpItem';
import {algorithmFormStorageKey} from './algorithmFormPersistence';
import {ALGORITHM_NAME, getCanonicalAlgorithmName} from '../../../utils/constants';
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

const fillFusiform = () => {
    fireEvent.change(screen.getByLabelText('ids', {exact: true}), {target: {value: 'source-id'}});
    fireEvent.change(screen.getByLabelText('min_neighbors', {exact: true}), {target: {value: '2'}});
    fireEvent.change(screen.getByLabelText('alpha', {exact: true}), {target: {value: '0.5'}});
    fireEvent.change(screen.getByLabelText('top', {exact: true}), {target: {value: '4'}});
    return screen.getByLabelText('group_property', {exact: true});
};

test('fusiform omits both grouping fields when only the property name is cleared', async () => {
    const {container} = renderForm(FusiformSimilarity);
    const group = fillFusiform();
    expect(group).toHaveRole('textbox');
    const minimum = screen.getByLabelText('min_groups', {exact: true});
    fireEvent.change(group, {target: {value: 'department'}});
    fireEvent.change(minimum, {target: {value: '2'}});
    fireEvent.submit(container.querySelector('form'));

    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    const [endpoint, grouped] = request.post.mock.calls[0];
    expect(endpoint).toBe('/graphspaces/DEFAULT/graphs/hugegraph/algorithms/oltp/fusiformsimilarity');
    expect(grouped).toMatchObject({
        group_property: 'department', min_groups: 2, min_neighbors: 2, alpha: 0.5, top: 4,
        sources: {ids: ['source-id']},
    });

    fireEvent.change(group, {target: {value: ''}});
    fireEvent.submit(container.querySelector('form'));
    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(2));
    expect(minimum).toHaveValue('2');
    const {group_property: _property, min_groups: _minimum, ...ungrouped} = grouped;
    expect(request.post.mock.calls[1]).toStrictEqual([endpoint, ungrouped]);
});

test('fusiform requires a minimum group count only when grouping', async () => {
    const {container} = renderForm(FusiformSimilarity);
    const group = fillFusiform();
    fireEvent.change(group, {target: {value: 'department'}});
    await act(async () => fireEvent.submit(container.querySelector('form')));
    expect(request.post).not.toHaveBeenCalled();
    expect(screen.getByLabelText('min_groups', {exact: true})).toHaveAttribute('aria-invalid', 'true');

    fireEvent.change(group, {target: {value: ' '}});
    fireEvent.submit(container.querySelector('form'));
    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    const [, ungrouped] = request.post.mock.calls[0];
    expect(ungrouped).not.toHaveProperty('group_property');
    expect(ungrouped).not.toHaveProperty('min_groups');
});

test('fusiform clears a group-count error when the property name is cleared', async () => {
    const {container} = renderForm(FusiformSimilarity);
    const group = fillFusiform();
    const minimum = screen.getByLabelText('min_groups', {exact: true});
    const form = container.querySelector('form');
    fireEvent.change(group, {target: {value: 'department'}});

    for (const value of ['0', '1.5']) {
        fireEvent.change(minimum, {target: {value}});
        await act(async () => fireEvent.submit(form));
        expect(minimum).toHaveAttribute('aria-invalid', 'true');
        expect(request.post).not.toHaveBeenCalled();
    }

    fireEvent.change(group, {target: {value: ''}});
    await waitFor(() => expect(minimum).not.toHaveAttribute('aria-invalid'));
    expect(minimum).toHaveValue('1.5');
    fireEvent.submit(form);
    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    const [, ungrouped] = request.post.mock.calls[0];
    expect(ungrouped).not.toHaveProperty('group_property');
    expect(ungrouped).not.toHaveProperty('min_groups');

    fireEvent.change(group, {target: {value: 'department'}});
    await waitFor(() => expect(minimum).toHaveAttribute('aria-invalid', 'true'));
    await act(async () => fireEvent.submit(form));
    expect(request.post).toHaveBeenCalledTimes(1);
});

test('subgraph matching sends the built-in example as a valid JSON array string', async () => {
    const {container} = renderForm(FilterSubGraphMatching);
    const config = screen.getByLabelText('subgraph.query_graph_config', {exact: true});
    fireEvent.change(screen.getByLabelText('worker', {exact: true}), {target: {value: '1'}});
    fireEvent.submit(container.querySelector('form'));

    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    const [endpoint, payload] = request.post.mock.calls[0];
    expect(endpoint).toBe('/graphspaces/DEFAULT/graphs/hugegraph/algorithms/olap');
    expect(payload).toMatchObject({algorithm: 'subgraph-match', worker: 1});
    expect(payload.params['subgraph.query_graph_config']).not.toMatch(/[\r\n]/);
    const graph = JSON.parse(payload.params['subgraph.query_graph_config']);
    expect(graph).toEqual(JSON.parse(config.value));
    expect(graph.length).toBeGreaterThan(1);
    const ids = new Set(graph.map(vertex => vertex.id));
    const edges = graph.flatMap(vertex => vertex.edges ?? []);
    expect(edges.length).toBeGreaterThan(0);
    expect(edges.every(edge => ids.has(edge.targetId))).toBe(true);
});

test('subgraph matching preserves large IDs and string whitespace in multiline input', async () => {
    const {container} = renderForm(FilterSubGraphMatching);
    const vertex = '{"id":9007199254740993,"label":"two  spaces"}';
    fireEvent.change(screen.getByLabelText('worker', {exact: true}), {target: {value: '1'}});
    fireEvent.change(screen.getByLabelText('subgraph.query_graph_config', {exact: true}), {
        target: {value: `[\n${vertex}\n]`},
    });
    fireEvent.submit(container.querySelector('form'));
    await waitFor(() => expect(request.post).toHaveBeenCalledTimes(1));
    expect(request.post.mock.calls[0][1].params['subgraph.query_graph_config']).toBe(`[${vertex}]`);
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

const mountPathsDraft = values => {
    const {PATHS} = ALGORITHM_NAME;
    const storageKey = algorithmFormStorageKey('DEFAULT', 'hugegraph', getCanonicalAlgorithmName(PATHS));
    const saved = JSON.stringify(values);
    localStorage.setItem(storageKey, saved);
    render(
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'hugegraph'}}>
            <OltpItem algorithmName={PATHS} handleFormSubmit={() => () => jest.fn()} updateCurrentAlgorithm={jest.fn()} />
        </GraphAnalysisContext.Provider>
    );
    const run = () => screen.getByRole('button', {name: 'analysis.algorithm.run'});
    return {run, storageKey, saved};
};

test('runs a restored Paths draft by button or shortcut without editing it', async () => {
    jest.useFakeTimers();
    try {
        const {run, storageKey, saved} = mountPathsDraft({source: '`42`', target: 'destination', max_depth: 3});
        const source = screen.getByLabelText('source', {exact: true});
        expect(source).toHaveValue('`42`');
        expect(screen.getByLabelText('target', {exact: true})).toHaveValue('destination');
        await act(async () => jest.advanceTimersByTimeAsync(300));
        expect(run()).toBeEnabled();

        expect(request.post).not.toHaveBeenCalled();
        expect(localStorage.getItem(storageKey)).toBe(saved);
        await act(async () => fireEvent.click(run()));
        expect(request.post).toHaveBeenCalledTimes(1);
        expect(request.post.mock.calls[0][1]).toMatchObject({source: 42, target: 'destination', max_depth: 3});
        await act(async () => fireEvent.keyDown(source, {key: 'Enter', ctrlKey: true}));
        expect(request.post).toHaveBeenCalledTimes(2);
    }
    finally {
        jest.useRealTimers();
    }
});

test.each([
    ['missing target', {source: 'origin', max_depth: 3}, 'target'],
    ['invalid depth', {source: 'origin', target: 'destination', max_depth: 0}, 'max_depth'],
])('keeps a restored Paths draft disabled with %s', async (_case, values, invalidField) => {
    const {run, storageKey, saved} = mountPathsDraft(values);
    const invalid = screen.getByLabelText(invalidField, {exact: true});
    await waitFor(() => expect(invalid).toHaveAttribute('aria-invalid', 'true'));
    expect(run()).toBeDisabled();
    fireEvent.keyDown(screen.getByLabelText('source', {exact: true}), {key: 'Enter', ctrlKey: true});
    expect(request.post).not.toHaveBeenCalled();
    expect(localStorage.getItem(storageKey)).toBe(saved);
});
