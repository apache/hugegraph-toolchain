/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

import {act, cleanup, fireEvent, render, screen, waitFor} from '@testing-library/react';
import {MemoryRouter} from 'react-router-dom';
import * as api from '../api/index';
import {AuthContextProvider, useAuthContext} from './AuthContext';
import {AUTH_REVALIDATE_EVENT} from '../utils/authEvents';
import {setUser} from '../utils/user';

jest.mock('../api/index', () => ({
    auth: {
        context: jest.fn(),
    },
}));

const response = capabilities => ({
    status: 200,
    data: {
        schema_version: 1,
        context_version: capabilities.join('-') || 'none',
        mode: 'PD',
        role: 'USER',
        username: 'alice',
        capabilities,
        actions: {},
        scopes: {},
    },
});

const deferred = () => {
    let resolve;
    const promise = new Promise(done => {
        resolve = done;
    });
    return {promise, resolve};
};

const Probe = () => {
    const {loading, error, context, hasCapability, refresh} = useAuthContext();
    return (
        <div>
            <button onClick={() => refresh()}>Refresh context</button>
            <span>{loading ? 'loading' : context?.context_version ?? 'no-context'}</span>
            {error && <span>context-error</span>}
            {hasCapability('operations_health_read') && <span>operations</span>}
        </div>
    );
};

const renderProvider = () => render(
    <MemoryRouter
        initialEntries={['/navigation']}
        future={{v7_startTransition: true, v7_relativeSplatPath: true}}
    >
        <AuthContextProvider>
            <Probe />
        </AuthContextProvider>
    </MemoryRouter>
);

beforeEach(() => {
    jest.useFakeTimers({doNotFake: ['queueMicrotask']});
    sessionStorage.clear();
    api.auth.context.mockReset();
});

afterEach(() => {
    cleanup();
    jest.useRealTimers();
});

test('loads capabilities from the server context without role inference', async () => {
    setUser({id: 'alice', is_superadmin: false});
    api.auth.context.mockResolvedValue(response(['operations_health_read']));

    renderProvider();

    expect(await screen.findByText('operations')).toBeInTheDocument();
    expect(api.auth.context).toHaveBeenCalledTimes(1);
});

test('ignores an old response after the same username logs in again', async () => {
    const oldRequest = deferred();
    const currentRequest = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockReturnValueOnce(oldRequest.promise)
        .mockReturnValueOnce(currentRequest.promise);
    renderProvider();

    await waitFor(() => expect(api.auth.context).toHaveBeenCalledTimes(1));
    act(() => setUser({id: 'alice'}));
    await waitFor(() => expect(api.auth.context).toHaveBeenCalledTimes(2));
    await act(async () => {
        currentRequest.resolve(response([]));
    });
    expect(await screen.findByText('none')).toBeInTheDocument();

    await act(async () => {
        oldRequest.resolve(response(['operations_health_read']));
    });
    expect(screen.queryByText('operations')).not.toBeInTheDocument();
    expect(screen.getByText('none')).toBeInTheDocument();
});

test('forces a fresh context after a 403 and applies a downgrade', async () => {
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockResolvedValueOnce(response([]));
    renderProvider();
    expect(await screen.findByText('operations')).toBeInTheDocument();

    await act(async () => {
        window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT));
    });

    await waitFor(() => expect(api.auth.context).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText('operations'))
        .not.toBeInTheDocument());
});

test('coalesces a same-turn 403 burst and immediately hides capabilities', async () => {
    const pending = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValue(response([]))
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockReturnValueOnce(pending.promise);
    renderProvider();
    expect(await screen.findByText('operations')).toBeInTheDocument();

    await act(async () => {
        for (let index = 0; index < 3; index += 1) {
            window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT));
        }
    });

    expect(api.auth.context).toHaveBeenCalledTimes(2);
    expect(screen.getByText('loading')).toBeInTheDocument();
    expect(screen.queryByText('operations')).not.toBeInTheDocument();
    await act(async () => pending.resolve(response([])));
    expect(screen.getByText('none')).toBeInTheDocument();

    await act(async () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT)));
    expect(api.auth.context).toHaveBeenCalledTimes(3);
});

