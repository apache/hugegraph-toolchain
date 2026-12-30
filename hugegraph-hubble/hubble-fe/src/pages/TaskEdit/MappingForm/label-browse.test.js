/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import {act, fireEvent, render, screen, waitFor} from '@testing-library/react';
import MappingForm from './index';
import MappingLabelSelect from './MappingLabelSelect';
import * as api from '../../../api';

jest.mock('../../../api', () => ({manage: {
    getMetaVertexList: jest.fn(),
    getMetaEdgeList: jest.fn(),
    getMetaVertex: jest.fn(),
    getMetaEdge: jest.fn(),
}}));
jest.mock('react-i18next', () => ({
    useTranslation: () => ({t: key => key}),
    initReactI18next: {type: '3rdParty', init: jest.fn()},
}));

const label = name => ({name, id_strategy: 'PRIMARY_KEY', properties: [{name: 'name'}]});
const firstPage = Array.from({length: 10}, (_, index) => label('first_' + index));
const page = (records, total = 11) => ({status: 200, data: {records, total, size: 10}});
const options = {selector: '.ant-select-item-option-content'};
const form = extra => (
    <MappingForm
        visible
        targetField={['name', 'source', 'target']}
        graphspace='DEFAULT'
        graph='original'
        vertexList={[]}
        edgeList={[]}
        changeVertexList={jest.fn()}
        changeEdgeList={jest.fn()}
        prev={jest.fn()}
        {...extra}
    />
);
const click = node => act(async () => {
    fireEvent.click(node);
});
const add = async type => {
    const button = screen.getByRole('button', {name: 'task.edit.add_' + type + '_mapping'});
    await waitFor(() => expect(button).toBeEnabled());
    await click(button);
    return document.getElementById(type + '_form_label');
};
const more = () => screen.getByRole('button', {name: 'task.edit.mapping_labels_next'});

// The multi-step label browsing flows can exceed Jest's default deadline under CI load.
const LABEL_BROWSE_TIMEOUT_MS = 10000;

beforeEach(() => {
    jest.resetAllMocks();
    api.manage.getMetaVertexList.mockResolvedValue(page(firstPage));
    api.manage.getMetaEdgeList.mockResolvedValue(page(firstPage));
    window.matchMedia = jest.fn().mockImplementation(() => ({
        matches: false,
        addListener: jest.fn(),
        removeListener: jest.fn(),
    }));
});

it.each([
    ['vertex', 'getMetaVertexList'],
    ['edge', 'getMetaEdgeList'],
])('can select the %s label after the ten first-page records', async (type, method) => {
    api.manage[method].mockImplementation((_space, _graph, params) =>
        Promise.resolve(params?.page_no === 2 ? page([label('later_label')]) : page(firstPage)));
    render(form());

    const select = await add(type);
    fireEvent.mouseDown(select);
    await click(more());
    fireEvent.mouseDown(select);
    await click(await screen.findByText('later_label', options));
    expect(document.querySelector('.ant-select-content')).toHaveTextContent('later_label');
    expect(api.manage[method]).toHaveBeenCalledTimes(2);
    expect(api.manage[method]).toHaveBeenLastCalledWith(
        'DEFAULT', 'original', expect.objectContaining({page_no: 2, page_size: 10}), expect.anything()
    );
}, LABEL_BROWSE_TIMEOUT_MS);

it('keeps the selected label and source row while paging and retrying a failed page', async () => {
    api.manage.getMetaVertexList
        .mockResolvedValueOnce(page(firstPage))
        .mockRejectedValueOnce(new Error('offline'))
        .mockResolvedValueOnce(page([label('later_label')]));
    render(form({vertexList: [{label: 'first_1', attr: [{key: 'source', val: 'name'}]}]}));

    const button = text => screen.getByText(text).closest('button');
    const selection = id => document.getElementById(id)?.closest('.ant-select')
        .querySelector('.ant-select-content');
    const expectSelectedMapping = () => {
        expect(selection('vertex_form_label')).toHaveTextContent(/^first_0$/);
        expect(selection('vertex_form_attr_0_key')).toHaveTextContent(/^source$/);
        expect(selection('vertex_form_attr_0_val')).toHaveTextContent(/^name$/);
    };

    await waitFor(() => expect(button('task.edit.add_vertex_mapping')).toBeEnabled());
    await click(button('common.action.edit'));
    const select = document.getElementById('vertex_form_label');
    fireEvent.mouseDown(select);
    await click(await screen.findByText('first_0', options));
    expectSelectedMapping();
    fireEvent.mouseDown(select);
    await click(button('task.edit.mapping_labels_next'));

    expect(await screen.findByText('task.edit.mapping_labels_failed')).toBeInTheDocument();
    expectSelectedMapping();
    await click(button('task.edit.mapping_labels_retry'));

    fireEvent.mouseDown(select);
    expect(await screen.findByText('later_label', options)).toBeInTheDocument();
    expect(screen.queryByText('task.edit.mapping_labels_failed')).not.toBeInTheDocument();
    expect(screen.getByText('first_0', options)).toBeInTheDocument();
    expectSelectedMapping();
    expect(api.manage.getMetaVertexList.mock.calls.map(([, , params]) => params.page_no))
        .toEqual([1, 2, 2]);
}, LABEL_BROWSE_TIMEOUT_MS);

