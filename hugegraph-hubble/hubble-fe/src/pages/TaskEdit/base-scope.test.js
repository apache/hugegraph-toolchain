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

import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {MemoryRouter} from 'react-router-dom';
import TaskEdit from './index';
import * as api from '../../api';

jest.mock('../../api', () => ({manage: {
    getDatasource: jest.fn(),
    getGraphSpace: jest.fn(),
}}));
jest.mock('react-i18next', () => ({useTranslation: () => ({t: key => key})}));
jest.mock('../../components/PageHeader', () => () => null);
jest.mock('../../components/DataPreparationNav', () => () => null);
jest.mock('./MappingForm/index', () => {
    const {Form} = require('antd');
    return function MappingStep({visible, prev, vertexList, edgeList}) {
        if (!visible) {
            return null;
        }
        return (
            <>
                <div>Draft: {vertexList.length} vertex, {edgeList.length} edge</div>
                <Form name='vertex_form' initialValues={{label: 'vertex'}}>
                    <Form.Item name='label' hidden><input /></Form.Item>
                    <button type='submit'>Save vertex</button>
                </Form>
                <Form name='edge_form' initialValues={{label: 'edge'}}>
                    <Form.Item name='label' hidden><input /></Form.Item>
                    <button type='submit'>Save edge</button>
                </Form>
                <button onClick={prev}>Back</button>
            </>
        );
    };
});
jest.mock('./ScheduleForm/index', () => () => null);
jest.mock('./FieldForm/index', () => {
    const {Form} = require('antd');
    return function SourceStep({visible, datasourceID, prev}) {
        if (!visible) {
            return null;
        }
        return (
            <Form name='field_form' initialValues={{source_keys: [], target_keys: []}}>
                <div>Source step {datasourceID}</div>
                <Form.Item name='source_keys' hidden><input /></Form.Item>
                <Form.Item name='target_keys' hidden><input /></Form.Item>
                <button type='button' onClick={prev}>Back</button>
                <button type='submit'>Continue to mappings</button>
            </Form>
        );
    };
});
jest.mock('./BaseForm/index', () => {
    const {createContext} = require('react');
    const {Form} = require('antd');
    return {
        __esModule: true,
        RejectedDatasourceContext: createContext(new Set()),
        default: function BaseStep({form, visible, loading}) {
            const [baseForm] = Form.useForm(form);
            return (
                <div hidden={!visible}>
                    <Form
                        form={baseForm}
                        name='base_form'
                        initialValues={{
                            task_name: 'import_task',
                            ingestion_option: {graphspace: 'SPACE_A', graph: 'same_graph'},
                            datasource_id: '101',
                        }}
                    >
                        <Form.Item name='task_name'><input aria-label='Task' /></Form.Item>
                        <Form.Item name={['ingestion_option', 'graphspace']}>
                            <select aria-label='Graph space'>
                                <option>SPACE_A</option>
                                <option>SPACE_B</option>
                            </select>
                        </Form.Item>
                        <Form.Item name={['ingestion_option', 'graph']}><input aria-label='Graph' /></Form.Item>
                        <Form.Item name='datasource_id'>
                            <select aria-label='Data source'>
                                <option>101</option>
                                <option>102</option>
                            </select>
                        </Form.Item>
                        <button type='submit' disabled={loading}>Next</button>
                    </Form>
                </div>
            );
        },
    };
});

const ok = data => ({status: 200, data});
const click = node => act(async () => { fireEvent.click(node); });
const change = (node, value) => act(async () => {
    fireEvent.change(node, {target: {value}});
});
const nextButton = () => screen.getByRole('button', {name: 'Next'});
const mount = () => render(<MemoryRouter><TaskEdit /></MemoryRouter>);

beforeEach(() => {
    jest.resetAllMocks();
    window.matchMedia = jest.fn().mockImplementation(() => ({
        matches: false,
        addListener: jest.fn(), removeListener: jest.fn(),
    }));
    api.manage.getDatasource.mockImplementation(async id => ok({
        datasource_id: id,
        datasource_config: {type: 'FILE'},
    }));
    api.manage.getGraphSpace.mockResolvedValue(ok({storage_percent: 0}));
});

it.each([
    ['Graph space', 'SPACE_B', 'getGraphSpace', {storage_percent: 0}, 'SPACE_B', '101'],
    ['Data source', '102', 'getDatasource', {datasource_id: '101', datasource_config: {type: 'FILE'}}, 'SPACE_A', '102'],
])('ignores the old base result after editing the %s while it is loading',
    async (control, selection, heldMethod, stale, currentSpace, currentSource) => {
        let resolveOld;
        api.manage[heldMethod].mockReturnValueOnce(new Promise(resolve => { resolveOld = resolve; }));
        mount();

        await click(nextButton());
        expect(nextButton()).toBeDisabled();
        await change(screen.getByLabelText(control), selection);
        expect(nextButton()).toBeEnabled();
        await act(async () => { resolveOld(ok(stale)); });
        expect(screen.queryByText(/Source step/)).not.toBeInTheDocument();

        await click(nextButton());
        expect(await screen.findByText('Source step ' + currentSource)).toBeInTheDocument();
        expect(api.manage.getGraphSpace).toHaveBeenLastCalledWith(currentSpace);
        expect(api.manage.getDatasource).toHaveBeenLastCalledWith(currentSource);
    });

it('validates the current target when retrying failed base context', async () => {
    api.manage.getGraphSpace.mockResolvedValueOnce({status: 500});
    mount();

    await click(nextButton());
    const retry = await screen.findByRole('button', {name: 'task.edit.retry_context'});
    await change(screen.getByLabelText('Graph space'), 'SPACE_B');
    await click(retry);

    await waitFor(() => expect(api.manage.getGraphSpace).toHaveBeenLastCalledWith('SPACE_B'));
    expect(await screen.findByText('Source step 101')).toBeInTheDocument();
});

it('preserves both mapping drafts only for the same graph space, graph and source', async () => {
    mount();
    const toMappings = async () => {
        await click(nextButton());
        await click(await screen.findByRole('button', {name: 'Continue to mappings'}));
    };
    const toBase = async () => {
        await click(screen.getByRole('button', {name: 'Back'}));
        await click(screen.getByRole('button', {name: 'Back'}));
    };

    await toMappings();
    await click(screen.getByRole('button', {name: 'Save vertex'}));
    await click(screen.getByRole('button', {name: 'Save edge'}));
    expect(screen.getByText('Draft: 1 vertex, 1 edge')).toBeInTheDocument();

    await toBase();
    await toMappings();
    expect(screen.getByText('Draft: 1 vertex, 1 edge')).toBeInTheDocument();

    await toBase();
    await change(screen.getByLabelText('Graph space'), 'SPACE_B');
    await toMappings();
    expect(screen.getByText('Draft: 0 vertex, 0 edge')).toBeInTheDocument();
});
