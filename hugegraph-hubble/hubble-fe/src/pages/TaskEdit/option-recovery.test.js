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

import {ConfigProvider, Modal, message} from 'antd';
import {act, fireEvent, render as rtlRender, screen, waitFor, within} from '@testing-library/react';
import {MemoryRouter} from 'react-router-dom';
import BaseForm, {RejectedDatasourceContext} from './BaseForm';
import FieldForm from './FieldForm';
import * as api from '../../api';
import {isPdEnabled} from '../../utils/config';

jest.mock('../../api', () => ({
    manage: {
        getDatasourceList: jest.fn(),
        getGraphList: jest.fn(),
        getGraphView: jest.fn(),
        getGraphSpaceList: jest.fn(),
        getTaskNameExists: jest.fn(),
        getDatasourceSchema: jest.fn(),
        loadSampleGraph: jest.fn(),
    },
}));

jest.mock('../../utils/config', () => ({isPdEnabled: jest.fn()}));
jest.mock('../../utils/rules', () => ({
    required: () => ({}),
    isNoramlName: () => ({}),
}));

jest.mock('react-i18next', () => ({
    useTranslation: () => ({t: key => ({
        'task.edit.load_datasources_failed': 'Could not load data sources.',
        'task.edit.retry_datasources': 'Retry data sources',
        'task.edit.load_fields_failed': 'Could not load source fields.',
        'task.edit.retry_fields': 'Retry source fields',
        'task.edit.demo_title': 'Target graph, schema, and demo data',
        'task.edit.demo_target': 'Selected target: DEFAULT / empty_graph',
        'task.edit.demo_choose_graph': 'Choose a target graph first.',
        'task.edit.demo_failed': 'Could not prepare the demo.',
        'task.edit.retry_demo': 'Retry demo',
        'task.edit.prepare_schema_first': 'Prepare schema first',
        'graph.menu.load_hlm_sample': 'Build Red Chamber Demo',
        'graph.menu.load_loader_sample': 'Build People & Software Demo',
        'graph.sample.hlm_title': 'Build Red Chamber demo?',
        'graph.sample.hlm_description': 'Add its schema and data.',
        'graph.sample.confirm': 'Import example',
        'graph.sample.success': 'Demo ready',
        'graph.sample.failed': 'Demo import failed.',
        'common.action.cancel': 'Cancel',
    })[key] || key}),
}));

// Keep real controls and role queries without making jsdom match Ant Design's
// generated styles on every computed style read.
const withTestTheme = ui => (
    <ConfigProvider theme={{zeroRuntime: true}}>{ui}</ConfigProvider>
);
// Keep the provider on rerender so a rejection refresh updates the same draft.
const FormTheme = ({children}) => withTestTheme(children);
const render = ui => rtlRender(ui, {wrapper: FormTheme});

beforeAll(() => {
    // Modal.confirm renders outside the form's provider.
    ConfigProvider.config({holderRender: withTestTheme});
    window.matchMedia = window.matchMedia || (() => ({
        matches: false,
        addListener: jest.fn(),
        removeListener: jest.fn(),
    }));
});

afterAll(() => {
    ConfigProvider.config({holderRender: undefined});
});

beforeEach(() => {
    jest.resetAllMocks();
    window.localStorage.clear();
    window.sessionStorage.clear();
    isPdEnabled.mockReturnValue(false);
    api.manage.getGraphView.mockResolvedValue({status: 200, data: {vertices: [], edges: []}});
    api.manage.getGraphList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getTaskNameExists.mockResolvedValue({status: 200, data: {exists: false}});
    jest.spyOn(message, 'success').mockImplementation(() => undefined);
});

afterEach(async () => {
    await act(async () => {
        Modal.destroyAll();
        await new Promise(resolve => setTimeout(resolve, 0));
    });
    await waitFor(() => expect(screen.queryAllByRole('dialog')).toHaveLength(0));
});

