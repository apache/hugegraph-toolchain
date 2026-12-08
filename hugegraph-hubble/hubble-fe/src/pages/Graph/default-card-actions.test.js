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

import {act, fireEvent, render, renderHook, screen, waitFor, within} from '@testing-library/react';
import {message, Modal} from 'antd';
import Graph from './index';
import * as api from '../../api';
import {clearOlapTasks, recordOlapTask, useOlapTasks} from '../../modules/algorithm/olapTaskRegistry';
import {clearUser, setUser} from '../../utils/user';

let mockAuthContext;
let mockGraphspace;

jest.mock('../../auth/AuthContext', () => ({
    useAuthContext: () => mockAuthContext,
}));

jest.mock('react-i18next', () => ({
    useTranslation: () => ({t: key => key}),
}));

jest.mock('react-router-dom', () => {
    const router = jest.requireActual('react-router-dom');

    return {
        ...router,
        Link: ({children, to}) => <a href={to}>{children}</a>,
        useNavigate: () => jest.fn(),
        useParams: () => ({graphspace: mockGraphspace}),
    };
});

jest.mock('../../api', () => ({
    auth: {getVermeer: jest.fn(async () => ({status: 200, data: {enable: false}}))},
    manage: {
        getGraphSpace: jest.fn(),
        getGraphList: jest.fn(),
        getDefaultGraph: jest.fn(),
        setDefaultGraph: jest.fn(),
        clearGraph: jest.fn(),
        delGraph: jest.fn(),
    },
}));

jest.mock('./EditLayer', () => ({
    EditLayer: () => null,
    ViewLayer: () => null,
    CloneLayer: ({open, graph}) => open ? <div data-testid='clone-layer'>{graph}</div> : null,
}));

jest.mock('./Card', () => ({item, menus}) => (
    <div data-testid='graph-card-menu' data-default={Boolean(item.default)}>
        {menus.map(item => (
            <div
                key={item.key}
                role='menuitem'
                aria-disabled={item.disabled || undefined}
                onClick={item.onClick}
            >
                {item.label}
            </div>
        ))}
    </div>
));

jest.mock('./ClearGraphConfirmModal', () => ({open, onConfirm}) => (
    open ? (
        <button data-testid='clear-confirm-modal' onClick={onConfirm}>
            confirm clear
        </button>
    ) : null
));

const installMatchMedia = () => {
    window.matchMedia = jest.fn().mockImplementation(query => ({
        matches: false,
        media: query,
        onchange: null,
        addListener: jest.fn(),
        removeListener: jest.fn(),
        addEventListener: jest.fn(),
        removeEventListener: jest.fn(),
        dispatchEvent: jest.fn(),
    }));
};

beforeAll(installMatchMedia);

beforeEach(() => {
    jest.clearAllMocks();
    mockGraphspace = 'space';
    clearOlapTasks();
    installMatchMedia();
    sessionStorage.setItem('hubble_config_', JSON.stringify({
        pd_enabled: true,
        graph_create_enabled: true,
        schema_clone_enabled: true,
    }));
    mockAuthContext = {
        context: {role: 'SUPERADMIN', scopes: {all_graphspaces: true}},
    };
    api.manage.getGraphSpace.mockResolvedValue({
        status: 200,
        data: {name: 'space', nickname: 'Space'},
    });
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {
            records: [{
                name: 'default-graph',
                nickname: 'Default graph',
                graphspace: 'space',
                default: true,
            }],
            total: 1,
        },
    });
});

