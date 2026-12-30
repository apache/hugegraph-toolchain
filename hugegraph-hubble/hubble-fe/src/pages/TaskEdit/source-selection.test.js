/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

import {ConfigProvider, message} from 'antd';
import {act, fireEvent, render, screen, within} from '@testing-library/react';
import {MemoryRouter} from 'react-router-dom';
import {manage} from '../../api';
import TaskEdit from './index';

jest.mock('../../api', () => ({manage: {
    getDatasourceList: jest.fn(),
    getGraphList: jest.fn(),
    getGraphView: jest.fn(),
    getTaskNameExists: jest.fn(),
    getDatasource: jest.fn(),
    getGraphSpace: jest.fn(),
    getDatasourceSchema: jest.fn(),
    getMetaVertexList: jest.fn(),
    getMetaEdgeList: jest.fn(),
    addTask: jest.fn(),
}}));
jest.mock('../../utils/config', () => ({isPdEnabled: () => false}));
jest.mock('../../i18n', () => ({t: key => key}));
jest.mock('react-i18next', () => ({useTranslation: () => ({t: key => key})}));

const fileA = {datasource_id: 9, datasource_name: 'A.csv', datasource_config: {type: 'FILE', path: 'A.csv'}};
const fileB = {datasource_id: 10, datasource_name: 'B.csv', datasource_config: {type: 'FILE', path: 'B.csv'}};
const ok = data => ({status: 200, data});
const selection = {selector: '.ant-select-content'};

beforeAll(() => {
    window.matchMedia = window.matchMedia || (() => ({
        matches: false,
        addListener: jest.fn(),
        removeListener: jest.fn(),
    }));
});

beforeEach(() => {
    jest.resetAllMocks();
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT', graph: 'people',
    }));
    manage.getDatasourceList.mockResolvedValue(ok({records: [fileA, fileB], total: 2}));
    manage.getGraphList.mockResolvedValue(ok({records: [{name: 'people'}, {name: 'other'}]}));
    manage.getGraphView.mockResolvedValue(ok({vertices: [{name: 'person'}], edges: []}));
    manage.getTaskNameExists.mockResolvedValue(ok({exists: false}));
    manage.getGraphSpace.mockResolvedValue(ok({storage_percent: 0.1}));
    manage.getDatasource.mockImplementation(async id => ok(id === '9' ? fileA : fileB));
    manage.getDatasourceSchema.mockImplementation(async id => ok(id === '9' ? ['name'] : ['code']));
    manage.getMetaVertexList.mockResolvedValue(ok({records: [{
        name: 'person', id_strategy: 'AUTOMATIC', properties: [{name: 'name'}, {name: 'code'}],
    }]}));
    manage.getMetaEdgeList.mockResolvedValue(ok({records: [{name: 'knows', properties: []}]}));
    manage.addTask.mockResolvedValue(ok({task_id: 7}));
    jest.spyOn(message, 'success').mockImplementation(() => undefined);
});

afterEach(() => jest.restoreAllMocks());

const start = async () => {
    render(
        <MemoryRouter>
            <ConfigProvider theme={{zeroRuntime: true}}>
                <TaskEdit />
            </ConfigProvider>
        </MemoryRouter>
    );
    await screen.findByText('A.csv', selection);
    await screen.findByText('people', selection);
    fireEvent.change(screen.getByPlaceholderText('task.edit.name_placeholder'), {target: {value: 'draft_task'}});
};

const choose = async (id, text) => {
    const input = document.getElementById(id);
    fireEvent.mouseDown(input);
    const dropdown = document.getElementById(input.getAttribute('aria-controls')).closest('.ant-select-dropdown');
    const option = within(dropdown).getByText(text, {selector: '.ant-select-item-option-content'});
    await act(async () => fireEvent.click(option));
};

const button = (step, action) => within(document.getElementById(step + '_form'))
    .getByText('common.action.' + action).closest('button');

const click = async (step, action) => {
    const control = button(step, action);
    expect(control).toBeVisible();
    expect(control).toBeEnabled();
    await act(async () => fireEvent.click(control));
};

const selectField = async name => {
    const field = await screen.findByText(name);
    fireEvent.click(field.closest('.ant-tree-treenode').querySelector('.ant-tree-checkbox'));
    fireEvent.click(screen.getByLabelText('task.edit.select_source_fields'));
    await click('field', 'next');
};

const mapVertex = async () => {
    fireEvent.click(screen.getByText('task.edit.add_vertex_mapping'));
    await choose('vertex_form_label', 'person');
    fireEvent.click(screen.getByText('task.edit.auto_match'));
    await click('vertex', 'confirm');
    expect(button('mapping', 'next')).toBeEnabled();
};