const deferred = () => {
    let resolve;
    const promise = new Promise(done => {
        resolve = done;
    });
    return {promise, resolve};
};

it('defaults a new task to the current graph when it is still eligible', async () => {
    window.localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT',
        graph: 'current_graph',
    }));
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'current_graph',
            nickname: 'Current graph',
            schemaview: {vertices: [{name: 'person'}], edges: []},
        }]},
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('Current graph', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
});

it('prepares an empty target graph with the named people-and-software demo', async () => {
    window.localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT',
        graph: 'empty_graph',
    }));
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'empty_graph',
            nickname: 'Empty graph',
            schemaview: {vertices: [], edges: []},
        }]},
    });
    api.manage.loadSampleGraph.mockResolvedValue({
        status: 200,
        data: {vertices: 8, edges: 6},
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('Empty graph', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
    const prepare = screen.getByRole('button', {name: 'Build People & Software Demo'});
    await waitFor(() => expect(prepare).toBeEnabled());
    await act(async () => {
        fireEvent.click(prepare);
        // Static Modal.confirm mounts a separate React root on the next task.
        await new Promise(resolve => setTimeout(resolve, 0));
    });
    const confirm = within(screen.getByRole('dialog'))
        .getByRole('button', {name: 'Import example'});
    await act(async () => fireEvent.click(confirm));

    await waitFor(() => expect(api.manage.loadSampleGraph).toHaveBeenCalledWith(
        'DEFAULT',
        'empty_graph',
        'loader',
        {suppressBusinessErrorToast: true}
    ));
});

it('keeps demo preparation failure visible and lets the user retry', async () => {
    window.localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT',
        graph: 'empty_graph',
    }));
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'empty_graph',
            schemaview: {vertices: [], edges: []},
        }]},
    });
    api.manage.loadSampleGraph
        .mockRejectedValueOnce(new Error('schema conflict'))
        .mockResolvedValueOnce({status: 200, data: {vertices: 14, edges: 15}});

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    await screen.findByText('empty_graph', {selector: '.ant-select-content'});
    const prepare = screen.getByRole('button', {name: 'Build Red Chamber Demo'});
    await waitFor(() => expect(prepare).toBeEnabled());
    await act(async () => {
        fireEvent.click(prepare);
        // Static Modal.confirm mounts a separate React root on the next task.
        await new Promise(resolve => setTimeout(resolve, 0));
    });
    const confirm = within(screen.getByRole('dialog'))
        .getByRole('button', {name: 'Import example'});
    await act(async () => fireEvent.click(confirm));

    expect(await screen.findByText('schema conflict')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'Retry demo'}));
    await waitFor(() => expect(api.manage.loadSampleGraph).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText('schema conflict'))
        .not.toBeInTheDocument());
});

