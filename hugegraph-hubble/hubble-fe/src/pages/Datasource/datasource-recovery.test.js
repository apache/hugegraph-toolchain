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
import {message} from 'antd';
import Datasource from './index';
import * as api from '../../api';
import {USER_CHANGE_EVENT} from '../../utils/user';

let mockIdentityEpoch = 0;
jest.mock('../../auth/AuthContext', () => ({useAuthContext: () => ({identityEpoch: mockIdentityEpoch})}));

jest.mock('../../api', () => ({
    manage: {
        getDatasourceList: jest.fn(),
        delDatasource: jest.fn(),
        delBatchDatasource: jest.fn(),
    },
}));
jest.mock('antd', () => {
    const antd = jest.requireActual('antd');
    return {
        ...antd,
        // Render the real confirmation without waiting for CSS transitions in jsdom.
        Modal: props => <antd.Modal {...props} transitionName='' maskTransitionName='' />,
        message: {success: jest.fn(), error: jest.fn()},
    };
});
jest.mock('./EditLayer', () => () => null);
jest.mock('../../components/DataPreparationNav', () => () => null);
jest.mock('react-i18next', () => ({
    useTranslation: () => ({t: (key, options) => key === 'datasource.selected_count'
        ? `${options.selected} selected` : ({
        'datasource.title': 'Data sources',
        'datasource.load_failed': 'Could not load data sources.',
        'datasource.retry': 'Retry data sources',
        'datasource.create': 'Add data source',
        'datasource.delete': 'Delete data source',
        'datasource.search_placeholder': 'Search',
        'datasource.delete_title': 'Confirm data-source deletion',
        'datasource.delete_unconfirmed': 'Deletion could not be confirmed.',
        'datasource.delete_forbidden': 'This account cannot delete these data sources.',
        'common.action.delete': 'Delete',
        'datasource.empty_title': 'No data sources yet',
        'datasource.empty_description': 'Add a source before creating an import task.',
        'datasource.supported_types': 'Supported sources:',
        'datasource.form.loader_docs': 'Read the Loader documentation',
        'task.source.file': 'File',
        'datasource.col.name': 'Name',
        'datasource.col.type': 'Type',
        'datasource.col.creator': 'Creator',
        'datasource.creator_not_recorded': 'Not recorded',
        'datasource.col.create_time': 'Created',
        'datasource.col.operation': 'Actions',
    })[key] || key}),
}));

beforeAll(() => {
    window.matchMedia = window.matchMedia || (() => ({
        matches: false,
        addListener: jest.fn(),
        removeListener: jest.fn(),
    }));
});

afterEach(() => {
    jest.resetAllMocks();
    mockIdentityEpoch = 0;
});

it('shows saved creators and marks missing historical or anonymous creators', async () => {
    api.manage.getDatasourceList.mockResolvedValue({status: 200, data: {records: [
        {datasource_id: 1, datasource_name: 'current', datasource_config: {type: 'FILE'}, creator: 'alice'},
        {datasource_id: 2, datasource_name: 'legacy', datasource_config: {type: 'FILE'}, creator: ''},
    ], total: 2}});
    render(<Datasource />);
    expect(await screen.findByText('alice')).toBeInTheDocument();
    expect(screen.getByText('Not recorded')).toBeInTheDocument();
});

it('distinguishes a failed data-source list from an empty list and retries', async () => {
    api.manage.getDatasourceList
        .mockRejectedValueOnce(new Error('offline'))
        .mockResolvedValueOnce({status: 200, data: {records: [], total: 0}});

    render(<Datasource />);

    expect(await screen.findByRole('alert')).toHaveTextContent(
        'Could not load data sources.'
    );
    fireEvent.click(screen.getByRole('button', {name: 'Retry data sources'}));

    await waitFor(() => expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument());
    expect(await screen.findByText('No data sources yet')).toBeInTheDocument();
});