it('keeps a mapping on Back and Next but requires a new one for a replacement file', async () => {
    await start();
    await click('base', 'next');
    await selectField('name');
    await mapVertex();
    await click('mapping', 'next');
    await click('schedule', 'back');
    await click('mapping', 'back');
    await click('field', 'back');
    await click('base', 'next');
    await click('field', 'next');
    expect(button('mapping', 'next')).toBeEnabled();

    await click('mapping', 'back');
    await click('field', 'back');
    await choose('base_form_datasource_id', 'B.csv');
    await click('base', 'next');
    await selectField('code');
    expect(button('mapping', 'next')).toBeDisabled();
    expect(screen.queryByText('common.action.edit')).not.toBeInTheDocument();

    await mapVertex();
    await click('mapping', 'next');
    await click('schedule', 'confirm');
    expect(manage.addTask).toHaveBeenCalledTimes(1);
    expect(JSON.parse(manage.addTask.mock.calls[0][0])).toMatchObject({
        task_name: 'draft_task',
        datasource_id: 10,
        ingestion_option: {graphspace: 'DEFAULT', graph: 'people'},
        task_schedule_type: 'ONCE', task_load_type: 'FULL', task_schedule_status: 'ENABLE',
        ingestion_mapping: {structs: [{
            input: {path: 'B.csv', header: ['code']},
            vertices: [{label: 'person', field_mapping: {code: 'code'}, selected: ['code']}],
            edges: [],
        }]},
    });
}, 10000);

it('drops only mappings referencing removed fields, then resets mappings for a new graph', async () => {
    manage.getDatasourceSchema.mockResolvedValue(ok(['name', 'code']));
    await start();
    await click('base', 'next');
    await selectField('name');
    await mapVertex();
    await click('mapping', 'back');
    await selectField('code');
    expect(button('mapping', 'next')).toBeEnabled();

    fireEvent.click(screen.getByText('task.edit.add_edge_mapping'));
    await choose('edge_form_label', 'knows');
    await choose('edge_form_source', 'name');
    await choose('edge_form_target', 'code');
    await click('edge', 'confirm');
    expect(screen.getAllByText('common.action.edit')).toHaveLength(2);
    await click('mapping', 'back');
    const code = within(document.getElementById('field_form')).getByTitle('code');
    fireEvent.click(within(code).getByRole('button'));
    await click('field', 'next');
    expect(screen.getAllByText('common.action.edit')).toHaveLength(1);
    expect(screen.getByText('task.edit.mapping_name: person')).toBeVisible();

    await click('mapping', 'back');
    await click('field', 'back');
    await choose('base_form_ingestion_option_graph', 'other');
    await click('base', 'next');
    await click('field', 'next');
    expect(button('mapping', 'next')).toBeDisabled();
    expect(manage.getDatasourceSchema).toHaveBeenCalledTimes(1);
}, 10000);

it('ignores a successful file A response after selecting B', async () => {
    let resolveA;
    manage.getDatasource.mockReturnValueOnce(new Promise(resolve => {
        resolveA = resolve;
    }));
    await start();
    await click('base', 'next');
    expect(manage.getDatasource).toHaveBeenCalledWith('9');
    await choose('base_form_datasource_id', 'B.csv');
    await act(async () => resolveA(ok(fileA)));
    expect(manage.getDatasourceSchema).not.toHaveBeenCalled();
    expect(screen.getByText('B.csv', selection)).toBeVisible();
    await click('base', 'next');
    expect(manage.getDatasourceSchema).toHaveBeenCalledWith('10');
});

it('retries with the current selection after an unsuccessful request', async () => {
    manage.getDatasource.mockResolvedValueOnce({status: 503});
    await start();
    await click('base', 'next');
    await choose('base_form_datasource_id', 'B.csv');
    fireEvent.change(screen.getByPlaceholderText('task.edit.name_placeholder'), {target: {value: 'new_name'}});
    await act(async () => fireEvent.click(screen.getByText('task.edit.retry_context')));
    expect(manage.getTaskNameExists).toHaveBeenLastCalledWith(
        {name: 'new_name', graphspace: 'DEFAULT', graph: 'people'},
        {suppressBusinessErrorToast: true}
    );
    expect(manage.getDatasource).toHaveBeenLastCalledWith('10');
    expect(manage.getDatasourceSchema).toHaveBeenCalledWith('10');
});

it.each(['pending', 'accepted'])('blocks a %s file disqualified by a late refresh', async state => {
    let refresh;
    let detail;
    manage.getDatasourceList
        .mockResolvedValueOnce(ok({records: [fileA, fileB], total: 2}))
        .mockReturnValueOnce(new Promise(resolve => {
            refresh = resolve;
        }));
    manage.getDatasource
        .mockResolvedValueOnce(ok({...fileA, datasource_config: {type: 'HDFS'}}))
        .mockReturnValueOnce(new Promise(resolve => {
            detail = resolve;
        }));
    await start();
    await click('base', 'next');
    expect(manage.getDatasourceList).toHaveBeenCalledTimes(2);
    await choose('base_form_datasource_id', 'B.csv');
    await click('base', 'next');
    expect(manage.getDatasource).toHaveBeenLastCalledWith('10');
    if (state === 'accepted') {
        await act(async () => detail(ok(fileB)));
        await selectField('code');
        await mapVertex();
        await click('mapping', 'next');
    }
    await act(async () => refresh(ok({
        records: [{...fileB, datasource_config: {type: 'HDFS'}}], total: 2,
    })));
    if (state === 'pending') {
        await act(async () => detail(ok(fileB)));
        expect(manage.getDatasourceSchema).not.toHaveBeenCalled();
    }
    else {
        await click('schedule', 'confirm');
        expect(manage.addTask).not.toHaveBeenCalled();
        expect(screen.getByText('task.edit.unsupported_datasource_failed')).toBeVisible();
    }
    expect(screen.queryByText('B.csv', selection)).not.toBeInTheDocument();
    expect(button('base', 'next')).toBeVisible();
});