test.each([200, 500])('clears only the deleted graph task history after status %i', async status => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [{name: 'graph-a', nickname: 'Graph A', graphspace: 'space'}], total: 1},
    });
    api.manage.delGraph.mockResolvedValue({status});
    recordOlapTask({graphSpace: 'space', graph: 'graph-a', id: -1, algorithm: 'PageRank'});
    recordOlapTask({graphSpace: 'space', graph: 'graph-b', id: -2, algorithm: 'WCC'});
    const {result: deleted} = renderHook(() => useOlapTasks('space', 'graph-a'));
    const {result: other} = renderHook(() => useOlapTasks('space', 'graph-b'));
    const confirm = jest.spyOn(Modal, 'confirm').mockImplementation(() => ({}));
    render(<Graph />);
    const menu = await screen.findByTestId('graph-card-menu');
    fireEvent.click(within(menu).getByText('common.action.delete'));
    expect(confirm).toHaveBeenCalled();
    await act(async () => {
        confirm.mock.calls[0][0].onOk();
        await Promise.resolve();
    });
    expect(api.manage.delGraph).toHaveBeenCalledWith('space', 'graph-a');
    await waitFor(() => expect(deleted.current).toHaveLength(status === 200 ? 0 : 1));
    expect(other.current).toEqual([{id: -2, algorithm: 'WCC'}]);
    confirm.mockRestore();
});

test('refreshes visible default actions after a conflict without retrying the write', async () => {
    api.manage.getGraphList
        .mockResolvedValueOnce({status: 200, data: {records: [{name: 'graph-a', graphspace: 'space'}], total: 1}})
        .mockResolvedValueOnce({status: 200, data: {
            records: [{name: 'graph-a', graphspace: 'space', default: true}], total: 1,
        }});
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: []}});
    api.manage.setDefaultGraph.mockResolvedValue({status: 409});
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    const success = jest.spyOn(message, 'success').mockImplementation(() => {});
    try {
        render(<Graph />);
        fireEvent.click(within(await screen.findByTestId('graph-card-menu')).getByText('graph.menu.set_default'));

        await waitFor(() => expect(warning).toHaveBeenCalledWith('graph.set_default.conflict'));
        await waitFor(() => expect(screen.getByTestId('graph-card-menu')).toHaveAttribute('data-default', 'true'));
        expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1);
        expect(api.manage.getGraphList).toHaveBeenCalledTimes(2);
        expect(success).not.toHaveBeenCalled();
    } finally {
        warning.mockRestore();
        success.mockRestore();
    }
});

test.each(['graphspace', 'account'])('ignores a late default conflict after changing %s', async change => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200, data: {records: [{name: 'graph-a', graphspace: 'space'}], total: 1},
    });
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: []}});
    let resolveWrite;
    api.manage.setDefaultGraph.mockReturnValue(new Promise(resolve => { resolveWrite = resolve; }));
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    const error = jest.spyOn(message, 'error').mockImplementation(() => {});
    try {
        const {rerender} = render(<Graph />);
        fireEvent.click(within(await screen.findByTestId('graph-card-menu')).getByText('graph.menu.set_default'));
        await waitFor(() => expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1));

        const expectedLists = 2;
        if (change === 'graphspace') mockGraphspace = 'other-space';
        else mockAuthContext = {...mockAuthContext, identityEpoch: 1};
        rerender(<Graph />);
        await waitFor(() => expect(api.manage.getGraphList).toHaveBeenCalledTimes(expectedLists));

        await act(async () => resolveWrite({status: 409}));
        expect(api.manage.getGraphList).toHaveBeenCalledTimes(expectedLists);
        expect(warning).not.toHaveBeenCalled();
        expect(error).not.toHaveBeenCalled();
    } finally {
        warning.mockRestore();
        error.mockRestore();
    }
});