it('explains the empty state and disables bulk deletion without a selection', async () => {
    api.manage.getDatasourceList.mockResolvedValue({
        status: 200,
        data: {records: [], total: 0},
    });

    render(<Datasource />);

    expect(await screen.findByText('No data sources yet')).toBeInTheDocument();
    expect(screen.getByText('Add a source before creating an import task.'))
        .toBeInTheDocument();
    expect(screen.getByText('Supported sources:')).toBeInTheDocument();
    for (const sourceType of ['HDFS', 'File', 'Kafka', 'JDBC']) {
        expect(screen.getByText(sourceType)).toBeInTheDocument();
    }
    for (const link of screen.getAllByRole('link', {
        name: 'Read the Loader documentation',
    })) {
        expect(link).toHaveAttribute('target', '_blank');
        expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    }
    expect(screen.getByRole('button', {name: 'Delete data source'})).toBeDisabled();
    expect(screen.getAllByRole('button', {name: 'Add data source'}).length)
        .toBeGreaterThan(1);
});

const sources = [
    {datasource_id: 1, datasource_name: 'first fixture', datasource_config: {type: 'FILE'}},
    {datasource_id: 2, datasource_name: 'second fixture', datasource_config: {type: 'FILE'}},
];
const list = records => ({status: 200, data: {records, total: records.length}});
const deletionConfig = {
    suppressBusinessErrorToast: true,
    preserveThrottleStatus: true,
    signal: expect.any(AbortSignal),
};
const button = (scope, name) => scope.getByText(name).closest('button');
const row = name => screen.getByText(name).closest('tr');
const checkbox = container => container.querySelector('input[type="checkbox"]');

async function openDelete(trigger) {
    await act(async () => { fireEvent.click(trigger); });
    const panel = screen.getByText('Confirm data-source deletion').closest('[role="dialog"]');
    expect(panel).toBeVisible();
    return panel;
}

async function selectFixtures() {
    api.manage.getDatasourceList.mockResolvedValueOnce(list(sources));
    let view;
    await act(async () => {
        view = render(<Datasource />);
    });
    fireEvent.click(checkbox(view.container.querySelector('thead')));
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    return view;
}

it('keeps the single-delete confirmation open and preserves the other selection on success', async () => {
    await selectFixtures();
    let resolve;
    api.manage.delDatasource.mockReturnValueOnce(new Promise(settle => { resolve = settle; }))
        .mockResolvedValueOnce({status: 200});
    api.manage.getDatasourceList.mockResolvedValueOnce(list([sources[1]]));
    const panel = await openDelete(button(within(row('first fixture')), 'Delete'));
    const dialog = within(panel);
    const confirm = button(dialog, 'OK');
    const cancel = button(dialog, 'Cancel');
    fireEvent.click(confirm);
    fireEvent.click(confirm);

    expect(api.manage.delDatasource).toHaveBeenCalledTimes(1);
    expect(api.manage.delDatasource).toHaveBeenCalledWith(1, deletionConfig);
    expect(cancel).toBeDisabled();
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(1);
    await act(async () => { resolve({status: 500, message: 'synthetic failure'}); });
    expect(panel).toBeVisible();
    expect(dialog.getByRole('alert')).toHaveTextContent('Deletion could not be confirmed.');
    expect(cancel).toBeEnabled();
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(1);

    await act(async () => { fireEvent.click(confirm); });
    expect(api.manage.delDatasource).toHaveBeenNthCalledWith(2, 1, deletionConfig);
    expect(panel).not.toBeVisible();
    expect(screen.getByText('1 selected')).toBeInTheDocument();
    expect(checkbox(row('second fixture'))).toBeChecked();
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(2);
    expect(message.success).toHaveBeenCalledTimes(1);
});