test('bounds replacement checks for 403s delivered in separate tasks', async () => {
    const first = deferred();
    const trailing = deferred();
    const newest = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockReturnValueOnce(first.promise)
        .mockReturnValueOnce(trailing.promise)
        .mockReturnValueOnce(newest.promise);
    renderProvider();
    expect(await screen.findByText('operations')).toBeInTheDocument();

    const forbidden = () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT));
    await act(async () => forbidden());
    expect(api.auth.context).toHaveBeenCalledTimes(2);
    await act(async () => {
        window.setTimeout(forbidden, 5);
        window.setTimeout(forbidden, 22);
        window.setTimeout(forbidden, 40);
        jest.advanceTimersByTime(5);
    });
    expect(api.auth.context).toHaveBeenCalledTimes(2);
    expect(api.auth.context.mock.calls[1][0].signal.aborted).toBe(true);
    expect(screen.getByText('loading')).toBeInTheDocument();
    expect(screen.queryByText('operations')).not.toBeInTheDocument();
    await act(async () => jest.advanceTimersByTime(39));
    expect(api.auth.context).toHaveBeenCalledTimes(2);
    await act(async () => jest.advanceTimersByTime(1));
    expect(api.auth.context).toHaveBeenCalledTimes(3);
    await act(async () => first.resolve(response(['operations_health_read'])));
    expect(screen.queryByText('operations')).not.toBeInTheDocument();
    expect(screen.getByText('loading')).toBeInTheDocument();

    await act(async () => forbidden());
    expect(api.auth.context.mock.calls[2][0].signal.aborted).toBe(true);
    expect(api.auth.context).toHaveBeenCalledTimes(3);
    await act(async () => jest.advanceTimersByTime(40));
    expect(api.auth.context).toHaveBeenCalledTimes(4);
    await act(async () => trailing.resolve(response(['operations_health_read'])));
    expect(screen.getByText('loading')).toBeInTheDocument();
    expect(screen.queryByText('operations')).not.toBeInTheDocument();

    await act(async () => newest.resolve(response([])));
    expect(screen.getByText('none')).toBeInTheDocument();
});

test('does not show a context error when the obsolete request is canceled', async () => {
    const canceled = jest.fn();
    const latest = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockImplementationOnce(({signal} = {}) => new Promise((_, reject) => {
            signal?.addEventListener('abort', () => {
                canceled();
                reject(new Error('Canceled'));
            }, {once: true});
        }))
        .mockReturnValueOnce(latest.promise);
    renderProvider();
    expect(await screen.findByText('operations')).toBeInTheDocument();

    const forbidden = () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT));
    await act(async () => forbidden());
    await act(async () => forbidden());
    expect(canceled).toHaveBeenCalledTimes(1);
    expect(screen.getByText('loading')).toBeInTheDocument();
    expect(screen.queryByText('context-error')).not.toBeInTheDocument();
    await act(async () => jest.advanceTimersByTime(40));
    await act(async () => latest.resolve(response([])));
    expect(screen.getByText('none')).toBeInTheDocument();
    expect(screen.queryByText('context-error')).not.toBeInTheDocument();
});

test('does not reuse a context request started before the 403', async () => {
    const oldRequest = deferred();
    const revalidation = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockReturnValueOnce(oldRequest.promise)
        .mockReturnValueOnce(revalidation.promise);
    renderProvider();
    expect(api.auth.context).toHaveBeenCalledTimes(1);

    await act(async () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT)));
    expect(api.auth.context).toHaveBeenCalledTimes(2);
    await act(async () => oldRequest.resolve(response(['operations_health_read'])));
    expect(screen.getByText('loading')).toBeInTheDocument();
    expect(screen.queryByText('operations')).not.toBeInTheDocument();
    await act(async () => revalidation.resolve(response([])));
    expect(screen.getByText('none')).toBeInTheDocument();
});