// Multi-step real AntD flows need a bounded CI budget; waitFor deadlines stay unchanged.
it('does not let an old graph-space demo response prepare a same-named graph', async () => {
    isPdEnabled.mockReturnValue(true);
    window.localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'SPACE_A',
        graph: 'shared_name',
    }));
    const demo = deferred();
    api.manage.getDatasourceList.mockResolvedValue({
        status: 200,
        data: {records: [{datasource_id: '9', datasource_name: 'fixture.csv', datasource_config: {type: 'FILE'}}]},
    });
    api.manage.getGraphSpaceList.mockResolvedValue({
        status: 200,
        data: {records: [{name: 'SPACE_A'}, {name: 'SPACE_B'}]},
    });
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'shared_name',
            schemaview: {vertices: [], edges: []},
        }]},
    });
    api.manage.loadSampleGraph.mockReturnValue(demo.promise);

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    await screen.findByText('shared_name', {selector: '.ant-select-content'});
    const prepare = screen.getByRole('button', {name: 'Build Red Chamber Demo'});
    await waitFor(() => expect(prepare).toBeEnabled());
    await act(async () => {
        fireEvent.click(prepare);
        // Static Modal.confirm mounts a separate React root on the next task.
        await new Promise(resolve => setTimeout(resolve, 0));
    });
    const confirm = within(screen.getByRole('dialog'))
        .getByRole('button', {name: 'Import example'});
    fireEvent.click(confirm);
    await waitFor(() => expect(api.manage.loadSampleGraph).toHaveBeenCalled());

    const graphspaceSelect = document.querySelector(
        '#base_form_ingestion_option_graphspace'
    );
    fireEvent.mouseDown(graphspaceSelect);
    fireEvent.click(await screen.findByText('SPACE_B', {
        selector: '.ant-select-item-option-content',
    }));
    await waitFor(() => expect(api.manage.getGraphList)
        .toHaveBeenCalledWith('SPACE_B', {page_size: -1}));
    const graphSelect = document.querySelector('#base_form_ingestion_option_graph');
    fireEvent.mouseDown(graphSelect);
    fireEvent.click(await screen.findByText('shared_name', {
        selector: '.ant-select-item-option-content',
    }));

    await act(async () => demo.resolve({
        status: 200,
        data: {vertices: 14, edges: 15},
    }));
    await act(async () => {
        fireEvent.click(screen.getByRole('button', {name: 'common.action.next'}));
    });

    expect(await screen.findByText('Prepare schema first')).toBeInTheDocument();
}, 10000);

it('does not publish stale demo state after the form unmounts', async () => {
    window.localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT',
        graph: 'empty_graph',
    }));
    const demo = deferred();
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'empty_graph',
            schemaview: {vertices: [], edges: []},
        }]},
    });
    api.manage.loadSampleGraph.mockReturnValue(demo.promise);

    const {unmount} = render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    await screen.findByText('empty_graph', {selector: '.ant-select-content'});
    const prepare = screen.getByRole('button', {name: 'Build Red Chamber Demo'});
    await waitFor(() => expect(prepare).toBeEnabled());
    await act(async () => {
        fireEvent.click(prepare);
        // Static Modal.confirm mounts a separate React root on the next task.
        await new Promise(resolve => setTimeout(resolve, 0));
    });
    const confirm = within(screen.getByRole('dialog'))
        .getByRole('button', {name: 'Import example'});
    fireEvent.click(confirm);
    await waitFor(() => expect(api.manage.loadSampleGraph).toHaveBeenCalled());
    unmount();
    await act(async () => demo.resolve({
        status: 200,
        data: {vertices: 14, edges: 15},
    }));

    expect(message.success).not.toHaveBeenCalled();
});

it('uses the graph name when the backend returns an empty alias', async () => {
    window.localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT',
        graph: 'current_graph',
    }));
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'current_graph',
            nickname: '',
            schemaview: {vertices: [{name: 'person'}], edges: []},
        }]},
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('current_graph', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
});

