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
import CustomizedPaths from './Oltp/CustomizedPaths/Home';
import MultiNodesShortestPath from './Oltp/MultiNodesShortestPath';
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
    request.post.mockResolvedValue({status: 200, data: {graph_view: graph}});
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

test.each(forms)('%s uses the submitted explicit IDs for highlights', async (_, Component, algorithm, selector) => {
    const explicitGraph = {...graph, vertices: [...graph.vertices, {id: 12, label: 'person', properties: {}}]};
    request.post.mockResolvedValue({status: 200, data: {graph_view: explicitGraph}});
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
