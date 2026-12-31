/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import {render} from '@testing-library/react';
import {Modal, Upload, message} from 'antd';
import GraphAnalysisContext from '../../Context';
import {USER_CHANGE_EVENT} from '../../../utils/user';
import {extractWorkbenchGraphContext, WORKBENCH_GRAPH_TARGET_CHANGING} from '../../../utils/workbenchGraphContext';
import ImportData from './index';
import {takePendingCanvasImportWarnings, warnPendingCanvasImportsForTarget} from './pendingCanvasImports';

let mockBeforeUpload;
let mockOnChange;
let mockAction;
let mockCustomRequest;
jest.mock('antd', () => {
    const Upload = ({action, beforeUpload, customRequest, onChange, children}) => {
        mockBeforeUpload = beforeUpload;
        mockOnChange = onChange;
        mockAction = action;
        mockCustomRequest = customRequest;
        return children;
    };
    Upload.LIST_IGNORE = 'LIST_IGNORE';
    return {Upload, Modal: {confirm: jest.fn()}, message: {warning: jest.fn(), success: jest.fn(), error: jest.fn()},
        Button: ({children}) => <button>{children}</button>, Tooltip: ({children}) => children};
});
jest.mock('react-i18next', () => ({useTranslation: () => ({t: key => key})}));
jest.mock('i18next', () => ({t: (key, {graphSpace, graph}) => `${key}: ${graphSpace} / ${graph}`}));
jest.mock('../../../api', () => ({analysis: {getUploadList: jest.fn((space, graph) => `/${space}/${graph}/import`)}}));
jest.mock('../../../api/languageHeader', () => ({
    withLanguageHeader: jest.fn((headers = {}) => ({'Accept-Language': 'en-US', ...headers})),
}));

afterEach(() => {
    window.dispatchEvent(new Event(USER_CHANGE_EVENT));
    jest.clearAllMocks();
});

const sourceScope = {graphSpace: 'DEFAULT', graph: 'g'};
const otherTarget = {graphspace: 'DEFAULT', graph: 'other'};

const confirmUpload = async file => {
    const confirmed = mockBeforeUpload(file);
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    await confirmed;
};

const startUpload = (file, handlers = {}) => {
    const nativeAbort = jest.fn();
    const callbacks = {onProgress: jest.fn(), onSuccess: jest.fn(), onError: jest.fn(), ...handlers};
    const defaultRequest = jest.fn(() => ({abort: nativeAbort}));
    const handle = mockCustomRequest({file, ...callbacks}, {defaultRequest});
    return {...defaultRequest.mock.calls[0][0], callbacks, handle, nativeAbort};
};

test('warns while an older import is still in progress and ignores old callbacks after changing graphs', async () => {
    const onUploadChange = jest.fn();
    render(<GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'g'}}>
        <ImportData buttonEnable onUploadChange={onUploadChange} />
    </GraphAnalysisContext.Provider>);
    const changeGraph = () => window.dispatchEvent(new Event(WORKBENCH_GRAPH_TARGET_CHANGING));

    const queued = {uid: 'queued'};
    await confirmUpload(queued);
    changeGraph();
    expect(takePendingCanvasImportWarnings(otherTarget)).toEqual([]);
    const blockedRequest = jest.fn();
    mockCustomRequest({file: queued}, {defaultRequest: blockedRequest});
    expect(blockedRequest).not.toHaveBeenCalled();

    const first = {uid: 'older'};
    await confirmUpload(first);
    const olderRequest = startUpload(first);
    const next = {uid: 'newer'};
    await confirmUpload(next);
    const nextRequest = startUpload(next);
    const response = {status: 200};
    nextRequest.onSuccess(response);
    expect(nextRequest.callbacks.onSuccess).toHaveBeenCalledWith(response);
    expect(message.warning).not.toHaveBeenCalled();
    changeGraph();
    warnPendingCanvasImportsForTarget(otherTarget);
    expect(message.warning).toHaveBeenCalledWith('analysis.canvas.import_outcome_unknown: DEFAULT / g');

    mockOnChange({file: {...next, status: 'done', response: {status: 200}}});
    expect(onUploadChange).not.toHaveBeenCalled();
    olderRequest.onSuccess({status: 200});
    olderRequest.onSuccess({status: 200});
    changeGraph();
    expect(takePendingCanvasImportWarnings(otherTarget)).toEqual([]);
    expect(message.warning).toHaveBeenCalledTimes(1);
    expect(message.success).toHaveBeenCalledTimes(1);
    expect(message.success).toHaveBeenCalledWith('analysis.canvas.import_outcome_success: DEFAULT / g');

    const last = {uid: 'last'};
    await confirmUpload(last);
    const lastRequest = startUpload(last);
    window.dispatchEvent(new Event(USER_CHANGE_EVENT));
    changeGraph();
    expect(lastRequest.nativeAbort).toHaveBeenCalledTimes(1);
    expect(takePendingCanvasImportWarnings(otherTarget)).toEqual([]);
});

