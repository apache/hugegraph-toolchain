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
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import {useEffect} from 'react';
import {fireEvent, render, screen, within, waitFor} from '@testing-library/react';
import {MemoryRouter} from 'react-router-dom';
import JSONbig from 'json-bigint';
import GraphAnalysisContext from '../../Context';
import AsyncTaskDetail from './index';

jest.mock('../../../api/index', () => ({
    analysis: {
        deleteAsyncTask: jest.fn(),
        abortAsyncTask: jest.fn(),
    },
}));
const mockLoadInlineResult = jest.fn();
jest.mock('../Result', () => ({
    AsyncTaskResultContent: ({graphspace, graph, taskId}) => {
        useEffect(() => {
            mockLoadInlineResult(graphspace, graph, taskId);
        }, [graphspace, graph, taskId]);
        return <div data-testid="inline-result">result {String(taskId)}</div>;
    },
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

const refreshList = jest.fn();
const detail = (record = {}, context = {}, props = {}) => (
    <MemoryRouter future={{v7_startTransition: true, v7_relativeSplatPath: true}}>
        <GraphAnalysisContext.Provider
            value={{
                graphSpace: 'DEFAULT',
                graph: 'hugegraph',
                isVermeer: false,
                ...context,
            }}
        >
            <AsyncTaskDetail
                page={1}
                pageSize={10}
                onPageChange={jest.fn()}
                listQuery={refreshList}
                onRefreshAfterMutation={refreshList}
                asyncManageTaskData={{
                    records: [{
                        id: 4,
                        task_name: 'g.V().count()',
                        task_type: 'gremlin',
                        task_status: 'success',
                        task_create: 1787991956000,
                        task_update: 1787991957000,
                        ...record,
                    }],
                    total: 1,
                }}
                loading={false}
                {...props}
            />
        </GraphAnalysisContext.Provider>
    </MemoryRouter>
);

const renderDetail = (record, context) => render(detail(record, context));

it('waits for engine discovery before offering task type filters without hiding task rows', async () => {
    const view = renderDetail({}, {vermeerReady: false});
    const header = () => screen.getByRole('columnheader', {name: /analysis.async_task.column.task_type/});
    expect(screen.getByText('g.V().count()')).toBeVisible();
    expect(within(header()).queryByRole('button')).not.toBeInTheDocument();

    view.rerender(detail({}, {vermeerReady: true, isVermeer: true}));
    fireEvent.click(within(header()).getByRole('button'));
    await waitFor(() => expect(screen.getByText('analysis.async_task.type.vermeer_compute')).toBeVisible());
});

it('opens Vermeer results and disables unsupported task deletion', () => {
    renderDetail({id: -12, task_type: 'vermeer-task:compute'});
    expect(screen.getByText('Vermeer #12')).toBeVisible();
    fireEvent.click(screen.getByRole('button', {
        name: 'analysis.async_task.action.check_result',
    }));
    expect(screen.getByTestId('inline-result')).toHaveTextContent('result -12');
    expect(screen.queryByRole('button', {
        name: 'analysis.async_task.action.delete',
    })).not.toBeInTheDocument();
});

it('distinguishes a Server task with the same native ID', () => {
    renderDetail({id: 12});
    expect(screen.getByText('Server #12')).toBeVisible();
});

it('controls row expansion without opening a new browser tab', () => {
    window.open = jest.fn();
    renderDetail();

    const view = screen.getByRole('button', {
        name: 'analysis.async_task.action.check_result',
    });
    expect(view).toHaveAttribute('aria-expanded', 'false');
    fireEvent.click(view);

    expect(screen.getByRole('button', {
        name: 'analysis.async_task.action.collapse_result',
    })).toHaveAttribute('aria-expanded', 'true');
    expect(document.querySelector('.ant-table-row-expand-icon'))
        .toHaveClass('ant-table-row-expand-icon-expanded');
    expect(window.open).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', {
        name: 'analysis.async_task.action.collapse_result',
    }));
    expect(document.querySelector('.ant-table-row-expand-icon'))
        .not.toHaveClass('ant-table-row-expand-icon-expanded');
});

