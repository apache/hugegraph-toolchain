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

import {act, fireEvent, render, renderHook, screen, waitFor} from '@testing-library/react';
import {message} from 'antd';
import {MemoryRouter, Route, Routes, useParams} from 'react-router-dom';
import {EditVertexLayer} from './Vertex/EditLayer';
import {EditEdgeLayer} from './Edge/EditLayer';
import {EditPropertyLayer} from './Property/EditLayer';
import useSchemaSave from './common/useSchemaSave';
import * as api from '../../api';
import PropertyTable from './Property';
import {AuthContextProvider} from '../../auth/AuthContext';
import {useGraphspaceAccess} from '../../auth/graphspaceAccess';
import {AUTH_REVALIDATE_EVENT} from '../../utils/authEvents';
import {setUser, USER_CHANGE_EVENT} from '../../utils/user';

jest.mock('react-i18next', () => ({
    initReactI18next: {type: '3rdParty', init: jest.fn()},
    useTranslation: () => ({t: key => key}),
}));

jest.mock('../../api', () => ({
    auth: {context: jest.fn()},
    manage: {
        getMetaVertex: jest.fn(),
        getMetaEdge: jest.fn(),
        getMetaEdgeList: jest.fn(),
        addMetaProperty: jest.fn(),
        getMetaPropertyList: jest.fn(),
    },
}));

jest.mock('../../components/ColorSelect', () => ({
    InputColorSelect: () => <input aria-label='color' />,
}));
jest.mock('../../components/IconSelect', () => () => <input aria-label='icon' />);
jest.mock('./common/RelateProperty', () => () => <div>properties</div>);
jest.mock('./common/RelatePropertyIndex', () => () => <div>indexes</div>);

beforeEach(() => {
    jest.clearAllMocks();
    sessionStorage.clear();
    window.matchMedia = jest.fn().mockImplementation(query => ({
        matches: false,
        media: query,
        addListener: jest.fn(),
        removeListener: jest.fn(),
        addEventListener: jest.fn(),
        removeEventListener: jest.fn(),
    }));
    api.manage.getMetaEdgeList.mockResolvedValue({status: 200, data: {records: []}});
});

afterEach(() => jest.restoreAllMocks());

test('vertex detail failure ends loading, disables submit and retries', async () => {
    api.manage.getMetaVertex
        .mockRejectedValueOnce(new Error('offline'))
        .mockResolvedValueOnce({
            status: 200,
            data: {
                name: 'person', properties: [], property_indexes: [],
                id_strategy: 'AUTOMATIC', primaryKeys: [],
            },
        });

    render(
        <EditVertexLayer
            visible
            onCancle={jest.fn()}
            graphspace='DEFAULT'
            graph='hugegraph'
            name='person'
            propertyList={[]}
        />
    );

    expect(await screen.findByText('schema.vertex.detail_failed')).toBeInTheDocument();
    expect(screen.getByRole('button', {name: 'OK'})).toBeDisabled();
    fireEvent.click(screen.getByRole('button', {name: 'schema.retry'}));
    await waitFor(() => expect(api.manage.getMetaVertex).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.getByRole('button', {name: 'OK'})).toBeEnabled());
});

test('edge detail failure ends loading, disables submit and retries', async () => {
    api.manage.getMetaEdge
        .mockResolvedValueOnce({status: 500})
        .mockResolvedValueOnce({
            status: 200,
            data: {
                name: 'knows', properties: [], property_indexes: [],
                link_multi_times: false, edgelabel_type: 'NORMAL',
            },
        });

    render(
        <EditEdgeLayer
            visible
            onCancle={jest.fn()}
            graphspace='DEFAULT'
            graph='hugegraph'
            name='knows'
            propertyList={[]}
            vertexList={[]}
        />
    );

    expect(await screen.findByText('schema.edge.detail_failed')).toBeInTheDocument();
    expect(screen.getByRole('button', {name: 'OK'})).toBeDisabled();
    fireEvent.click(screen.getByRole('button', {name: 'schema.retry'}));
    await waitFor(() => expect(api.manage.getMetaEdge).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.getByRole('button', {name: 'OK'})).toBeEnabled());
    expect(screen.getByRole('combobox', {name: 'schema.edge.form.arrow_style'}))
        .toBeInTheDocument();
});