test.each([
    ['business failure', 'onSuccess', [{status: 400}]],
    ['malformed business status', 'onSuccess', [{status: '200'}]],
    ['transport failure', 'onError', [new Error('closed'), {status: 200}]],
])('keeps the original warning after %s', async (_name, event, args) => {
    const view = render(<GraphAnalysisContext.Provider value={sourceScope}>
        <ImportData buttonEnable onUploadChange={jest.fn()} />
    </GraphAnalysisContext.Provider>);
    const file = {uid: 'prewarned'};
    await confirmUpload(file);
    const request = startUpload(file);
    warnPendingCanvasImportsForTarget(otherTarget);
    view.unmount();
    request.handle.abort();

    request[event](...args);
    expect(message.warning).toHaveBeenCalledTimes(1);
    expect(message.success).not.toHaveBeenCalled();
    expect(request.callbacks[event]).not.toHaveBeenCalled();
    expect(takePendingCanvasImportWarnings(otherTarget)).toEqual([]);
});

test.each([
    ['confirmed business success', 'onSuccess', [{status: 200}], 'success'],
    ['business failure on HTTP success', 'onSuccess', [{status: 400}], 'warning'],
    ['non-numeric business status', 'onSuccess', [{status: '200'}], 'warning'],
    ['transport failure', 'onError', [new Error('closed'), {status: 200}], 'warning'],
])('reports one detached outcome for %s without updating the canvas', async (_name, event, args, notice) => {
    const view = render(<GraphAnalysisContext.Provider value={sourceScope}>
        <ImportData buttonEnable onUploadChange={jest.fn()} />
    </GraphAnalysisContext.Provider>);
    const file = {uid: 'unmounting'};
    await confirmUpload(file);
    const request = startUpload(file);
    view.unmount();
    request.handle.abort();
    expect(request.nativeAbort).not.toHaveBeenCalled();
    expect(takePendingCanvasImportWarnings({graphspace: 'DEFAULT', graph: 'g'})).toEqual([]);
    expect(message.warning).not.toHaveBeenCalled();
    expect(message.success).not.toHaveBeenCalled();
    request.onProgress({});
    request[event](...args);
    request[event](...args);
    expect(request.callbacks.onProgress).not.toHaveBeenCalled();
    expect(request.callbacks[event]).not.toHaveBeenCalled();
    expect(message.success).toHaveBeenCalledTimes(notice === 'success' ? 1 : 0);
    expect(message.warning).toHaveBeenCalledTimes(notice === 'warning' ? 1 : 0);
    if (notice === 'success') {
        expect(message.success).toHaveBeenCalledWith('analysis.canvas.import_outcome_success: DEFAULT / g');
    }
    expect(takePendingCanvasImportWarnings(otherTarget)).toEqual([]);
});