it('keeps exact task selection and expansion when polling returns new ID objects', () => {
    const maximum = '9223372036854775807';
    const view = renderDetail({id: JSONbig.parse(maximum)});
    const row = screen.getByRole('row', {name: /Server #9223372036854775807/});
    fireEvent.click(within(row).getByRole('checkbox'));
    fireEvent.click(within(row).getByRole('button', {name: 'analysis.async_task.action.check_result'}));

    view.rerender(detail({id: JSONbig.parse(maximum)}));

    expect(screen.getByRole('button', {name: 'analysis.async_task.batch_delete'})).toBeVisible();
    expect(screen.getByTestId('inline-result')).toHaveTextContent('result 9223372036854775807');
    expect(screen.getByRole('link', {name: 'analysis.async_task.result_open_full'}))
        .toHaveAttribute('href', '/asyncTasks/result/DEFAULT/hugegraph/9223372036854775807');
});

it.each([false, true])('only loads an expanded result in its current graph (transient graph: %s)', transient => {
    mockLoadInlineResult.mockClear();
    const view = renderDetail();
    const expand = () => fireEvent.click(screen.getByRole('button', {
        name: 'analysis.async_task.action.check_result',
    }));
    expand();
    expect(mockLoadInlineResult).toHaveBeenNthCalledWith(1, 'DEFAULT', 'hugegraph', '4');

    if (transient) {
        view.rerender(detail({}, {graph: undefined}, {listQuery: jest.fn()}));
        expect(mockLoadInlineResult).toHaveBeenCalledTimes(1);
        expect(screen.queryByTestId('inline-result')).not.toBeInTheDocument();
    }

    view.rerender(detail({task_name: 'second graph task'}, {graph: 'second'}, {
        listQuery: jest.fn(),
    }));
    expect(mockLoadInlineResult).toHaveBeenCalledTimes(1);
    expect(screen.queryByTestId('inline-result')).not.toBeInTheDocument();
    expect(screen.getByText('second graph task')).toBeVisible();

    expand();
    expect(mockLoadInlineResult).toHaveBeenNthCalledWith(2, 'DEFAULT', 'second', '4');
});

it.each([
    ['graph', {graph: 'another'}, {}],
    ['filter', {}, {}],
    ['page', {}, {page: 2}],
])('clears selection when the %s changes and the new list contains the same task ID',
    (_scope, context, props) => {
        const view = renderDetail();
        const checkbox = () => within(screen.getByRole('row', {name: /Server #4/})).getByRole('checkbox');
        fireEvent.click(checkbox());
        expect(screen.getByRole('button', {name: 'analysis.async_task.batch_delete'})).toBeVisible();

        view.rerender(detail({task_name: 'new list task'}, context, {
            listQuery: jest.fn(),
            ...props,
        }));

        expect(screen.getByText('new list task')).toBeVisible();
        expect(checkbox()).not.toBeChecked();
        expect(screen.queryByRole('button', {name: 'analysis.async_task.batch_delete'})).not.toBeInTheDocument();
    }
);

it('labels a failed task as an error and does not offer a complete result', () => {
    renderDetail({task_status: 'failed'});
    fireEvent.click(screen.getByRole('button', {name: 'analysis.async_task.action.check_reason'}));
    expect(screen.getByText('analysis.async_task.result_failure_title')).toBeInTheDocument();
    expect(screen.getByRole('link', {name: 'analysis.async_task.result_open_error'}))
        .toHaveAttribute('href', '/asyncTasks/result/DEFAULT/hugegraph/4');
    expect(screen.queryByText('analysis.async_task.result_open_full')).not.toBeInTheDocument();
});