test.each(['write', 'read-only refresh'])('warns when a default confirmation becomes stale after a %s', async action => {
    const graphA = {name: 'graph-a', graphspace: 'space'};
    const graphB = {name: 'graph-b', graphspace: 'space'};
    api.manage.getGraphList
        .mockResolvedValueOnce({status: 200, data: {records: [graphA, graphB], total: 2}})
        .mockResolvedValueOnce({status: 200, data: {records: [{...graphA, default: true}, graphB], total: 2}});
    const pending = Promise.withResolvers();
    api.manage.getDefaultGraph
        .mockImplementationOnce(async () => action === 'write' ? {status: 200, data: {default_graph: []}} : pending.promise)
        .mockResolvedValueOnce({status: 200, data: {default_graph: ['prior-default']}});
    const writes = action === 'write' ? 1 : 0;
    if (writes) api.manage.setDefaultGraph.mockReturnValueOnce(pending.promise);
    const confirm = jest.spyOn(Modal, 'confirm').mockImplementation(() => ({}));
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    try {
        render(<Graph />);
        const [firstGraph, secondGraph] = await screen.findAllByTestId('graph-card-menu');
        fireEvent.click(within(firstGraph).getByText('graph.menu.set_default'));
        if (writes) await waitFor(() => expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(writes));
        fireEvent.click(within(secondGraph).getByText('graph.menu.set_default'));
        await waitFor(() => expect(confirm).toHaveBeenCalledTimes(1));

        await act(async () => pending.resolve({status: 200, data: {default_graph: 'graph-a'}}));
        await waitFor(() => expect(screen.getAllByTestId('graph-card-menu')[0])
            .toHaveAttribute('data-default', 'true'));
        await act(async () => confirm.mock.calls[0][0].onOk());

        expect(warning).toHaveBeenCalledWith('graph.set_default.stale_confirmation');
        expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(writes);
    } finally {
        confirm.mockRestore();
        warning.mockRestore();
    }
});

test.each(['same owner', 'another account', 'another graphspace'])(
    'handles an expired default graph confirmation for %s', async change => {
        api.manage.getGraphList.mockResolvedValue({status: 200, data: {
            records: [{name: 'graph-a', graphspace: 'space'}], total: 1,
        }});
        api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: 'previous'}});
        const confirm = jest.spyOn(Modal, 'confirm').mockImplementation(() => ({}));
        const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
        const initialAuth = mockAuthContext;
        try {
            const {rerender} = render(<Graph />);
            const menu = await screen.findByTestId('graph-card-menu');
            fireEvent.click(within(menu).getByText('graph.menu.set_default'));
            await waitFor(() => expect(confirm).toHaveBeenCalledTimes(1));

            mockAuthContext = {...initialAuth, context: null};
            await act(async () => rerender(<Graph />));
            mockAuthContext = initialAuth;
            if (change === 'another account') mockAuthContext = {...initialAuth, identityEpoch: 1};
            if (change === 'another graphspace') mockGraphspace = 'other-space';
            await act(async () => rerender(<Graph />));

            await act(async () => confirm.mock.calls[0][0].onOk());
            expect(api.manage.setDefaultGraph).not.toHaveBeenCalled();
            if (change === 'same owner') {
                expect(warning).toHaveBeenCalledWith('graph.set_default.stale_confirmation');
            } else {
                expect(warning).not.toHaveBeenCalled();
            }
        } finally {
            confirm.mockRestore();
            warning.mockRestore();
        }
    }
);

test('disables every clear action for the default graph card', async () => {
    render(<Graph />);

    const menu = await screen.findByTestId('graph-card-menu');
    expect(screen.getByRole('radiogroup', {name: 'graph.view_mode'}))
        .toBeInTheDocument();
    const clearSchemaData = screen.getByText('graph.menu.clear_graph');
    expect(menu).toContainElement(clearSchemaData);
    expect(clearSchemaData.tagName).toBe('SPAN');

    fireEvent.click(clearSchemaData);

    await waitFor(() => {
        expect(screen.queryByTestId('clear-confirm-modal')).not.toBeInTheDocument();
    });
    expect(api.manage.clearGraph).not.toHaveBeenCalled();
});

test('offers one conservative graph clear action and calls its canonical API', async () => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {
            records: [{
                name: 'graph-a',
                nickname: 'Graph A',
                graphspace: 'space',
                default: false,
            }],
            total: 1,
        },
    });
    api.manage.clearGraph.mockResolvedValue({status: 200});
    render(<Graph />);

    const menu = await screen.findByTestId('graph-card-menu');
    const clearActions = screen.getAllByText('graph.menu.clear_graph');
    expect(menu).toContainElement(clearActions[0]);
    expect(clearActions).toHaveLength(1);

    fireEvent.click(clearActions[0]);
    fireEvent.click(await screen.findByTestId('clear-confirm-modal'));

    await waitFor(() => expect(api.manage.clearGraph)
        .toHaveBeenCalledWith('space', 'graph-a'));
});