it('defaults a PD task to the current graph space and graph', async () => {
    isPdEnabled.mockReturnValue(true);
    window.localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'SPACE_B',
        graph: 'current_graph',
    }));
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphSpaceList.mockResolvedValue({
        status: 200,
        data: {records: [
            {name: 'SPACE_A', nickname: 'Space A'},
            {name: 'SPACE_B', nickname: 'Space B'},
        ]},
    });
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{
            name: 'current_graph',
            nickname: 'Current graph',
            schemaview: {vertices: [{name: 'person'}], edges: []},
        }]},
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('Space B', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
    expect(await screen.findByText('Current graph', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
    expect(api.manage.getGraphList).toHaveBeenCalledWith('SPACE_B', {page_size: -1});
});

it('restores the last available data source or falls back to the first one', async () => {
    window.sessionStorage.setItem('user_', JSON.stringify({user_name: 'alice'}));
    window.localStorage.setItem('hubble_task_datasource.alice', '9');
    api.manage.getDatasourceList.mockResolvedValue({
        status: 200,
        data: {records: [
            {datasource_id: '8', datasource_name: 'first.csv', datasource_config: {type: 'FILE'}},
            {datasource_id: '9', datasource_name: 'saved.csv', datasource_config: {type: 'FILE'}},
        ]},
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('saved.csv', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
});

it('ignores a saved non-file source and selects an eligible file instead', async () => {
    window.sessionStorage.setItem('user_', JSON.stringify({user_name: 'alice'}));
    window.localStorage.setItem('hubble_task_datasource.alice', '77');
    api.manage.getDatasourceList.mockResolvedValue({
        status: 200,
        data: {records: [
            {datasource_id: '77', datasource_name: 'legacy-kafka',
                datasource_config: {type: 'KAFKA'}},
            {datasource_id: '9', datasource_name: 'eligible.csv',
                datasource_config: {type: 'FILE'}},
        ]},
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('eligible.csv', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
    fireEvent.mouseDown(screen.getAllByRole('combobox')[0]);
    expect(screen.queryByText('legacy-kafka')).not.toBeInTheDocument();
});

it('does not restore another user data source selection', async () => {
    window.sessionStorage.setItem('user_', JSON.stringify({user_name: 'bob'}));
    window.localStorage.setItem('hubble_task_datasource.alice', '9');
    api.manage.getDatasourceList.mockResolvedValue({
        status: 200,
        data: {records: [
            {datasource_id: '8', datasource_name: 'first.csv', datasource_config: {type: 'FILE'}},
            {datasource_id: '9', datasource_name: 'alice.csv', datasource_config: {type: 'FILE'}},
        ]},
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('first.csv', {
        selector: '.ant-select-content',
    })).toBeInTheDocument();
});

it('keeps a data-source option failure visible and retries in place', async () => {
    api.manage.getDatasourceList
        .mockRejectedValueOnce(new Error('offline'))
        .mockResolvedValueOnce({
            status: 200,
            data: {records: [{datasource_id: '9', datasource_name: 'fixture.csv', datasource_config: {type: 'FILE'}}]},
        });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    expect(await screen.findByText('Could not load data sources.'))
        .toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'Retry data sources'}));

    await waitFor(() => expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText('Could not load data sources.'))
        .not.toBeInTheDocument());
});

it.each([false, true])('refreshes after an unsupported source (changed selection: %s)', async changed => {
    const stale = {datasource_id: '9', datasource_name: 'stale.csv', datasource_config: {type: 'FILE'}};
    const valid = {datasource_id: '10', datasource_name: 'valid.csv', datasource_config: {type: 'FILE'}};
    const fresh = {datasource_id: '11', datasource_name: 'fresh.csv', datasource_config: {type: 'FILE'}};
    const refresh = deferred();
    api.manage.getDatasourceList
        .mockResolvedValueOnce({status: 200, data: {records: [stale, valid]}})
        .mockReturnValueOnce(refresh.promise);

    const form = rejectedIds => (
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <RejectedDatasourceContext value={rejectedIds}>
                <BaseForm visible cancel={jest.fn()} loading={false} />
            </RejectedDatasourceContext>
        </MemoryRouter>
    );
    const {rerender} = render(form(new Set()));
    const selection = {selector: '.ant-select-content'};
    const option = {selector: '.ant-select-item-option-content'};
    await screen.findByText('stale.csv', selection);
    const source = document.querySelector('#base_form_datasource_id');
    if (changed) {
        fireEvent.mouseDown(source);
        await act(async () => fireEvent.click(screen.getByText('valid.csv', option)));
    }

    rerender(form(new Set([9n])));
    expect(screen.queryByText('stale.csv', selection)).not.toBeInTheDocument();
    expect(Boolean(screen.queryByText('valid.csv', selection))).toBe(changed);
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(2);
    await act(async () => refresh.resolve({status: 200, data: {records: [stale, valid, fresh]}}));
    expect(Boolean(screen.queryByText('valid.csv', selection))).toBe(changed);

    fireEvent.mouseDown(source);
    expect(screen.queryByText('stale.csv', option)).not.toBeInTheDocument();
    await act(async () => fireEvent.click(screen.getByText('fresh.csv', option)));
    expect(screen.getByText('fresh.csv', selection)).toBeInTheDocument();
});

it.each([
    {description: 'keeps a replacement still available', listed: true, complete: true, kept: true},
    {description: 'keeps a file on a partial list', listed: true, complete: false, kept: true},
    {description: 'clears a non-file on a partial list', listed: true, complete: false, type: 'HDFS', kept: false},
    {description: 'clears a replacement omitted by a complete list', listed: false, complete: true, kept: false},
    {description: 'keeps a replacement omitted by a partial list', listed: false, complete: false, kept: true},
])('$description when a rejection refresh finishes', async ({listed, complete, type = 'FILE', kept}) => {
    const stale = {datasource_id: '9', datasource_name: 'stale.csv', datasource_config: {type: 'FILE'}};
    const replacement = {datasource_id: '10', datasource_name: 'replacement.csv', datasource_config: {type: 'FILE'}};
    const fresh = {datasource_id: '11', datasource_name: 'fresh.csv', datasource_config: {type: 'FILE'}};
    const refresh = deferred();
    api.manage.getDatasourceList
        .mockResolvedValueOnce({status: 200, data: {records: [stale, replacement], total: 2}})
        .mockReturnValueOnce(refresh.promise);

    const form = rejectedIds => (
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <RejectedDatasourceContext value={rejectedIds}>
                <BaseForm visible cancel={jest.fn()} loading={false} />
            </RejectedDatasourceContext>
        </MemoryRouter>
    );
    const {rerender} = render(form(new Set()));
    await screen.findByText('stale.csv', {selector: '.ant-select-content'});
    const name = screen.getByPlaceholderText('task.edit.name_placeholder');
    fireEvent.change(name, {target: {value: 'draft_task'}});

    rerender(form(new Set([9n])));
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(2);
    const source = document.querySelector('#base_form_datasource_id');
    const selected = () => source.closest('.ant-form-item').querySelector('.ant-select-content-has-value');
    expect(selected()).toBeNull();
    fireEvent.mouseDown(source);
    const option = {selector: '.ant-select-item-option-content'};
    await act(async () => fireEvent.click(screen.getByText('replacement.csv', option)));
    expect(selected()).toHaveTextContent('replacement.csv');

    const refreshed = {...replacement, datasource_config: {type}};
    const records = listed ? [stale, refreshed, fresh] : [stale, fresh];
    const total = complete ? records.length : records.length + 1;
    await act(async () => refresh.resolve({status: 200, data: {records, total}}));
    if (kept) {
        expect(selected()).toHaveTextContent('replacement.csv');
    }
    else {
        expect(selected()).toBeNull();
    }
    expect(name).toHaveValue('draft_task');
});

it('turns a duplicate-name request rejection into a stable form error', async () => {
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphList.mockResolvedValue({
        status: 200, data: {records: [{name: 'selected'}]},
    });
    localStorage.setItem('hubble_workbench_graph_context', JSON.stringify({
        graphspace: 'DEFAULT', graph: 'selected',
    }));
    api.manage.getTaskNameExists.mockRejectedValue(new Error('raw transport detail'));
    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );

    await waitFor(() => expect(api.manage.getGraphView).toHaveBeenCalled());
    const name = screen.getByPlaceholderText('task.edit.name_placeholder');
    fireEvent.change(name, {target: {value: 'fixture_task'}});
    fireEvent.blur(name);
    expect(await screen.findByText('task.edit.duplicate_check_failed'))
        .toBeInTheDocument();
    expect(screen.queryByText('raw transport detail')).not.toBeInTheDocument();
});

it('clears stale fields and retries the selected data source schema', async () => {
    api.manage.getDatasourceSchema
        .mockRejectedValueOnce(new Error('offline'))
        .mockResolvedValueOnce({status: 200, data: ['id', 'name']});

    render(
        <FieldForm
            visible
            prev={jest.fn()}
            datasourceID='9'
        />
    );

    expect(await screen.findByText('Could not load source fields.'))
        .toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'Retry source fields'}));

    await waitFor(() => expect(api.manage.getDatasourceSchema).toHaveBeenCalledTimes(2));
    expect(await screen.findByText('id')).toBeInTheDocument();
    expect(screen.getByText('name')).toBeInTheDocument();
    expect(screen.queryByText('Could not load source fields.')).not.toBeInTheDocument();
});