test('property form explains its read and write contract with examples', () => {
    render(
        <EditPropertyLayer
            visible
            onCancle={jest.fn()}
            graphspace='DEFAULT'
            graph='hugegraph'
            refresh={jest.fn()}
        />
    );

    expect(screen.getByPlaceholderText('schema.property.form.name_placeholder'))
        .toBeInTheDocument();
    expect(screen.getByLabelText(
        'schema.property.form.name: schema.property.form.name_help'
    )).toBeInTheDocument();
    expect(screen.getByLabelText(
        'schema.property.form.type: schema.property.form.type_help'
    )).toBeInTheDocument();
    expect(screen.getByLabelText(
        'schema.property.form.cardinality: schema.property.form.cardinality_help'
    ))
        .toBeInTheDocument();
});

test.each([
    ['network failure', ({reject}) => reject(new Error('offline')), 'common.msg.operation_failed'],
    ['HTTP failure', ({resolve}) => resolve({status: 503, message: 'Save unavailable'}), 'Save unavailable'],
    ['HTTP 401', ({reject}) => reject({
        response: {status: 401, data: {status: 401, message: 'Schema write denied'}},
    }), 'Schema write denied'],
    ['business 401', ({reject}) => reject({
        status: 200, data: {status: 401, message: 'Schema write denied'},
    }), 'Schema write denied'],
])('unlocks a schema save after %s and retries the draft', async (_, fail, expectedError) => {
    const error = jest.spyOn(message, 'error').mockImplementation(() => {});
    jest.spyOn(message, 'success').mockImplementation(() => {});
    const draft = {name: 'person'};
    const validation = Promise.withResolvers();
    const pending = Promise.withResolvers();
    const form = {validateFields: jest.fn(() => validation.promise)};
    const save = jest.fn().mockReturnValueOnce(pending.promise).mockResolvedValueOnce({status: 200});
    const onCancel = jest.fn();
    const refresh = jest.fn();
    const {result} = renderHook(() => useSchemaSave({
        form, save, onCancel, refresh, successKey: 'common.add_success',
    }));

    let firstSave;
    await act(async () => {
        firstSave = result.current.submit();
        await result.current.submit();
    });
    expect(result.current.loading).toBe(true);
    expect(form.validateFields).toHaveBeenCalledTimes(1);
    expect(save).not.toHaveBeenCalled();
    await act(async () => validation.resolve(draft));
    expect(save).toHaveBeenCalledWith(draft, {suppressBusinessErrorToast: true, suppressAnonymousResourceToast: true});
    await act(async () => {
        fail(pending);
        await firstSave;
    });
    expect(result.current.loading).toBe(false);
    expect(error).toHaveBeenCalledWith(expectedError);
    expect(error).toHaveBeenCalledTimes(1);
    expect(onCancel).not.toHaveBeenCalled();
    expect(refresh).not.toHaveBeenCalled();

    await act(async () => result.current.submit());
    expect(save.mock.calls).toEqual([
        [draft, {suppressBusinessErrorToast: true, suppressAnonymousResourceToast: true}],
        [draft, {suppressBusinessErrorToast: true, suppressAnonymousResourceToast: true}],
    ]);
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(result.current.loading).toBe(false);
});


const PropertyTableWithAccess = () => {
    const {graphspace} = useParams();
    const {canWrite} = useGraphspaceAccess(graphspace);
    return <PropertyTable canWrite={canWrite} />;
};

const permissions = (write_graphspaces = ['space']) => ({
    status: 200,
    data: {mode: 'PD', role: 'USER', capabilities: [], scopes: {write_graphspaces}},
});

const renderPropertyTable = () => render(
    <MemoryRouter initialEntries={['/space/graph']}>
        <AuthContextProvider>
            <Routes>
                <Route path='/:graphspace/:graph' element={<PropertyTableWithAccess />} />
            </Routes>
        </AuthContextProvider>
    </MemoryRouter>
);

const openPropertyDraft = async () => {
    fireEvent.click(await screen.findByRole('button', {name: 'common.action.create'}));
    const draft = await screen.findByPlaceholderText('schema.property.form.name_placeholder');
    fireEvent.change(draft, {target: {value: 'draft_key'}});
    return draft;
};

