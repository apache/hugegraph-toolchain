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

import {fireEvent, render, screen, waitFor, within} from '@testing-library/react';
import {Form} from 'antd';
import {EditVertexLayer} from './Vertex/EditLayer';
import {EditEdgeLayer} from './Edge/EditLayer';
import RelatePropertyIndex from './common/RelatePropertyIndex';
import * as api from '../../api';

jest.mock('react-i18next', () => ({
    initReactI18next: {type: '3rdParty', init: jest.fn()},
    useTranslation: () => ({t: key => key}),
}));

jest.mock('antd', () => ({
    ...jest.requireActual('antd'),
    Select: ({id, options = [], value, mode, onChange, disabled}) => (
        <select
            id={id}
            multiple={mode === 'multiple'}
            value={value ?? (mode === 'multiple' ? [] : '')}
            disabled={disabled}
            onChange={event => {
                const selected = Array.from(event.target.selectedOptions, option =>
                    options.find(item => String(item.value) === option.value)?.value);
                onChange?.(mode === 'multiple' ? selected : selected[0]);
            }}
        >
            {mode !== 'multiple' && <option value='' />}
            {options.map(option => (
                <option key={option.value} value={option.value} disabled={option.disabled}>
                    {option.label}
                </option>
            ))}
        </select>
    ),
}));

jest.mock('../../components/ColorSelect', () => ({InputColorSelect: () => null}));
jest.mock('../../components/IconSelect', () => ({id, value, onChange}) => (
    <input id={id} value={value ?? ''} onChange={event => onChange?.(event.target.value)} />
));
jest.mock('../../api', () => ({
    manage: {
        getMetaVertex: jest.fn(),
        getMetaEdge: jest.fn(),
        getMetaEdgeList: jest.fn(),
        updateMetaVertex: jest.fn(),
        updateMetaEdge: jest.fn(),
        addMetaVertex: jest.fn(),
        addMetaEdge: jest.fn(),
    },
}));

const propertyList = [
    {label: 'Saved', value: 'saved', data_type: 'TEXT'},
    {label: 'Draft', value: 'draft', data_type: 'TEXT'},
    {label: 'Number', value: 'number', data_type: 'INT'},
];

const scope = 'DEFAULT';
const graph = 'hugegraph';

const byId = id => document.getElementById(id);
const select = (id, value) => fireEvent.change(byId(id), {target: {value}});
const multiSelect = (id, values) => {
    const field = byId(id);
    Array.from(field.options).forEach(option => {
        option.selected = values.includes(option.value);
    });
    fireEvent.change(field);
};

function removeRow(id) {
    fireEvent.click(within(byId(id).closest('.ant-space')).getByRole('button', {name: 'common.action.delete'}));
}

function addInGroup(label) {
    fireEvent.click(within(screen.getByText(label).closest('.ant-form-item')).getByRole('button', {
        name: '+common.action.add',
    }));
}

beforeEach(() => {
    jest.clearAllMocks();
    window.matchMedia = jest.fn(query => ({
        matches: false,
        media: query,
        addListener: jest.fn(),
        removeListener: jest.fn(),
        addEventListener: jest.fn(),
        removeEventListener: jest.fn(),
    }));
    api.manage.getMetaEdgeList.mockResolvedValue({status: 200, data: {records: []}});
});

test.each([false, true])('submits the exact draft index type after removing another row (edit=%s)', async isEdit => {
    const onFinish = jest.fn();
    const list = isEdit ? 'append_property_indexes' : 'property_indexes';
    render(
        <Form onFinish={onFinish}>
            <RelatePropertyIndex
                propertyList={propertyList}
                selectedPropertyList={propertyList}
                exist={[]}
                isEdit={isEdit}
            />
            <button type='submit'>Save indexes</button>
        </Form>
    );

    fireEvent.click(screen.getByRole('button', {name: '+common.action.add'}));
    fireEvent.click(screen.getByRole('button', {name: '+common.action.add'}));
    fireEvent.change(byId(`${list}_0_name`), {target: {value: 'text_idx'}});
    select(`${list}_0_type`, 'SEARCH');
    multiSelect(`${list}_0_fields`, ['saved']);
    fireEvent.change(byId(`${list}_1_name`), {target: {value: 'range_idx'}});
    select(`${list}_1_type`, 'RANGE');
    multiSelect(`${list}_1_fields`, ['number']);

    removeRow(`${list}_0_name`);
    expect(Array.from(byId(`${list}_0_fields`).options, option => option.value)).toEqual(['number']);
    fireEvent.click(screen.getByRole('button', {name: 'Save indexes'}));
    await waitFor(() => expect(onFinish).toHaveBeenCalledWith(expect.objectContaining({
        [list]: [{name: 'range_idx', type: 'RANGE', fields: ['number']}],
    })));
});