it('recovers PD graph-space and graph option failures without stale overwrite', async () => {
    isPdEnabled.mockReturnValue(true);
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphSpaceList
        .mockResolvedValueOnce({status: 503})
        .mockResolvedValueOnce({
            status: 200,
            data: {records: [{name: 'SPACE_A'}, {name: 'SPACE_B'}]},
        });
    api.manage.getGraphList
        .mockResolvedValueOnce({status: 503})
        .mockResolvedValueOnce({status: 200, data: {records: []}});

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );
    expect(await screen.findByText('task.edit.load_graphspaces_failed'))
        .toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'task.edit.retry_graphspaces'}));
    await waitFor(() => expect(api.manage.getGraphSpaceList).toHaveBeenCalledTimes(2));

    const graphspaceSelect = screen.getAllByRole('combobox')[1];
    fireEvent.mouseDown(graphspaceSelect);
    fireEvent.click(await screen.findByText('SPACE_A', {
        selector: '.ant-select-item-option-content',
    }));
    await waitFor(() => expect(api.manage.getGraphList).toHaveBeenCalledWith(
        'SPACE_A',
        {page_size: -1}
    ));
    expect(await screen.findByText('task.edit.load_graphs_failed')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'task.edit.retry_graphs'}));
    await waitFor(() => expect(api.manage.getGraphList).toHaveBeenCalledTimes(2));
}, 10000);