test.each([[true], [false]])(
    'reports a superseded import outcome without marking a newer request (newer settled: %s)',
    async newerSettled => {
        render(<GraphAnalysisContext.Provider value={sourceScope}>
            <ImportData buttonEnable onUploadChange={jest.fn()} />
        </GraphAnalysisContext.Provider>);
        const previous = {uid: 'previous'};
        await confirmUpload(previous);
        const previousRequest = startUpload(previous);
        const newer = {uid: 'newer'};
        await confirmUpload(newer);
        const newerRequest = startUpload(newer);
        if (newerSettled) newerRequest.onSuccess({status: 200});

        previousRequest.onSuccess({status: 200});
        expect(message.success).toHaveBeenCalledTimes(1);
        expect(message.warning).not.toHaveBeenCalled();
        expect(takePendingCanvasImportWarnings(otherTarget)).toEqual(newerSettled ? [] : [sourceScope]);
    }
);

test.each([
    ['confirmed response only', false, 200, 0, 1],
    ['confirmed response with another pending import', true, 200, 1, 1],
    ['business failure with another pending import', true, 400, 1, 0],
])('reports a %s before the new route renders', async (_name, hasOtherRequest, status, warnings, successes) => {
    const initialUrl = window.location.href;
    const initialState = window.history.state;
    const onUploadChange = jest.fn();
    window.history.replaceState(null, '', '/gremlin/DEFAULT/g');
    try {
        render(<GraphAnalysisContext.Provider value={sourceScope}>
            <ImportData buttonEnable onUploadChange={onUploadChange} />
        </GraphAnalysisContext.Provider>);
        const response = {status};
        let previousRequest;
        if (hasOtherRequest) {
            const previous = {uid: 'previous'};
            await confirmUpload(previous);
            previousRequest = startUpload(previous);
        }
        const newer = {uid: 'newer'};
        await confirmUpload(newer);
        const onSuccess = () => mockOnChange({file: {...newer, status: 'done', response}});
        const newerRequest = startUpload(newer, {onSuccess});

        window.history.replaceState(null, '', '/gremlin/DEFAULT/other');
        newerRequest.onSuccess(response);
        expect(onUploadChange).not.toHaveBeenCalled();
        expect(message.warning).toHaveBeenCalledTimes(warnings);
        expect(message.success).toHaveBeenCalledTimes(successes);
        expect(takePendingCanvasImportWarnings(otherTarget)).toEqual([]);
        previousRequest?.onError(new Error('closed'));
        expect(message.warning).toHaveBeenCalledTimes(warnings);
        expect(message.success).toHaveBeenCalledTimes(successes);
    }
    finally {
        window.history.replaceState(initialState, '', initialUrl);
    }
});

test('clears and aborts a previously warned request on an identity change', async () => {
    const view = render(<GraphAnalysisContext.Provider value={sourceScope}>
        <ImportData buttonEnable onUploadChange={jest.fn()} />
    </GraphAnalysisContext.Provider>);
    const file = {uid: 'identity'};
    await confirmUpload(file);
    const request = startUpload(file);
    warnPendingCanvasImportsForTarget(otherTarget);
    view.unmount();
    request.handle.abort();
    window.dispatchEvent(new Event(USER_CHANGE_EVENT));
    expect(request.nativeAbort).toHaveBeenCalledTimes(1);
    request.onSuccess({status: 200});
    expect(request.callbacks.onSuccess).not.toHaveBeenCalled();
    expect(message.warning).toHaveBeenCalledTimes(1);
    expect(message.success).not.toHaveBeenCalled();
    expect(takePendingCanvasImportWarnings(otherTarget)).toEqual([]);
});

