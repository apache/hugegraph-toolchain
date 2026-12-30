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
import {message} from 'antd';
import DynamicAddNode from './DynamicAddNode';
import Search from './Search';
import GraphAnalysisContext from '../Context';
import * as api from '../../api';

jest.mock('react-i18next', () => {
    const t = key => key;
    return {...jest.requireActual('react-i18next'), useTranslation: () => ({t})};
});
jest.mock('../../api', () => ({manage: {getMetaVertexLink: jest.fn(), getMetaEdge: jest.fn()}}));

beforeAll(() => {
    window.matchMedia = query => ({matches: false, media: query, addListener: jest.fn(), removeListener: jest.fn(),
        addEventListener: jest.fn(), removeEventListener: jest.fn(), dispatchEvent: jest.fn()});
});

const filterKey = name => `analysis.canvas.filter_drawer.${name}`;
const chooseSearchOption = async (view, id, value) => {
    fireEvent.mouseDown(view.container.querySelector(`#${id}`));
    const option = await screen.findByText(value, {selector: '.ant-select-item-option-content'});
    await act(async () => fireEvent.click(option));
};

test.each([true, false])('keeps mounted graph drawers safe while new graph Schema loads (open: %s)', async open => {
    const viewFor = (graph, schema) => (
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph}}>
            <DynamicAddNode open={open} drawerInfo={schema} />
        </GraphAnalysisContext.Provider>
    );
    const schemaFor = name => [{name, id_strategy: 'AUTOMATIC', properties: []}];
    const view = render(viewFor('graph-a', schemaFor('old-person')));
    // Home immediately hides the previous graph's Schema, before graph B responds.
    view.rerender(viewFor('graph-b', undefined));
    view.rerender(viewFor('graph-b', []));
    view.rerender(viewFor('graph-b', schemaFor('new-person')));
    if (open) {
        fireEvent.mouseDown(screen.getByRole('combobox', {name: /dynamic_add.vertex_type/}));
        await waitFor(() => expect(screen.getByText('new-person', {
            selector: '.ant-select-item-option-content',
        })).toBeVisible());
        expect(screen.queryByText('old-person', {selector: '.ant-select-item-option-content'})).not.toBeInTheDocument();
    }
});

test.each([true, false])('keeps mounted expansion search safe while property keys load (open: %s)', open => {
    const viewFor = (graph, keys) => (
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph}}>
            <Search open={open} propertykeys={keys} />
        </GraphAnalysisContext.Provider>
    );
    const view = render(viewFor('graph-a', [{name: 'old-name', data_type: 'TEXT'}]));
    view.rerender(viewFor('graph-b', undefined));
    view.rerender(viewFor('graph-b', []));
    view.rerender(viewFor('graph-b', [{name: 'new-age', data_type: 'INT'}]));
});

test('enables a selected search property when its pending Schema type arrives', async () => {
    api.manage.getMetaVertexLink.mockResolvedValue({status: 200, data: ['knows']});
    api.manage.getMetaEdge.mockResolvedValue({status: 200, data: {properties: [{name: 'age'}]}});
    const viewFor = keys => (
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'graph-b'}}>
            <Search open vertexLabel='person' propertykeys={keys} />
        </GraphAnalysisContext.Provider>
    );
    const view = render(viewFor(undefined));
    const choose = async (name, value) => {
        fireEvent.mouseDown(screen.getByRole('combobox', {name: `analysis.canvas.filter_drawer.${name}`}));
        fireEvent.click(await screen.findByText(value, {selector: '.ant-select-item-option-content'}));
    };
    await choose('edge_label', 'knows');
    const add = screen.getByRole('button', {name: 'analysis.canvas.filter_drawer.add_property'});
    await waitFor(() => expect(add).toBeEnabled());
    fireEvent.click(add);
    await choose('property', 'age');
    expect(screen.getByPlaceholderText('analysis.canvas.filter_drawer.placeholder')).toBeDisabled();
    view.rerender(viewFor([{name: 'age', data_type: 'INT'}]));
    expect(screen.getByRole('spinbutton', {name: 'analysis.canvas.filter_drawer.value'})).toBeEnabled();
});