it('ignores a late graph response after the graph-space selection changes', async () => {
    isPdEnabled.mockReturnValue(true);
    const lateA = deferred();
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: []}});
    api.manage.getGraphSpaceList.mockResolvedValue({
        status: 200,
        data: {records: [{name: 'SPACE_A'}, {name: 'SPACE_B'}]},
    });
    api.manage.getGraphList.mockImplementation(space => {
        if (space === 'SPACE_A') {
            return lateA.promise;
        }
        return Promise.resolve({
            status: 200,
            data: {records: [{name: 'graph_b', nickname: 'Graph B'}]},
        });
    });

    render(
        <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
            <BaseForm visible cancel={jest.fn()} loading={false} />
        </MemoryRouter>
    );
    await waitFor(() => expect(api.manage.getGraphSpaceList).toHaveBeenCalledTimes(1));
    const graphspaceSelect = screen.getAllByRole('combobox')[1];
    fireEvent.mouseDown(graphspaceSelect);
    fireEvent.click(await screen.findByText('SPACE_A', {
        selector: '.ant-select-item-option-content',
    }));
    fireEvent.mouseDown(graphspaceSelect);
    expect(graphspaceSelect).toHaveAttribute('aria-expanded', 'true');
    fireEvent.click(await screen.findByText('SPACE_B', {
        selector: '.ant-select-item-option-content',
    }));

    const graphSelect = screen.getAllByRole('combobox')[2];
    fireEvent.mouseDown(graphSelect);
    expect(await screen.findByRole('option', {name: 'Graph B'})).toBeInTheDocument();
    expect(graphSelect).toHaveAttribute('aria-expanded', 'true');
    await act(async () => {
        lateA.resolve({
            status: 200,
            data: {records: [{name: 'graph_a', nickname: 'Graph A'}]},
        });
        await lateA.promise;
    });
    expect(graphSelect).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByRole('option', {name: 'Graph B'})).toBeInTheDocument();
    expect(screen.queryByRole('option', {name: 'Graph A'})).not.toBeInTheDocument();
}, 10000);
