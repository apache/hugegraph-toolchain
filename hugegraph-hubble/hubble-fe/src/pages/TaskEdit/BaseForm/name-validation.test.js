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
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import {Form} from 'antd';
import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {MemoryRouter} from 'react-router-dom';
import BaseForm from './index';
import * as api from '../../../api';
import {isPdEnabled} from '../../../utils/config';

jest.mock('../../../api', () => ({
    manage: {
        getDatasourceList: jest.fn(),
        getGraphList: jest.fn(),
        getGraphView: jest.fn(),
        getTaskList: jest.fn(),
        getTaskNameExists: jest.fn(),
    },
}));
jest.mock('../../../utils/config', () => ({isPdEnabled: jest.fn()}));
jest.mock('../../../i18n', () => ({
    t: key => key,
}));
jest.mock('react-i18next', () => ({
    useTranslation: () => ({t: key => key}),
}));

beforeAll(() => {
    window.matchMedia = window.matchMedia || (() => ({
        matches: false,
        addListener: jest.fn(),
        removeListener: jest.fn(),
    }));
});

beforeEach(() => {
    jest.clearAllMocks();
    localStorage.clear();
    sessionStorage.clear();
    isPdEnabled.mockReturnValue(false);
    api.manage.getGraphView.mockResolvedValue({
        status: 200, data: {vertices: [{name: 'person'}], edges: []},
    });
    api.manage.getDatasourceList.mockResolvedValue({
        status: 200,
        data: {records: [{datasource_id: '9', datasource_name: 'fixture.csv', datasource_config: {type: 'FILE'}}]},
    });
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'hugegraph',
            schemaview: {vertices: [{name: 'person'}], edges: []},
        }]},
    });
    api.manage.getTaskList.mockResolvedValue({status: 200, data: {total: 0}});
    api.manage.getTaskNameExists.mockResolvedValue({status: 200, data: {exists: false}});
});

const renderForm = onFormFinish => render(
    <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
        <Form.Provider onFormFinish={onFormFinish}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </Form.Provider>
    </MemoryRouter>
);

const selectGraph = async graph => {
    fireEvent.mouseDown(document.querySelector('#base_form_ingestion_option_graph'));
    fireEvent.click(await screen.findByText(graph, {
        selector: '.ant-select-item-option-content',
    }));
};

it('does not use a matching task from another graph to reject the selected graph', async () => {
    api.manage.getTaskList.mockResolvedValue({
        status: 200,
        data: {records: [{task_name: 'existing_task', ingestion_option: {graph: 'other'}}]},
    });
    renderForm(jest.fn());
    await screen.findByText('fixture.csv', {selector: '.ant-select-content'});

    const input = screen.getByPlaceholderText('task.edit.name_placeholder');
    fireEvent.change(input, {target: {value: 'existing_task'}});
    await act(async () => fireEvent.blur(input));
    expect(api.manage.getTaskNameExists).not.toHaveBeenCalled();
    await selectGraph('hugegraph');

    await waitFor(() => expect(api.manage.getTaskNameExists).toHaveBeenCalledWith({
        graphspace: 'DEFAULT', graph: 'hugegraph', name: 'existing_task',
    }, {suppressBusinessErrorToast: true}));
    expect(api.manage.getTaskList).not.toHaveBeenCalled();
    expect(screen.queryByText('task.edit.duplicate_name')).not.toBeInTheDocument();
});

it('shows only the required error and skips duplicate lookup for an empty name', async () => {
    renderForm(jest.fn());

    fireEvent.click(screen.getByRole('button', {name: 'common.action.next'}));

    const nameItem = screen.getByPlaceholderText('task.edit.name_placeholder')
        .closest('.ant-form-item');
    await waitFor(() => expect(nameItem).toHaveTextContent('common.validation.required'));
    expect(nameItem).not.toHaveTextContent('task.edit.name_rule');
    expect(nameItem).not.toHaveTextContent('task.edit.duplicate_name');
    expect(api.manage.getTaskList).not.toHaveBeenCalled();
    expect(api.manage.getTaskNameExists).not.toHaveBeenCalled();
});

it('keeps the duplicate-name error for the selected graph', async () => {
    api.manage.getTaskNameExists.mockResolvedValue({status: 200, data: {exists: true}});
    renderForm(jest.fn());
    await screen.findByText('fixture.csv', {selector: '.ant-select-content'});
    await selectGraph('hugegraph');

    const input = screen.getByPlaceholderText('task.edit.name_placeholder');
    fireEvent.change(input, {target: {value: 'existing_task'}});
    fireEvent.blur(input);

    expect(await screen.findByText('task.edit.duplicate_name')).toBeInTheDocument();
    expect(api.manage.getTaskNameExists).toHaveBeenCalledWith({
        graphspace: 'DEFAULT', graph: 'hugegraph', name: 'existing_task',
    }, {suppressBusinessErrorToast: true});
});

it('rechecks a name entered before automatic graph selection', async () => {
    localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT', graph: 'hugegraph',
    }));
    let loadGraphs;
    api.manage.getGraphList.mockImplementationOnce(() => new Promise(resolve => {
        loadGraphs = resolve;
    }));
    api.manage.getTaskNameExists.mockResolvedValue({status: 200, data: {exists: true}});
    renderForm(jest.fn());
    await waitFor(() => expect(loadGraphs).toBeDefined());

    const input = screen.getByPlaceholderText('task.edit.name_placeholder');
    fireEvent.change(input, {target: {value: 'existing_task'}});
    await act(async () => fireEvent.blur(input));
    expect(api.manage.getTaskNameExists).not.toHaveBeenCalled();

    await act(async () => loadGraphs({status: 200, data: {records: [{name: 'hugegraph'}]}}));
    expect(await screen.findByText('task.edit.duplicate_name')).toBeInTheDocument();
});

it('rechecks the name on graph change and ignores a late duplicate response', async () => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200, data: {records: [{name: 'hugegraph'}, {name: 'other'}]},
    });
    let resolve;
    api.manage.getTaskNameExists.mockImplementationOnce(() => new Promise(done => {
        resolve = done;
    }));
    renderForm(jest.fn());
    await screen.findByText('fixture.csv', {selector: '.ant-select-content'});
    await selectGraph('hugegraph');

    const input = screen.getByPlaceholderText('task.edit.name_placeholder');
    fireEvent.change(input, {target: {value: 'existing_task'}});
    fireEvent.blur(input);
    await waitFor(() => expect(api.manage.getTaskNameExists).toHaveBeenCalledTimes(1));
    await selectGraph('other');
    await waitFor(() => expect(api.manage.getTaskNameExists).toHaveBeenLastCalledWith({
        graphspace: 'DEFAULT', graph: 'other', name: 'existing_task',
    }, {suppressBusinessErrorToast: true}));

    await act(async () => resolve({status: 200, data: {exists: true}}));
    expect(screen.queryByText('task.edit.duplicate_name')).not.toBeInTheDocument();
});

it('submits the first step when a legal new task name and required options are set', async () => {
    const onFormFinish = jest.fn();
    renderForm(onFormFinish);

    await screen.findByText('fixture.csv', {selector: '.ant-select-content'});
    await selectGraph('hugegraph');
    fireEvent.change(screen.getByPlaceholderText('task.edit.name_placeholder'), {
        target: {value: 'new_task'},
    });
    fireEvent.click(screen.getByRole('button', {name: 'common.action.next'}));

    await waitFor(() => expect(onFormFinish).toHaveBeenCalledWith(
        'base_form',
        expect.objectContaining({
            values: expect.objectContaining({task_name: 'new_task'}),
        })
    ));
});