test('does not reuse another identity’s pending 403 revalidation', async () => {
    const oldRevalidation = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValue(response([]))
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockReturnValueOnce(oldRevalidation.promise)
        .mockResolvedValueOnce(response([]));
    renderProvider();
    expect(await screen.findByText('operations')).toBeInTheDocument();
    await act(async () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT)));
    await act(async () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT)));
    await act(async () => setUser({id: 'bob'}));
    await act(async () => jest.advanceTimersByTime(40));
    expect(api.auth.context).toHaveBeenCalledTimes(3);
    expect(screen.getByText('none')).toBeInTheDocument();

    await act(async () => oldRevalidation.resolve(response(['operations_health_read'])));
    expect(screen.queryByText('operations')).not.toBeInTheDocument();
});

test('manual refresh starts a new request during 403 revalidation', async () => {
    const oldRevalidation = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockReturnValueOnce(oldRevalidation.promise)
        .mockResolvedValueOnce(response([]));
    renderProvider();
    expect(await screen.findByText('operations')).toBeInTheDocument();
    await act(async () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT)));
    await act(async () => fireEvent.click(screen.getByRole('button', {name: 'Refresh context'})));

    expect(api.auth.context).toHaveBeenCalledTimes(3);
    await act(async () => oldRevalidation.resolve(response(['operations_health_read'])));
    expect(screen.queryByText('operations')).not.toBeInTheDocument();
    expect(screen.getByText('none')).toBeInTheDocument();
});

test('a settled manual refresh supersedes a scheduled 403 replacement', async () => {
    const oldRevalidation = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValue(response(['operations_health_read']))
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockReturnValueOnce(oldRevalidation.promise)
        .mockResolvedValueOnce(response(['operations_health_read']));
    renderProvider();
    const forbidden = () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT));
    expect(await screen.findByText('operations')).toBeInTheDocument();
    await act(async () => forbidden());
    await act(async () => forbidden());
    await act(async () => fireEvent.click(screen.getByRole('button', {name: 'Refresh context'})));
    expect(screen.getByText('operations')).toBeInTheDocument();

    await act(async () => oldRevalidation.resolve(response([])));
    await act(async () => jest.advanceTimersByTime(40));
    expect(screen.getByText('operations')).toBeInTheDocument();
    expect(api.auth.context).toHaveBeenCalledTimes(3);
});

test.each([false, true])('queued 403 revalidation respects a later manual request (second 403: %s)', async later403 => {
    const manual = deferred();
    const trailing = deferred();
    setUser({id: 'alice'});
    api.auth.context
        .mockResolvedValueOnce(response(['operations_health_read']))
        .mockReturnValueOnce(manual.promise)
        .mockReturnValueOnce(trailing.promise);
    renderProvider();
    const forbidden = () => window.dispatchEvent(new CustomEvent(AUTH_REVALIDATE_EVENT));
    expect(await screen.findByText('operations')).toBeInTheDocument();
    await act(async () => {
        forbidden();
        fireEvent.click(screen.getByRole('button', {name: 'Refresh context'}));
        if (later403) forbidden();
    });
    expect(api.auth.context).toHaveBeenCalledTimes(later403 ? 3 : 2);

    await act(async () => manual.resolve(response(['operations_health_read'])));
    if (later403) {
        expect(screen.queryByText('operations')).not.toBeInTheDocument();
        await act(async () => trailing.resolve(response([])));
        expect(screen.getByText('none')).toBeInTheDocument();
    }
    else {
        expect(screen.getByText('operations')).toBeInTheDocument();
    }
});

test('does not request an auth context for an anonymous browser state', async () => {
    renderProvider();

    expect(await screen.findByText('no-context')).toBeInTheDocument();
    expect(api.auth.context).not.toHaveBeenCalled();
});