test.each(['vertex', 'edge'])('appending to a %s blocks an empty index and saves after selecting a field', async kind => {
    const detail = {
        name: 'existing',
        properties: [{name: 'saved', nullable: false}, {name: 'number', nullable: false}],
        property_indexes: [],
        style: {display_fields: ['saved'], icon: 'person'},
        open_label_index: false,
        ...(kind === 'vertex' ? {id_strategy: 'AUTOMATIC', primary_keys: []} : {
            edgelabel_type: 'NORMAL', link_multi_times: false,
            source_label: 'person', target_label: 'person',
        }),
    };
    const isVertex = kind === 'vertex';
    const get = isVertex ? api.manage.getMetaVertex : api.manage.getMetaEdge;
    const update = isVertex ? api.manage.updateMetaVertex : api.manage.updateMetaEdge;
    get.mockResolvedValue({status: 200, data: detail});
    update.mockResolvedValue({status: 200});
    const Layer = isVertex ? EditVertexLayer : EditEdgeLayer;
    render(<Layer
        visible graphspace={scope} graph={graph} name='existing' propertyList={propertyList}
        vertexList={[{label: 'Person', value: 'person'}]} onCancle={jest.fn()} refresh={jest.fn()}
    />);

    await waitFor(() => expect(byId('style_display_fields')).toHaveValue(['saved']));
    addInGroup('schema.col.properties');
    addInGroup('schema.col.properties');
    select('append_properties_1_name', 'draft');
    expect(Array.from(byId('style_display_fields').options, option => option.value)).toContain('draft');
    multiSelect('style_display_fields', ['saved', 'draft']);
    addInGroup('schema.col.property_indexes');
    fireEvent.change(byId('append_property_indexes_0_name'), {target: {value: 'draft_idx'}});
    select('append_property_indexes_0_type', 'SECONDARY');
    multiSelect('append_property_indexes_0_fields', ['saved', 'draft']);
    addInGroup('schema.col.property_indexes');
    fireEvent.change(byId('append_property_indexes_1_name'), {target: {value: 'required_idx'}});
    select('append_property_indexes_1_type', 'SECONDARY');
    multiSelect('append_property_indexes_1_fields', [isVertex ? 'draft' : 'saved']);
    removeRow('append_properties_1_name');
    removeRow('append_properties_0_name');
    if (!isVertex) {
        select('append_property_indexes_1_type', 'RANGE');
    }

    expect(Array.from(byId('style_display_fields').options, option => option.value)).not.toContain('draft');
    expect(byId('style_display_fields')).toHaveValue(['saved']);
    const fields = byId('append_property_indexes_1_fields');
    expect(fields).toHaveValue([]);
    fireEvent.click(screen.getByRole('button', {name: 'OK'}));
    await waitFor(() => expect(fields.closest('.ant-form-item')).toHaveClass('ant-form-item-has-error'));
    expect(update).not.toHaveBeenCalled();

    const replacement = 'number';
    multiSelect('append_property_indexes_1_fields', [replacement]);
    fireEvent.click(screen.getByRole('button', {name: 'OK'}));
    await waitFor(() => expect(update.mock.calls[0]?.slice(0, 4)).toEqual([scope, graph, 'existing', expect.objectContaining({
        append_properties: [],
        append_property_indexes: [
            {name: 'draft_idx', type: 'SECONDARY', fields: ['saved']},
            {name: 'required_idx', type: isVertex ? 'SECONDARY' : 'RANGE', fields: [replacement]},
        ],
        style: expect.objectContaining({display_fields: ['saved']}),
    })]));
});