test('keeps a property draft during a permission refresh and allows retry after access returns', async () => {
    setUser({id: 'alice'});
    const refresh = Promise.withResolvers();
    api.auth.context.mockResolvedValueOnce(permissions()).mockReturnValueOnce(refresh.promise);
    api.manage.getMetaPropertyList.mockResolvedValue({status: 200, data: {records: [], total: 0}});
    api.manage.addMetaProperty.mockImplementationOnce(() => {
        window.dispatchEvent(new Event(AUTH_REVALIDATE_EVENT));
        return Promise.reject({response: {status: 403, data: {message: 'Write denied'}}});
    }).mockResolvedValueOnce({status: 200});
    const error = jest.spyOn(message, 'error').mockImplementation(() => {});
    jest.spyOn(message, 'success').mockImplementation(() => {});

    renderPropertyTable();
    const draft = await openPropertyDraft();
    const submit = screen.getByRole('button', {name: 'schema.property.create'});
    act(() => {
        fireEvent.click(submit);
        fireEvent.click(submit);
    });

    await waitFor(() => expect(error).toHaveBeenCalledWith('Write denied'));
    expect(screen.getByPlaceholderText('schema.property.form.name_placeholder')).toBe(draft);
    expect(draft).toHaveValue('draft_key');
    expect(submit).toBeDisabled();
    expect(api.manage.addMetaProperty).toHaveBeenCalledTimes(1);

    await act(async () => refresh.resolve(permissions()));
    expect(submit).toBeEnabled();
    fireEvent.click(submit);
    await waitFor(() => expect(api.manage.addMetaProperty).toHaveBeenCalledTimes(2));
    expect(api.manage.addMetaProperty.mock.calls[1][2]).toEqual({
        name: 'draft_key', data_type: 'TEXT', cardinality: 'SINGLE',
    });
});

test.each(['confirmed write denial', 'account change'])('discards a schema draft on %s', async reason => {
    setUser({id: 'alice'});
    const refresh = Promise.withResolvers();
    api.auth.context.mockResolvedValueOnce(permissions()).mockReturnValueOnce(refresh.promise);
    api.manage.getMetaPropertyList.mockResolvedValue({status: 200, data: {records: [], total: 0}});

    renderPropertyTable();
    await openPropertyDraft();

    if (reason === 'account change') {
        act(() => setUser({id: 'bob'}));
        await waitFor(() => expect(screen.queryByPlaceholderText('schema.property.form.name_placeholder'))
            .not.toBeInTheDocument());
        await act(async () => refresh.resolve(permissions()));
        fireEvent.click(await screen.findByRole('button', {name: 'common.action.create'}));
        expect(await screen.findByPlaceholderText('schema.property.form.name_placeholder')).toHaveValue('');
    }
    else {
        act(() => window.dispatchEvent(new Event(AUTH_REVALIDATE_EVENT)));
        await act(async () => refresh.resolve(permissions([])));
        expect(screen.queryByPlaceholderText('schema.property.form.name_placeholder')).not.toBeInTheDocument();
        expect(screen.queryByRole('button', {name: 'common.action.create'})).not.toBeInTheDocument();
    }
});

test('ignores an old schema save after scope changes without unlocking the new save', async () => {
    const first = Promise.withResolvers();
    const second = Promise.withResolvers();
    const form = {validateFields: jest.fn().mockResolvedValue({name: 'person'})};
    const save = jest.fn().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    const onCancel = jest.fn();
    const refresh = jest.fn();
    const success = jest.spyOn(message, 'success').mockImplementation(() => {});
    const {result, rerender} = renderHook(
        ({scope}) => useSchemaSave({form, save, onCancel, refresh, scope}),
        {initialProps: {scope: 'first'}}
    );

    await act(async () => { result.current.submit(); });
    expect(result.current.loading).toBe(true);
    rerender({scope: 'second'});
    expect(result.current.loading).toBe(false);
    await act(async () => { result.current.submit(); });
    expect(save).toHaveBeenCalledTimes(2);

    await act(async () => first.resolve({status: 200}));
    expect(result.current.loading).toBe(true);
    expect(success).not.toHaveBeenCalled();
    expect(onCancel).not.toHaveBeenCalled();
    expect(refresh).not.toHaveBeenCalled();

    await act(async () => second.resolve({status: 200}));
    expect(result.current.loading).toBe(false);
    expect(success).toHaveBeenCalledTimes(1);
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(refresh).toHaveBeenCalledTimes(1);
});

test.each(['permissions lost', 'account change'])('does not send a validated schema save after %s', async reason => {
    const fields = Promise.withResolvers();
    const form = {validateFields: jest.fn(() => fields.promise)};
    const save = jest.fn();
    const {result, rerender} = renderHook(
        ({disabled}) => useSchemaSave({form, save, disabled}),
        {initialProps: {disabled: false}}
    );

    await act(async () => { result.current.submit(); });
    if (reason === 'permissions lost') {
        rerender({disabled: true});
    }
    else {
        act(() => window.dispatchEvent(new Event(USER_CHANGE_EVENT)));
    }
    await act(async () => fields.resolve({name: 'person'}));
    expect(result.current.loading).toBe(false);
    expect(save).not.toHaveBeenCalled();
});