test.each(['old response', 'old failure', 'close and reopen'])('uses only current edge schema after %s', async order => {
    let finishOldEdge;
    const oldEdge = new Promise(resolve => {
        finishOldEdge = resolve;
    });
    api.manage.getMetaVertexLink.mockResolvedValue({status: 200, data: ['first', 'second']});
    api.manage.getMetaEdge.mockImplementation((space, graph, edge) => (
        edge === 'first'
            ? oldEdge
            : Promise.resolve({status: 200, data: {properties: [{name: 'current-age'}]}})
    ));
    const viewFor = (vertexId, open = true) => (
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'graph-b'}}>
            <Search open={open} vertexLabel='person' vertexId={vertexId} />
        </GraphAnalysisContext.Provider>
    );
    const view = render(viewFor('vertex-1'));
    const option = {selector: '.ant-select-item-option-content'};
    await chooseSearchOption(view, 'edge_label', 'first');
    if (order === 'close and reopen') {
        view.rerender(viewFor('vertex-1', false));
        view.rerender(viewFor('vertex-2'));
    }
    await chooseSearchOption(view, 'edge_label', 'second');
    const add = screen.getByText('analysis.canvas.filter_drawer.add_property', {exact: true}).closest('button');
    await waitFor(() => expect(add).toBeEnabled());
    fireEvent.click(add);
    await act(async () => finishOldEdge(order === 'old failure'
        ? {status: 404}
        : {status: 200, data: {properties: [{name: 'old-name'}]}}));
    expect(screen.queryByText('analysis.canvas.filter_drawer.get_edge_failed')).not.toBeInTheDocument();
    fireEvent.mouseDown(view.container.querySelector('#conditions_0_key'));
    expect(await screen.findByText('current-age', option)).toBeInTheDocument();
    expect(screen.queryByText('old-name', option)).not.toBeInTheDocument();
});

test('invalidates an edge request when only the vertex ID changes while Search stays open', async () => {
    let finishOldEdge;
    api.manage.getMetaVertexLink.mockResolvedValue({status: 200, data: ['knows']});
    api.manage.getMetaEdge.mockImplementationOnce(() => new Promise(resolve => { finishOldEdge = resolve; }));
    const viewFor = vertexId => (
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'graph-b'}}>
            <Search open vertexLabel='person' vertexId={vertexId} />
        </GraphAnalysisContext.Provider>
    );
    const view = render(viewFor('vertex-1'));
    await chooseSearchOption(view, 'edge_label', 'knows');
    await act(async () => view.rerender(viewFor('vertex-2')));
    await act(async () => finishOldEdge({status: 200, data: {properties: [{name: 'old-age'}]}}));
    expect(screen.getByRole('button', {name: filterKey('add_property')})).toBeDisabled();
    expect(screen.getByRole('button', {name: filterKey('filter')})).toBeDisabled();
});

test('retries the same edge after a schema failure without losing direction', async () => {
    let finishRetry;
    const onChange = jest.fn();
    api.manage.getMetaVertexLink.mockResolvedValue({status: 200, data: ['knows']});
    api.manage.getMetaEdge.mockResolvedValueOnce({status: 503})
        .mockImplementationOnce(() => new Promise(resolve => { finishRetry = resolve; }));
    const view = render(
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'graph-b'}}>
            <Search open vertexLabel='person' vertexId='vertex-1' onChange={onChange} />
        </GraphAnalysisContext.Provider>
    );
    try {
        await chooseSearchOption(view, 'direction', 'OUT');
        await chooseSearchOption(view, 'edge_label', 'knows');
        const filter = screen.getByRole('button', {name: filterKey('filter')});
        expect(filter).toBeDisabled();
        const retry = await screen.findByRole('button', {name: filterKey('retry_edge_schema')});
        fireEvent.click(retry);
        expect(filter).toBeDisabled();
        expect(api.manage.getMetaEdge.mock.calls.map(([, , edge]) => edge)).toEqual(['knows', 'knows']);
        await act(async () => finishRetry({status: 200, data: {properties: []}}));
        expect(filter).toBeEnabled();
        await act(async () => fireEvent.click(filter));
        expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
            edge_label: 'knows', direction: 'OUT', conditions: [], vertex_id: 'vertex-1',
        }));
    }
    finally {
        api.manage.getMetaEdge.mockReset();
        await act(async () => message.destroy());
    }
});