test.each(['vertex', 'edge'])('editing a %s preserves saved nullable display fields', async kind => {
    const isVertex = kind === 'vertex';
    const keys = isVertex ? 'primary_keys' : 'sort_keys';
    const displayFields = ['~id', 'saved', 'number'];
    const detail = {
        name: 'existing',
        properties: [{name: 'saved', nullable: true}, {name: 'number', nullable: false}],
        property_indexes: [],
        style: {display_fields: displayFields, icon: 'person'},
        open_label_index: false,
        [keys]: ['number'],
        ...(isVertex ? {id_strategy: 'PRIMARY_KEY'} : {
            edgelabel_type: 'NORMAL', link_multi_times: true,
            source_label: 'person', target_label: 'person',
        }),
    };
    const get = isVertex ? api.manage.getMetaVertex : api.manage.getMetaEdge;
    const update = isVertex ? api.manage.updateMetaVertex : api.manage.updateMetaEdge;
    get.mockResolvedValue({status: 200, data: detail});
    update.mockResolvedValue({status: 200});
    const Layer = isVertex ? EditVertexLayer : EditEdgeLayer;
    render(<Layer
        visible graphspace={scope} graph={graph} name='existing' propertyList={propertyList}
        vertexList={[{label: 'Person', value: 'person'}]} onCancle={jest.fn()} refresh={jest.fn()}
    />);

    await waitFor(() => expect(byId(keys)).toHaveValue(['number']));
    addInGroup('schema.col.properties');
    select('append_properties_0_name', 'draft');
    select('append_properties_0_nullable', 'true');
    expect(byId(keys)).toBeDisabled();
    expect(byId(keys)).toHaveValue(['number']);
    fireEvent.click(screen.getByRole('button', {name: 'OK'}));

    await waitFor(() => expect(update.mock.calls[0]?.slice(0, 4)).toEqual([scope, graph, 'existing',
        expect.objectContaining({
            append_properties: [{name: 'draft', nullable: true}],
            style: expect.objectContaining({display_fields: displayFields}),
        }),
    ]));
    expect(update.mock.calls[0][3]).not.toHaveProperty(keys);
});

test.each([
    ['vertex', 'deleted'],
    ['edge', 'deleted'],
    ['vertex', 'nullable'],
    ['edge', 'nullable'],
])('creating a %s removes %s display and key entries from the payload', async (kind, change) => {
    const isVertex = kind === 'vertex';
    const add = isVertex ? api.manage.addMetaVertex : api.manage.addMetaEdge;
    add.mockResolvedValue({status: 200});
    const Layer = isVertex ? EditVertexLayer : EditEdgeLayer;
    const keys = isVertex ? 'primary_keys' : 'sort_keys';
    render(<Layer
        visible graphspace={scope} graph={graph} propertyList={propertyList}
        vertexList={[{label: 'Person', value: 'person'}]} onCancle={jest.fn()} refresh={jest.fn()}
    />);

    fireEvent.change(byId('name'), {target: {value: 'new_type'}});
    if (isVertex) {
        fireEvent.change(byId('style_icon'), {target: {value: 'person'}});
    } else {
        select('source_label', 'person');
        select('target_label', 'person');
        fireEvent.click(byId('link_multi_times'));
    }
    addInGroup('schema.col.properties');
    addInGroup('schema.col.properties');
    select('properties_0_name', 'saved');
    select('properties_0_nullable', 'false');
    select('properties_1_name', 'draft');
    select('properties_1_nullable', 'false');
    addInGroup('schema.col.properties');
    select('properties_2_name', 'number');
    select('properties_2_nullable', 'false');
    multiSelect(keys, ['saved', 'draft']);
    multiSelect('style_display_fields', ['~id', 'saved', 'draft']);
    addInGroup('schema.col.property_indexes');
    fireEvent.change(byId('property_indexes_0_name'), {target: {value: 'draft_idx'}});
    select('property_indexes_0_type', 'SECONDARY');
    multiSelect('property_indexes_0_fields', isVertex ? ['number'] : ['saved', 'draft']);

    const properties = [{name: 'saved', nullable: false}];
    const indexFields = isVertex ? ['number'] : ['saved'];
    if (change === 'nullable') {
        select('properties_1_nullable', 'true');
        properties.push({name: 'draft', nullable: true});
        if (!isVertex) {
            indexFields.push('draft');
        }
    } else {
        removeRow('properties_1_name');
    }
    properties.push({name: 'number', nullable: false});

    expect(byId(keys)).toHaveValue(['saved']);
    expect(byId('style_display_fields')).toHaveValue(['saved', '~id']);
    expect(byId('property_indexes_0_fields')).toHaveValue(indexFields);
    fireEvent.click(screen.getByRole('button', {name: 'OK'}));
    await waitFor(() => expect(add.mock.calls[0]?.slice(0, 3)).toEqual([scope, graph, expect.objectContaining({
        [keys]: ['saved'],
        properties,
        property_indexes: [{name: 'draft_idx', type: 'SECONDARY', fields: indexFields}],
        style: expect.objectContaining({display_fields: ['saved', '~id']}),
    })]));
});