it('fetches an edited off-page label by name and searches the current schema', async () => {
    api.manage.getMetaVertex.mockResolvedValue({status: 200, data: label('saved_label')});
    api.manage.getMetaVertexList.mockImplementation((_space, _graph, params) =>
        Promise.resolve(params?.content ? page([label('other_label')], 1) : page(firstPage)));
    render(form({vertexList: [{label: 'saved_label', attr: [{key: 'name', val: 'name'}]}]}));

    await click(screen.getByRole('button', {name: 'common.action.edit'}));
    await waitFor(() => expect(api.manage.getMetaVertex).toHaveBeenCalledWith(
        'DEFAULT', 'original', 'saved_label', {suppressBusinessErrorToast: true}
    ));
    const select = document.getElementById('vertex_form_label');
    fireEvent.mouseDown(select);
    expect(await screen.findByText('saved_label', options)).toBeInTheDocument();

    fireEvent.change(select, {target: {value: 'other'}});
    expect(await screen.findByText('other_label', options)).toBeInTheDocument();
    expect(screen.getByText('saved_label', options)).toBeInTheDocument();
    expect(api.manage.getMetaVertexList).toHaveBeenLastCalledWith(
        'DEFAULT', 'original', {content: 'other', page_no: 1, page_size: 10, name_order: 'asc'}, expect.anything()
    );
    expect(document.querySelector('#vertex_form_attr_0_val').closest('.ant-select'))
        .toHaveTextContent('name');
}, LABEL_BROWSE_TIMEOUT_MS);

it('retries a failed off-page lookup from the inline label error', async () => {
    const retry = jest.fn();
    render(<MappingLabelSelect initialLabels={firstPage} selection={{label: {}, error: true, retry}} />);
    expect(screen.getByText('task.edit.mapping_labels_failed')).toBeInTheDocument();
    await click(screen.getByRole('button', {name: 'task.edit.mapping_labels_retry'}));
    expect(retry).toHaveBeenCalledTimes(1);
});

it('shows only labels in the new graph when the old graph page completes late', async () => {
    let resolveOldPage;
    const oldPage = new Promise(resolve => { resolveOldPage = resolve; });
    api.manage.getMetaEdgeList.mockImplementation((_space, graph, params) => {
        if (graph === 'new_graph') {
            return Promise.resolve(page([label('new_graph_label')], 1));
        }
        return params.page_no === 2 ? oldPage : Promise.resolve(page(firstPage));
    });
    const {rerender} = render(form());

    const select = await add('edge');
    fireEvent.mouseDown(select);
    await click(more());
    await waitFor(() => expect(api.manage.getMetaEdgeList).toHaveBeenCalledTimes(2));

    rerender(form({graph: 'new_graph'}));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    await act(async () => { resolveOldPage(page([label('old_graph_label')])); });

    const newSelect = await add('edge');
    fireEvent.mouseDown(newSelect);
    expect(await screen.findByText('new_graph_label', options)).toBeInTheDocument();
    expect(screen.queryByText('old_graph_label', options)).not.toBeInTheDocument();
    expect(screen.queryByText('first_0', options)).not.toBeInTheDocument();
}, LABEL_BROWSE_TIMEOUT_MS);


it('keeps the search and existing mapping across keyboard page changes', async () => {
    api.manage.getMetaVertexList.mockImplementation((_space, _graph, params) =>
        Promise.resolve(params?.content ? page([label(params.page_no === 2 ? 'match_later' : 'match_first')], 11) : page(firstPage)));
    render(form({vertexList: [{label: 'first_1', attr: [{key: 'source', val: 'name'}]}]}));
    await click(screen.getByRole('button', {name: 'common.action.edit'}));
    const select = document.getElementById('vertex_form_label');
    fireEvent.mouseDown(select);
    fireEvent.change(select, {target: {value: 'match'}});
    expect(await screen.findByText('match_first', options)).toBeInTheDocument();
    fireEvent.keyDown(select, {key: 'PageDown'});
    expect(await screen.findByText('match_later', options)).toBeInTheDocument();
    expect(api.manage.getMetaVertexList).toHaveBeenLastCalledWith(
        'DEFAULT', 'original', expect.objectContaining({page_no: 2, content: 'match'}), expect.anything());
    fireEvent.keyDown(select, {key: 'PageUp'});
    expect(await screen.findByText('match_first', options)).toBeInTheDocument();
    expect(document.querySelector('#vertex_form_attr_0_val').closest('.ant-select')).toHaveTextContent('name');
}, LABEL_BROWSE_TIMEOUT_MS);

it('retains caller descriptions alongside the keyboard hint', () => {
    render(<MappingLabelSelect initialLabels={firstPage} initialTotal={11}
        fetchPage={jest.fn()} selection={{label: {}}} aria-describedby='form-error' />);
    const select = screen.getByRole('combobox');
    const descriptionIds = select.getAttribute('aria-describedby').split(' ');
    expect(descriptionIds).toContain('form-error');
    expect(descriptionIds.some(id => document.getElementById(id)?.textContent ===
        'task.edit.mapping_labels_keyboard')).toBe(true);
});