test('opens schema clone from the graph card', async () => {
    render(<Graph />);
    const menu = await screen.findByTestId('graph-card-menu');
    fireEvent.click(within(menu).getByText('graph.menu.clone'));
    expect(screen.getByTestId('clone-layer')).toHaveTextContent('default-graph');
});

test('keeps clone disabled when graph creation exists but schema cloning is unsupported', async () => {
    sessionStorage.setItem('hubble_config_', JSON.stringify({pd_enabled: true, graph_create_enabled: true}));
    render(<Graph />);
    const menu = await screen.findByTestId('graph-card-menu');
    expect(within(menu).getByText('graph.menu.clone').closest('[role="menuitem"]'))
        .toHaveAttribute('aria-disabled', 'true');
    fireEvent.click(screen.getByLabelText('common.label.list_mode'));
    const disabledClone = await screen.findByText('graph.menu.clone');
    expect(disabledClone.tagName).toBe('SPAN');
    fireEvent.click(disabledClone);
    expect(screen.queryByTestId('clone-layer')).not.toBeInTheDocument();
});

test('keeps the graph card actions including example datasets', async () => {
    render(<Graph />);

    const menu = await screen.findByTestId('graph-card-menu');
    expect(within(menu).getAllByRole('menuitem')).toHaveLength(8);
    expect(within(menu).getByText('graph.menu.clear_graph')).toBeInTheDocument();
    expect(within(menu).getByText('graph.menu.set_default')).toBeInTheDocument();
    expect(within(menu).getByText('common.action.edit')).toBeInTheDocument();
    expect(within(menu).getByText('graph.menu.load_hlm_sample')).toBeInTheDocument();
    expect(within(menu).getByText('graph.menu.load_rank_sample')).toBeInTheDocument();
    expect(within(menu).getByText('graph.menu.load_loader_sample')).toBeInTheDocument();
    expect(within(menu).getByText('common.action.delete')).toBeInTheDocument();
    expect(within(menu).getByText('graph.menu.clone')).toBeInTheDocument();
});

test('disables graph deletion when the server cannot manage graphs', async () => {
    sessionStorage.setItem('hubble_config_', JSON.stringify({
        pd_enabled: false,
        graph_create_enabled: false,
    }));

    render(<Graph />);

    const menu = await screen.findByTestId('graph-card-menu');
    expect(within(menu).getByText('common.action.delete')
        .closest('[role="menuitem"]')).toHaveAttribute(
        'aria-disabled', 'true'
    );

    fireEvent.click(screen.getByLabelText('common.label.list_mode'));
    await waitFor(() => {
        expect(screen.getAllByText('common.action.delete')
            .some(element => element.tagName === 'SPAN')).toBe(true);
    });
    expect(screen.queryByText('graph.delete_confirm.title'))
        .not.toBeInTheDocument();
});

test('disables example dataset writes for the protected built-in graphspace', async () => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {
            records: [{
                name: 'protected-graph',
                nickname: 'Protected graph',
                graphspace: 'neizhianli',
                default: false,
            }],
            total: 1,
        },
    });

    render(<Graph />);

    const menu = await screen.findByTestId('graph-card-menu');
    [
        'graph.menu.load_hlm_sample',
        'graph.menu.load_rank_sample',
        'graph.menu.load_loader_sample',
    ].forEach(label => {
        expect(within(menu).getByText(label).closest('[role="menuitem"]'))
            .toHaveAttribute('aria-disabled', 'true');
    });
});

test('disables example dataset writes without graphspace update permission', async () => {
    mockAuthContext = {
        context: {
            mode: 'PD',
            role: 'USER',
            scopes: {admin_graphspaces: [], write_graphspaces: []},
        },
    };

    render(<Graph />);

    const menu = await screen.findByTestId('graph-card-menu');
    [
        'graph.menu.load_hlm_sample',
        'graph.menu.load_rank_sample',
        'graph.menu.load_loader_sample',
    ].forEach(label => {
        expect(within(menu).getByText(label).closest('[role="menuitem"]'))
            .toHaveAttribute('aria-disabled', 'true');
    });
    [
        'graph.menu.clear_graph',
        'graph.menu.set_default',
        'common.action.edit',
        'common.action.delete',
    ].forEach(label => {
        expect(within(menu).getByText(label).closest('[role="menuitem"]'))
            .toHaveAttribute('aria-disabled', 'true');
    });
    expect(screen.queryByRole('button', {name: 'graph.create'}))
        .not.toBeInTheDocument();
});