test.each([
    ['history to a different graph', '/algorithms/DEFAULT/other?engine=olap', 'history', 1],
    ['link to a different graph', '/graphspace/space_b/graph/other/meta', 'link', 1],
    ['history to explicit graph selection', '/gremlin?selectGraphspace=space_b', 'history', 1],
    ['history to a different GraphSpace schema', '/graphspace/space_b/schema', 'history', 1],
    ['link to a different GraphSpace graph list', '/graphspace/space_b', 'link', 1],
    ['toolbar then history and teardown', '/gremlin/DEFAULT/other', 'toolbar', 1],
    ['link within the same graph', '/algorithms/DEFAULT/g?engine=olap', 'link', 0],
    ['link to the current GraphSpace schema', '/graphspace/DEFAULT/schema', 'link', 0],
    ['history to the current GraphSpace graph list', '/graphspace/DEFAULT', 'history', 0],
    ['link away without a graph target', '/profile', 'link', 0],
])('scopes the active upload warning for %s', async (_name, pathname, navigation, warningCount) => {
    const initialUrl = window.location.href;
    const initialState = window.history.state;
    window.history.replaceState(null, '', '/gremlin/DEFAULT/g');
    const onUploadChange = jest.fn();
    const view = render(<GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'g'}}>
        <ImportData buttonEnable onUploadChange={onUploadChange} />
    </GraphAnalysisContext.Provider>);
    try {
        const file = {uid: 'upload'};
        await confirmUpload(file);
        const request = startUpload(file);
        if (navigation === 'toolbar') {
            window.dispatchEvent(new Event(WORKBENCH_GRAPH_TARGET_CHANGING));
        }
        window.history.replaceState(null, '', pathname);
        const target = extractWorkbenchGraphContext(window.location.pathname, window.location.search);
        if (navigation !== 'link') {
            window.dispatchEvent(new PopStateEvent('popstate'));
            if (warningCount) {
                mockOnChange({file: {...file, status: 'done', response: {status: 200}}});
                expect(onUploadChange).not.toHaveBeenCalled();
            }
        }
        view.unmount();
        request.handle.abort();
        expect(takePendingCanvasImportWarnings(target)).toHaveLength(warningCount);
    }
    finally {
        window.history.replaceState(initialState, '', initialUrl);
    }
});

test('requires confirmation and cancels upload if the graph changes', async () => {
    const view = render(<GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'one'}}>
        <ImportData buttonEnable onUploadChange={jest.fn()} />
    </GraphAnalysisContext.Provider>);

    const cancelled = mockBeforeUpload({uid: 'cancelled'});
    Modal.confirm.mock.calls.at(-1)[0].onCancel();
    expect(await cancelled).toBe(Upload.LIST_IGNORE);

    const accepted = mockBeforeUpload({uid: 'accepted'});
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await accepted).toBe(true);

    const stale = mockBeforeUpload({uid: 'stale'});
    view.rerender(<GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'two'}}>
        <ImportData buttonEnable onUploadChange={jest.fn()} />
    </GraphAnalysisContext.Provider>);
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await stale).toBe(Upload.LIST_IGNORE);
    expect(message.warning).toHaveBeenCalledWith('analysis.canvas.import_scope_changed');

    const abandoned = mockBeforeUpload({uid: 'abandoned'});
    view.unmount();
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await abandoned).toBe(Upload.LIST_IGNORE);
});

