/*
 *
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


import {act, fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {ConfigProvider} from 'antd';
import FilterDrawer from './index';
import GraphAnalysisContext from '../../../Context';
import * as api from '../../../../api';
import {filterData} from '../../../../utils/filter';

jest.mock('react-i18next', () => {
    const t = key => key;
    return {...jest.requireActual('react-i18next'), useTranslation: () => ({t})};
});

jest.mock('../../../../api', () => ({
    manage: {
        getMetaPropertyList: jest.fn(),
        getMetaVertexList: jest.fn(),
        getMetaEdgeList: jest.fn(),
    },
}));

jest.setTimeout(30000);

const field = name => `analysis.canvas.filter_drawer.${name}`;

beforeAll(() => {
    window.matchMedia = query => ({
        matches: false, media: query, addListener: jest.fn(), removeListener: jest.fn(),
        addEventListener: jest.fn(), removeEventListener: jest.fn(), dispatchEvent: jest.fn(),
    });
});

beforeEach(() => {
    const metadata = records => ({status: 200, data: {records}});
    api.manage.getMetaPropertyList.mockResolvedValue(metadata([
        {name: 'enabled', data_type: 'BOOLEAN'},
        {name: 'display_name', data_type: 'TEXT'},
        {name: 'aliases', data_type: 'TEXT', cardinality: 'LIST'},
    ]));
    api.manage.getMetaVertexList.mockResolvedValue(metadata([]));
    api.manage.getMetaEdgeList.mockResolvedValue(metadata([]));
});

const buttonText = name => screen.getByText(field(name), {selector: 'button span'});
const addExpression = () => fireEvent.click(buttonText('add_expression'));

const openDrawer = () => {
    const onChange = jest.fn();
    render(
        <GraphAnalysisContext.Provider value={{graphSpace: 'space', graph: 'graph'}}>
            <ConfigProvider virtual={false} theme={{token: {motion: false}}}>
                <FilterDrawer open onChange={onChange} />
            </ConfigProvider>
        </GraphAnalysisContext.Provider>
    );
    addExpression();
    return onChange;
};

const choose = async (name, value, scope = screen) => {
    const control = scope.getByLabelText(field(name));
    expect(control).toHaveAttribute('role', 'combobox');
    await act(async () => fireEvent.mouseDown(control));
    const option = await screen.findByText(value, {
        selector: '.ant-select-dropdown:not(.ant-select-dropdown-hidden) .ant-select-item-option-content',
    });
    await act(async () => fireEvent.click(option));
};

const switchTarget = type => fireEvent.click(screen.getByLabelText(field(type)));
const apply = async () => {
    await act(async () => fireEvent.click(buttonText('filter')));
};

const expectApplied = (onChange, type, rule) => waitFor(() => {
    expect(onChange.mock.calls).toStrictEqual([[
        {logic: 'and', rules: {vertex: [], edge: [], [type]: [rule]}},
    ]]);
});

const graph = {
    vertices: [
        {id: 'v-on', properties: {enabled: true}},
        {id: 'v-off', properties: {enabled: false}},
        {id: 'v-missing', properties: {}},
    ],
    edges: [
        {id: 'e-on', source: 'v-on', target: 'v-off', properties: {enabled: true}},
        {id: 'e-off', source: 'v-on', target: 'v-off', properties: {enabled: false}},
        {id: 'e-missing', source: 'v-on', target: 'v-off', properties: {}},
    ],
};

test.each([
    ['vertex', 'eq', '=', true, ['v-on']],
    ['vertex', 'neq', '!=', true, ['v-off', 'v-missing']],
    ['edge', 'eq', '=', false, ['e-off']],
    ['edge', 'neq', '!=', false, ['e-on', 'e-missing']],
])('applies a typed %s rule (%s, %s %s)', async (type, rule, operator, value, ids) => {
    const onChange = openDrawer();
    if (type === 'edge') switchTarget(type);

    await choose('property', 'enabled');
    await choose('rule', operator);
    await choose('value', String(value));
    await apply();

    await expectApplied(onChange, type, {
        type, op_type: 'property', property: 'enabled', rule, value, data_type: 'BOOLEAN',
    });
    const {rules, logic} = onChange.mock.calls[0][0];
    const result = filterData(graph, rules, logic);
    expect((type === 'vertex' ? result.vertices : result.edges).map(item => item.id)).toEqual(ids);
});

test.each([
    ['vertex', 'edge'],
    ['edge', 'vertex'],
])('clears a selected %s label rule when switching to %s', async (from, to) => {
    const onChange = openDrawer();
    if (from === 'edge') switchTarget(from);

    await choose('operation_type', field(`${from}_label`));
    await choose('rule', 'contains');
    fireEvent.change(screen.getByPlaceholderText(field('value')), {target: {value: 'old-label'}});
    await apply();
    await expectApplied(onChange, from, {
        type: from, op_type: 'label', rule: 'contains', value: 'old-label', data_type: 'TEXT',
    });
    onChange.mockClear();

    switchTarget(to);
    expect(screen.getByLabelText(field(to))).toBeChecked();
    expect(screen.getByText(field(`${to}_property`))).toBeVisible();
    const property = screen.getByLabelText(field('property'));
    expect(screen.getByPlaceholderText(field('value'))).toHaveValue('');
    expect(screen.queryByText('contains')).not.toBeInTheDocument();

    await apply();
    await waitFor(() => expect(property).toHaveAttribute('aria-invalid', 'true'));
    expect(onChange).not.toHaveBeenCalled();

    await choose('property', 'display_name');
    await choose('rule', '=');
    fireEvent.change(screen.getByPlaceholderText(field('value')), {target: {value: 'new-name'}});
    await apply();
    await expectApplied(onChange, to, {
        type: to, op_type: 'property', property: 'display_name', rule: 'eq', value: 'new-name', data_type: 'TEXT',
    });
});

test('combines every expression using the selected AND or OR logic', async () => {
    const onChange = openDrawer();
    addExpression();
    const expressions = screen.getAllByText(field('delete_expression'), {selector: 'button span'});
    for (const [index, id] of ['v-on', 'v-off'].entries()) {
        const expression = within(expressions[index].closest('form'));
        await choose('operation_type', field('vertex_id'), expression);
        await choose('rule', '=', expression);
        fireEvent.change(expression.getByPlaceholderText(field('value')), {target: {value: id}});
    }

    const expectResult = async (logic, vertexIds) => {
        onChange.mockClear();
        await apply();
        await waitFor(() => expect(onChange).toHaveBeenCalledTimes(1));
        const [selection] = onChange.mock.calls[0];
        expect(selection.rules.vertex).toHaveLength(2);
        const result = filterData(graph, selection.rules, selection.logic);
        expect(result.vertices.map(vertex => vertex.id)).toEqual(vertexIds);
        expect(selection.logic).toBe(logic);
    };

    await expectResult('and', []);
    fireEvent.click(screen.getByLabelText('or'));
    await expectResult('or', ['v-on', 'v-off']);
    fireEvent.click(screen.getByLabelText('and'));
    await expectResult('and', []);
});

test('switches between exact integer and text ID expressions and rejects invalid integers', async () => {
    const onChange = openDrawer();
    await choose('operation_type', field('vertex_id'));
    expect(screen.getByText(field('text_id'))).toBeVisible();
    await choose('id_value_type', field('integer_id'));
    await choose('rule', '=');

    const value = screen.getByPlaceholderText(field('value'));
    fireEvent.change(value, {target: {value: '1.5'}});
    await apply();
    await waitFor(() => expect(value).toHaveAttribute('aria-invalid', 'true'));
    expect(await screen.findByText(field('invalid_integer_id'))).toBeVisible();
    expect(onChange).not.toHaveBeenCalled();

    fireEvent.change(value, {target: {value: '9007199254740993'}});
    await apply();
    await expectApplied(onChange, 'vertex', {
        type: 'vertex', op_type: 'id', data_type: 'INTEGER_ID', rule: 'eq', value: '9007199254740993',
    });
    onChange.mockClear();

    await choose('rule', 'contains');
    fireEvent.change(screen.getByPlaceholderText(field('value')), {target: {value: '-'}});
    await apply();
    await expectApplied(onChange, 'vertex', {
        type: 'vertex', op_type: 'id', data_type: 'INTEGER_ID', rule: 'contains', value: '-',
    });
    onChange.mockClear();

    await choose('id_value_type', field('text_id'));
    expect(screen.getByPlaceholderText(field('value'))).toHaveValue('');
    await choose('rule', 'contains');
    fireEvent.change(screen.getByPlaceholderText(field('value')), {target: {value: '9007199254740993'}});
    await apply();
    await expectApplied(onChange, 'vertex', {
        type: 'vertex', op_type: 'id', data_type: 'TEXT', rule: 'contains', value: '9007199254740993',
    });
    onChange.mockClear();

    await choose('operation_type', field('vertex_property'));
    await choose('property', 'aliases');
    await choose('rule', 'contains');
    fireEvent.change(screen.getByPlaceholderText(field('value')), {target: {value: 'a.b'}});
    await apply();
    await expectApplied(onChange, 'vertex', {
        type: 'vertex', op_type: 'property', property: 'aliases', data_type: 'TEXT', rule: 'contains', value: 'a.b',
    });
});

test('keeps edge ID rules on TEXT without showing the ID value type selector', async () => {
    const onChange = openDrawer();
    switchTarget('edge');
    await choose('operation_type', field('edge_id'));
    expect(screen.queryByLabelText(field('id_value_type'))).not.toBeInTheDocument();
    await choose('rule', '=');
    fireEvent.change(screen.getByPlaceholderText(field('value')), {target: {value: 'e-on'}});
    await apply();
    await expectApplied(onChange, 'edge', {
        type: 'edge', op_type: 'id', data_type: 'TEXT', rule: 'eq', value: 'e-on',
    });
});