test('separates read-write graph data from GraphSpace management', async () => {
    mockAuthContext = {
        context: {
            mode: 'PD',
            role: 'USER',
            scopes: {admin_graphspaces: [], write_graphspaces: ['space']},
        },
    };
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {
            records: [{
                name: 'graph-a',
                graphspace: 'space',
                default: false,
            }],
            total: 1,
        },
    });

    render(<Graph />);

    const menu = await screen.findByTestId('graph-card-menu');
    expect(within(menu).getByText('common.action.edit').closest('[role="menuitem"]'))
        .toHaveAttribute('aria-disabled', 'true');
    expect(within(menu).getByText('graph.menu.clear_graph').closest('[role="menuitem"]'))
        .toHaveAttribute('aria-disabled', 'true');
    expect(within(menu).getByText('graph.menu.load_hlm_sample')
        .closest('[role="menuitem"]')).not.toHaveAttribute('aria-disabled');
    expect(screen.queryByRole('button', {name: 'graph.create'}))
        .not.toBeInTheDocument();
});

test('places the new-graph card after existing graphs', async () => {
    render(<Graph />);

    const graphCard = await screen.findByTestId('graph-card-menu');
    const create = screen.getByRole('button', {name: 'graph.create'});

    expect(graphCard.compareDocumentPosition(create)
        & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

test('retries a failed graph list without losing the current graphspace', async () => {
    api.manage.getGraphList
        .mockRejectedValueOnce(new Error('down'))
        .mockResolvedValueOnce({
            status: 200,
            data: {
                records: [{
                    name: 'recovered-graph',
                    nickname: 'Recovered graph',
                    graphspace: 'space',
                    default: false,
                }],
                total: 1,
            },
        });

    render(<Graph />);

    expect(await screen.findByText('graph.unavailable')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'common.action.retry'}));

    expect(await screen.findByTestId('graph-card-menu')).toBeInTheDocument();
    expect(api.manage.getGraphList).toHaveBeenLastCalledWith(
        'space',
        expect.objectContaining({page_no: 1}),
        {suppressBusinessErrorToast: true}
    );
});

test('explains an empty GraphSpace and distinguishes filtered results', async () => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [], total: 0},
    });
    render(<Graph />);

    expect(await screen.findByText('graph.empty.description')).toBeInTheDocument();
    expect(screen.getByRole('button', {name: 'graph.empty.create'})).toBeInTheDocument();
    expect(screen.getByText('graph.empty.demo_prerequisite')).toBeInTheDocument();
    expect(screen.getByRole('link', {name: 'graph.empty.view_demo'}))
        .toHaveAttribute('href', '/task');

    const search = screen.getByPlaceholderText('graph.search_placeholder');
    fireEvent.change(search, {target: {value: 'missing'}});
    fireEvent.click(screen.getByRole('button', {name: 'search'}));

    expect(await screen.findByText('graph.empty.filtered_description')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'graph.empty.clear_filters'}));
    expect(search).toHaveValue('');
});

test('shows a read-only empty state without mutation links', async () => {
    mockAuthContext = {
        context: {
            mode: 'PD',
            role: 'USER',
            scopes: {admin_graphspaces: [], write_graphspaces: []},
        },
    };
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {records: [], total: 0},
    });

    render(<Graph />);

    expect(await screen.findByText('graph.empty.read_only_description'))
        .toBeInTheDocument();
    expect(screen.queryByRole('button', {name: 'graph.empty.create'}))
        .not.toBeInTheDocument();
    expect(screen.queryByRole('link', {name: 'graph.empty.view_demo'}))
        .not.toBeInTheDocument();
});