test('shows only required validation for a blank LONG and keeps range validation for nonempty input', async () => {
    api.manage.getMetaVertexLink.mockResolvedValue({status: 200, data: ['knows']});
    api.manage.getMetaEdge.mockResolvedValue({status: 200, data: {properties: [{name: 'counter'}]}});
    const view = render(
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'graph-b'}}>
            <Search open vertexLabel='person' propertykeys={[{name: 'counter', data_type: 'LONG'}]} />
        </GraphAnalysisContext.Provider>
    );
    await chooseSearchOption(view, 'edge_label', 'knows');
    const add = screen.getByRole('button', {name: filterKey('add_property')});
    await waitFor(() => expect(add).toBeEnabled());
    fireEvent.click(add);
    await chooseSearchOption(view, 'conditions_0_key', 'counter');
    const input = screen.getByRole('textbox', {name: filterKey('value')});
    const field = input.closest('.ant-form-item');
    const filter = screen.getByRole('button', {name: filterKey('filter')});
    const expectOnlyValueError = expected => waitFor(() => expect(
        Array.from(field.querySelectorAll('.ant-form-item-explain-error'), error => error.textContent)
    ).toEqual([expected]));
    const required = expect.stringMatching(/required/);
    await act(async () => fireEvent.click(filter));
    await expectOnlyValueError(required);

    // A distinct previous error ensures the whitespace assertion sees a new validation result.
    await act(async () => fireEvent.change(input, {target: {value: '1.5'}}));
    await expectOnlyValueError(filterKey('long_range_error'));
    await act(async () => fireEvent.change(input, {target: {value: '   '}}));
    expect(input).toHaveValue('   ');
    await expectOnlyValueError(expect.stringMatching(/cannot be empty/));
});

test.each([['INT', 0], ['BYTE', -12]])('submits a valid %s filter as a number', async (type, value) => {
    const onChange = jest.fn();
    const property = {name: 'ordinary-number', data_type: type};
    api.manage.getMetaVertexLink.mockResolvedValue({status: 200, data: ['knows']});
    api.manage.getMetaEdge.mockResolvedValue({status: 200, data: {properties: [{name: property.name}]}});
    const view = render(
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'graph-b'}}>
            <Search open vertexLabel='person' vertexId='vertex-1' propertykeys={[property]} onChange={onChange} />
        </GraphAnalysisContext.Provider>
    );
    await chooseSearchOption(view, 'edge_label', 'knows');
    await chooseSearchOption(view, 'direction', 'OUT');
    const add = screen.getByText(filterKey('add_property'), {exact: true}).closest('button');
    await waitFor(() => expect(add).toBeEnabled());
    fireEvent.click(add);
    await chooseSearchOption(view, 'conditions_0_key', property.name);
    await chooseSearchOption(view, 'conditions_0_operator', filterKey('rule_option.eq'));
    const input = view.container.querySelector('#conditions_0_value');
    expect(input).toHaveAttribute('role', 'spinbutton');
    await act(async () => fireEvent.change(input, {target: {value: String(value)}}));
    const filter = screen.getByText(filterKey('filter'), {exact: true}).closest('button');
    await act(async () => fireEvent.click(filter));
    await waitFor(() => expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
        edge_label: 'knows', direction: 'OUT', vertex_id: 'vertex-1',
        conditions: [{key: property.name, operator: 'eq', value}],
    })));
});