it.each([
    ['a business failure', () => Promise.resolve({status: 500, message: 'synthetic failure'}), 'unconfirmed'],
    ['a transport rejection', () => Promise.reject(new Error('synthetic offline')), 'unconfirmed'],
    ['a forbidden reply', () => Promise.reject({response: {status: 403}}), 'forbidden'],
    ['a forbidden business response', () => Promise.resolve({status: 403}), 'forbidden'],
    ['an unauthorized reply handled by the request layer', () => Promise.reject({response: {status: 401}}), null],
    ['a throttled reply', () => Promise.resolve({status: 429, message: 'synthetic backoff'}), null],
    ['a throttled reply without guidance', () => Promise.resolve({status: 429}), null],
    ['a reply without a Hubble body', () => Promise.resolve(undefined), 'unconfirmed'],
])('keeps batch selections and allows retry after %s', async (_description, fail, feedback) => {
    await selectFixtures();
    let release;
    api.manage.delBatchDatasource.mockReturnValueOnce(new Promise(settle => { release = settle; }))
        .mockResolvedValueOnce({status: 200});
    api.manage.getDatasourceList.mockResolvedValueOnce(list([]));
    const panel = await openDelete(button(screen, 'Delete data source'));
    const dialog = within(panel);
    const confirm = button(dialog, 'OK');
    const cancel = button(dialog, 'Cancel');
    fireEvent.click(confirm);
    expect(cancel).toBeDisabled();
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    await act(async () => { release(fail()); });

    expect(panel).toBeVisible();
    const alert = dialog.queryByRole('alert');
    if (feedback) {
        expect(alert).toHaveTextContent(feedback === 'forbidden'
            ? 'This account cannot delete these data sources.' : 'Deletion could not be confirmed.');
    }
    else {
        expect(alert).not.toBeInTheDocument();
    }
    expect(cancel).toBeEnabled();
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    expect(checkbox(row('first fixture'))).toBeChecked();
    expect(checkbox(row('second fixture'))).toBeChecked();
    expect(api.manage.delBatchDatasource).toHaveBeenNthCalledWith(1, [1, 2], deletionConfig);
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(1);
    expect(message.success).not.toHaveBeenCalled();
    expect(message.error).not.toHaveBeenCalled();

    await act(async () => { fireEvent.click(confirm); });
    expect(api.manage.delBatchDatasource).toHaveBeenNthCalledWith(2, [1, 2], deletionConfig);
    expect(panel).not.toBeVisible();
    expect(screen.getByText('0 selected')).toBeInTheDocument();
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(2);
    expect(message.success).toHaveBeenCalledTimes(1);
});

it.each(['navigation', 'identity change'])('ignores a deletion success after %s', async change => {
    const view = await selectFixtures();
    let release;
    api.manage.delBatchDatasource.mockReturnValueOnce(new Promise(settle => { release = settle; }));
    api.manage.getDatasourceList.mockResolvedValue(list(sources));
    const panel = await openDelete(button(screen, 'Delete data source'));
    fireEvent.click(button(within(panel), 'OK'));
    const {signal} = api.manage.delBatchDatasource.mock.calls[0][1];
    expect(signal.aborted).toBe(false);

    if (change === 'navigation') {
        view.unmount();
    }
    else {
        // Deliver the old reply before the provider's new identity render commits.
        await act(async () => {
            window.dispatchEvent(new CustomEvent(USER_CHANGE_EVENT));
            release({status: 200});
        });
        await act(async () => {
            mockIdentityEpoch++;
            view.rerender(<Datasource />);
        });
        expect(screen.getByText('0 selected')).toBeInTheDocument();
    }

    expect(panel).not.toBeInTheDocument();
    expect(signal.aborted).toBe(true);
    const listCalls = change === 'navigation' ? 1 : 2;
    await act(async () => { release({status: 200}); });
    expect(message.success).not.toHaveBeenCalled();
    expect(api.manage.getDatasourceList).toHaveBeenCalledTimes(listCalls);
    expect(api.manage.delBatchDatasource).toHaveBeenCalledTimes(1);
});