test('ignores deferred upload events after changing graph, including returning to the original graph', async () => {
    const onUploadChange = jest.fn();
    const renderScope = graph => <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph}}>
        <ImportData buttonEnable onUploadChange={onUploadChange} />
    </GraphAnalysisContext.Provider>;
    const view = render(renderScope('A'));
    const fileA = {uid: 'file-A'};
    const startA = mockBeforeUpload(fileA);
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await startA).toBe(true);
    mockOnChange({file: {uid: 'file-A', status: 'uploading'}});
    expect(onUploadChange).toHaveBeenCalledTimes(1);

    view.rerender(renderScope('B'));
    expect(mockAction(fileA)).toBe('/DEFAULT/A/import');
    onUploadChange.mockClear();
    mockOnChange({file: {uid: 'file-A', status: 'uploading'}});
    mockOnChange({file: {uid: 'file-A', status: 'done', response: {status: 200, data: {vertices: ['A']}}}});
    mockOnChange({file: {uid: 'file-A', status: 'done', response: {status: 400, message: 'A failed'}}});
    mockOnChange({file: {uid: 'file-A', status: 'error', response: {message: 'A failed'}}});
    expect(onUploadChange).not.toHaveBeenCalled();
    expect(message.success).not.toHaveBeenCalled();
    expect(message.error).not.toHaveBeenCalled();

    const startB = mockBeforeUpload({uid: 'file-B'});
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await startB).toBe(true);
    mockOnChange({file: {uid: 'file-B', status: 'uploading'}});
    mockOnChange({file: {uid: 'file-B', status: 'done', response: {status: 200, data: {vertices: ['B']}}}});
    expect(onUploadChange).toHaveBeenCalledTimes(2);
    expect(onUploadChange.mock.calls[1][2]).toEqual({vertices: ['B']});

    view.rerender(renderScope('A'));
    onUploadChange.mockClear();
    mockOnChange({file: {uid: 'file-A', status: 'done', response: {status: 200, data: {vertices: ['A']}}}});
    expect(onUploadChange).not.toHaveBeenCalled();
});

test('a pending confirmation is invalidated even if the original graph is selected again', async () => {
    const renderScope = graph => <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph}}>
        <ImportData buttonEnable onUploadChange={jest.fn()} />
    </GraphAnalysisContext.Provider>;
    const view = render(renderScope('A'));
    const pending = mockBeforeUpload({uid: 'file-A'});
    view.rerender(renderScope('B'));
    view.rerender(renderScope('A'));
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await pending).toBe(Upload.LIST_IGNORE);
});

test('an earlier upload in the same graph cannot replace the latest confirmed upload', async () => {
    const onUploadChange = jest.fn();
    render(<GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'A'}}>
        <ImportData buttonEnable onUploadChange={onUploadChange} />
    </GraphAnalysisContext.Provider>);
    for (const uid of ['older', 'newer']) {
        const pending = mockBeforeUpload({uid});
        Modal.confirm.mock.calls.at(-1)[0].onOk();
        expect(await pending).toBe(true);
    }
    mockOnChange({file: {uid: 'older', status: 'done', response: {status: 200, data: {vertices: ['old']}}}});
    expect(onUploadChange).not.toHaveBeenCalled();
    mockOnChange({file: {uid: 'newer', status: 'done', response: {status: 200, data: {vertices: ['new']}}}});
    expect(onUploadChange.mock.calls[0][2]).toEqual({vertices: ['new']});
});

test('account changes invalidate pending confirmation and in-flight upload results', async () => {
    const onUploadChange = jest.fn();
    render(<GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'A'}}>
        <ImportData buttonEnable onUploadChange={onUploadChange} />
    </GraphAnalysisContext.Provider>);
    const first = mockBeforeUpload({uid: 'first'});
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await first).toBe(true);
    const pending = mockBeforeUpload({uid: 'pending'});
    window.dispatchEvent(new Event(USER_CHANGE_EVENT));
    mockOnChange({file: {uid: 'first', status: 'uploading'}});
    mockOnChange({file: {uid: 'first', status: 'done', response: {status: 200, data: {vertices: ['old']}}}});
    expect(onUploadChange).not.toHaveBeenCalled();
    Modal.confirm.mock.calls.at(-1)[0].onOk();
    expect(await pending).toBe(Upload.LIST_IGNORE);
});

test('forwards Accept-Language header on canvas import upload', async () => {
    render(<GraphAnalysisContext.Provider value={sourceScope}>
        <ImportData buttonEnable onUploadChange={jest.fn()} />
    </GraphAnalysisContext.Provider>);
    const file = {uid: 'lang-file'};
    await confirmUpload(file);
    const request = startUpload(file, {headers: {'X-Custom': '1'}});
    expect(request.headers).toEqual({
        'Accept-Language': 'en-US',
        'X-Custom': '1',
    });
});