test('falls back to the real GraphSpace name in list mode when alias is empty', async () => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {
            records: [{
                name: 'graph-a',
                nickname: 'Graph A',
                graphspace: 'space-name',
                graphspace_nickname: '',
            }],
            total: 1,
        },
    });
    render(<Graph />);
    await screen.findByTestId('graph-card-menu');

    fireEvent.click(screen.getByLabelText('common.label.list_mode'));

    expect(await screen.findByText('space-name')).toBeInTheDocument();
});

test('keeps the eleven-card image page size fixed without a size selector', async () => {
    api.manage.getGraphList.mockResolvedValue({
        status: 200,
        data: {
            records: [{
                name: 'graph-a',
                nickname: 'Graph A',
                graphspace: 'space',
            }],
            total: 100,
        },
    });
    render(<Graph />);

    await screen.findByTestId('graph-card-menu');
    expect(document.querySelector('.ant-pagination-options-size-changer')).toBeNull();
    expect(api.manage.getGraphList).toHaveBeenLastCalledWith(
        'space',
        expect.objectContaining({page_size: 11}),
        expect.anything()
    );
});

const graphList = isDefault => ({status: 200, data: {
    records: [{name: 'graph-a', graphspace: 'space', default: isDefault}], total: 1,
}});
const getDefaultAction = () => screen.getByText('graph.menu.set_default').closest('[role="menuitem"]');

test.each(['HTTP 502', 'HTTP 403', 'transport error'])('requires a successful refresh after an uncertain %s', async failure => {
    api.manage.getGraphList
        .mockResolvedValueOnce(graphList(false))
        .mockResolvedValueOnce({status: 503})
        .mockResolvedValueOnce(graphList(false));
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: []}});
    if (failure === 'HTTP 502') api.manage.setDefaultGraph.mockResolvedValueOnce({status: 502});
    else if (failure === 'HTTP 403') api.manage.setDefaultGraph.mockRejectedValueOnce({response: {status: 403}});
    else api.manage.setDefaultGraph.mockRejectedValueOnce(new Error('response lost'));
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    try {
        render(<Graph />);
        await screen.findByTestId('graph-card-menu');
        fireEvent.click(getDefaultAction());

        const retry = await screen.findByRole('button', {name: 'common.action.retry'});
        expect(warning).toHaveBeenCalledWith('graph.set_default.conflict');
        expect(getDefaultAction()).toHaveAttribute('aria-disabled', 'true');
        fireEvent.click(getDefaultAction());
        expect(api.manage.getDefaultGraph).toHaveBeenCalledTimes(1);

        fireEvent.click(retry);
        await waitFor(() => expect(getDefaultAction()).not.toHaveAttribute('aria-disabled'));
        expect(api.manage.getGraphList).toHaveBeenCalledTimes(3);
        expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1);
    } finally {
        warning.mockRestore();
    }
});

test('ignores a pre-conflict list arriving after the authoritative refresh', async () => {
    let finishOldRead;
    api.manage.getGraphList
        .mockResolvedValueOnce(graphList(false))
        .mockImplementationOnce(() => new Promise(resolve => { finishOldRead = resolve; }))
        .mockResolvedValueOnce(graphList(true));
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: []}});
    let finishWrite;
    api.manage.setDefaultGraph.mockImplementationOnce(() => new Promise(resolve => { finishWrite = resolve; }));
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    try {
        render(<Graph />);
        await screen.findByTestId('graph-card-menu');
        fireEvent.click(getDefaultAction());
        await waitFor(() => expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1));
        fireEvent.keyDown(screen.getByPlaceholderText('graph.search_placeholder'), {key: 'Enter', code: 'Enter'});
        await waitFor(() => expect(api.manage.getGraphList).toHaveBeenCalledTimes(2));

        await act(async () => finishWrite({status: 409}));
        await waitFor(() => expect(screen.getByTestId('graph-card-menu')).toHaveAttribute('data-default', 'true'));
        expect(api.manage.getGraphList).toHaveBeenCalledTimes(3);

        await act(async () => finishOldRead(graphList(false)));
        expect(screen.getByTestId('graph-card-menu')).toHaveAttribute('data-default', 'true');
        expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1);
    } finally {
        warning.mockRestore();
    }
});

test.each([403, 409, 502, null])('recovers an uncertain write (%s) during same-account recheck', async status => {
    const write = Promise.withResolvers();
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: []}});
    api.manage.setDefaultGraph.mockReturnValueOnce(write.promise);
    api.manage.getGraphList
        .mockResolvedValueOnce(graphList(false))
        .mockResolvedValueOnce({status: 503})
        .mockResolvedValueOnce(graphList(true));

    const view = render(<Graph />);
    await screen.findByTestId('graph-card-menu');
    fireEvent.click(getDefaultAction());
    await waitFor(() => expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1));
    const originalAuthContext = mockAuthContext;
    mockAuthContext = {context: null, loading: true};
    view.rerender(<Graph />);
    await act(async () => {
        if (status == null) write.reject(new Error('response lost'));
        else write.resolve({status});
    });

    mockAuthContext = originalAuthContext;
    view.rerender(<Graph />);
    const retry = await screen.findByRole('button', {name: 'common.action.retry'});
    expect(getDefaultAction()).toHaveAttribute('aria-disabled', 'true');
    fireEvent.click(getDefaultAction());
    expect(api.manage.getDefaultGraph).toHaveBeenCalledTimes(1);
    fireEvent.click(retry);
    await waitFor(() => expect(screen.getByTestId('graph-card-menu')).toHaveAttribute('data-default', 'true'));
    expect(api.manage.getGraphList).toHaveBeenCalledTimes(3);
    expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1);
});

test('blocks default actions until the list retry after a successful default write', async () => {
    const write = Promise.withResolvers();
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: []}});
    api.manage.setDefaultGraph.mockReturnValueOnce(write.promise);
    const reconciled = graphList(true);
    reconciled.data.records.push({name: 'graph-b', graphspace: 'space', default: false});
    reconciled.data.total = 2;
    api.manage.getGraphList.mockResolvedValueOnce(graphList(false))
        .mockResolvedValueOnce({status: 503})
        .mockResolvedValueOnce(reconciled);
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    const success = jest.spyOn(message, 'success').mockImplementation(() => {});
    try {
        const view = render(<Graph />);
        await screen.findByTestId('graph-card-menu');
        fireEvent.click(getDefaultAction());
        await waitFor(() => expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1));
        const originalAuthContext = mockAuthContext;
        mockAuthContext = {context: null, loading: true};
        view.rerender(<Graph />);
        await act(async () => write.resolve({status: 200}));

        expect(api.manage.getGraphList).toHaveBeenCalledTimes(2);
        expect(success).not.toHaveBeenCalled();
        mockAuthContext = originalAuthContext;
        view.rerender(<Graph />);
        const retry = screen.getByRole('button', {name: 'common.action.retry'});
        expect(getDefaultAction()).toHaveAttribute('aria-disabled', 'true');
        fireEvent.click(getDefaultAction());
        expect(api.manage.getDefaultGraph).toHaveBeenCalledTimes(1);
        fireEvent.click(retry);
        await waitFor(() => expect(screen.getAllByTestId('graph-card-menu')).toHaveLength(2));
        const [defaultCard, otherCard] = screen.getAllByTestId('graph-card-menu');
        expect(defaultCard).toHaveAttribute('data-default', 'true');
        expect(otherCard).toHaveAttribute('data-default', 'false');
        expect(api.manage.getGraphList).toHaveBeenCalledTimes(3);
        expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1);
        expect(warning).not.toHaveBeenCalled();
    } finally {
        warning.mockRestore();
        success.mockRestore();
    }
});

test.each([200, 409])('ignores status %i after the user change signal before the identity render', async status => {
    const write = Promise.withResolvers();
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: []}});
    api.manage.setDefaultGraph.mockReturnValueOnce(write.promise);
    api.manage.getGraphList.mockResolvedValue(graphList(false));
    setUser({user_name: 'account-a'});
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    const success = jest.spyOn(message, 'success').mockImplementation(() => {});
    const view = render(<Graph />);
    try {
        await screen.findByTestId('graph-card-menu');
        fireEvent.click(getDefaultAction());
        await waitFor(() => expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1));

        // Deliver the real session signal before the auth context's next render.
        await act(async () => {
            setUser({user_name: 'account-b'});
            write.resolve({status});
            await write.promise;
        });
        expect(api.manage.getGraphList).toHaveBeenCalledTimes(1);
        expect(warning).not.toHaveBeenCalled();
        expect(success).not.toHaveBeenCalled();

        mockAuthContext = {...mockAuthContext, identityEpoch: 1};
        view.rerender(<Graph />);
        await waitFor(() => expect(api.manage.getGraphList).toHaveBeenCalledTimes(2));
        expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1);
    } finally {
        view.unmount();
        clearUser();
        warning.mockRestore();
        success.mockRestore();
    }
});

test.each([
    ['another default on a different page', ['graph-a', 'graph-b'], true],
    ['only this default in an array', ['graph-a'], false],
    ['only this default in a legacy response', 'graph-a', false],
])('checks the full default set from an existing default card with %s', async (_name, defaults, repair) => {
    const response = graphList(true);
    response.data.total = repair ? 2 : 1;
    api.manage.getGraphList.mockResolvedValue(response);
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: defaults}});
    api.manage.setDefaultGraph.mockResolvedValue({status: 200});
    const confirm = jest.spyOn(Modal, 'confirm').mockImplementation(() => ({}));
    const info = jest.spyOn(message, 'info').mockImplementation(() => {});
    try {
        render(<Graph />);
        await screen.findByTestId('graph-card-menu');
        expect(api.manage.getDefaultGraph).not.toHaveBeenCalled();
        await act(async () => fireEvent.click(getDefaultAction()));
        expect(api.manage.getDefaultGraph).toHaveBeenCalledTimes(1);
        expect(api.manage.setDefaultGraph).not.toHaveBeenCalled();

        if (repair) {
            expect(confirm).toHaveBeenCalledTimes(1);
            await act(async () => confirm.mock.calls[0][0].onOk());
            expect(api.manage.setDefaultGraph).toHaveBeenCalledTimes(1);
            expect(api.manage.setDefaultGraph).toHaveBeenCalledWith('space', 'graph-a', expect.any(Object));
        } else {
            expect(confirm).not.toHaveBeenCalled();
            expect(info).toHaveBeenCalledWith('graph.set_default.already_default');
            expect(api.manage.getGraphList).toHaveBeenCalledTimes(2);
        }
    } finally {
        confirm.mockRestore();
        info.mockRestore();
    }
});

test('reconciles stale default badges and clears after a singleton preflight without a write', async () => {
    api.manage.getGraphList.mockResolvedValueOnce(graphList(false))
        .mockResolvedValueOnce({status: 503})
        .mockResolvedValueOnce(graphList(true));
    api.manage.getDefaultGraph.mockResolvedValue({status: 200, data: {default_graph: ['graph-a']}});
    render(<Graph />);
    const menu = await screen.findByTestId('graph-card-menu');
    expect(menu).toHaveAttribute('data-default', 'false');
    fireEvent.click(getDefaultAction());

    const retry = await screen.findByRole('button', {name: 'common.action.retry'});
    expect(getDefaultAction()).toHaveAttribute('aria-disabled', 'true');
    expect(api.manage.getGraphList).toHaveBeenLastCalledWith(
        'space', expect.any(Object), {suppressBusinessErrorToast: true}
    );
    fireEvent.click(retry);

    await waitFor(() => expect(menu).toHaveAttribute('data-default', 'true'));
    expect(within(menu).getByRole('menuitem', {name: 'graph.menu.clear_graph'}))
        .toHaveAttribute('aria-disabled', 'true');
    expect(api.manage.getDefaultGraph).toHaveBeenCalledTimes(1);
    expect(api.manage.getGraphList).toHaveBeenCalledTimes(3);
    expect(api.manage.setDefaultGraph).not.toHaveBeenCalled();
});
