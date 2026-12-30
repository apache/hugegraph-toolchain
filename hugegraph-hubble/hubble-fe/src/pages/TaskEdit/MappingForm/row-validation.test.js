/*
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
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {Form} from 'antd';
import VertexForm from './Vertex';
import EdgeForm from './Edge';
import {completeRowsRule, duplicateSourceRule} from './mappingRules';

jest.mock('react-i18next', () => ({
    useTranslation: () => ({t: key => key}),
    initReactI18next: {type: '3rdParty', init: jest.fn()},
}));

beforeEach(() => {
    window.matchMedia = jest.fn().mockImplementation(query => ({
        matches: false,
        media: query,
        addListener: jest.fn(),
        removeListener: jest.fn(),
    }));
});

it('accepts complete property/value rows and rejects duplicate source fields', async () => {
    const t = key => key;

    await expect(completeRowsRule(t, ['key', 'val'], 'property').validator(null, [
        {key: 'person_name', val: 'name'},
    ])).resolves.toBeUndefined();
    await expect(completeRowsRule(t, ['key', 'origin', 'replace'], 'value')
        .validator(null, [
            {key: 'status', origin: 'A', replace: 'active'},
        ])).resolves.toBeUndefined();
    await expect(duplicateSourceRule(t).validator(null, [
        {key: 'person_name', val: 'name'},
        {key: 'person_name', val: 'display_name'},
    ])).rejects.toThrow('task.edit.duplicate_property');
});

it('does not submit a vertex drawer with a half-filled property mapping row', async () => {
    const onCancel = jest.fn();
    render(
        <VertexForm
            open
            onCancel={onCancel}
            sourceField={[]}
            targetField={['person_name']}
            vertexList={[]}
            index={-1}
        />
    );

    fireEvent.click(screen.getAllByRole('button', {name: '+common.action.add'})[0]);
    fireEvent.click(screen.getByRole('button', {name: 'common.action.confirm'}));

    expect(await screen.findByText('task.edit.incomplete_property_mapping'))
        .toBeInTheDocument();
    await waitFor(() => expect(onCancel).not.toHaveBeenCalled());
});

it('validates the ID column only after the selected vertex strategy requires it', async () => {
    render(
        <VertexForm
            open
            onCancel={jest.fn()}
            sourceField={[
                {
                    name: 'custom_vertex',
                    id_strategy: 'CUSTOMIZE_STRING',
                    properties: [],
                },
            ]}
            targetField={['id']}
            vertexList={[]}
            index={-1}
        />
    );

    fireEvent.click(screen.getByRole('button', {name: 'common.action.confirm'}));
    await waitFor(() => expect(
        document.querySelectorAll('.ant-form-item-explain-error')
    ).toHaveLength(1));
    const idItem = document.querySelector('#vertex_form_id').closest('.ant-form-item');
    expect(idItem).not.toHaveClass('ant-form-item-has-error');

    const labelSelect = document.querySelector('#vertex_form_label');
    fireEvent.mouseDown(labelSelect);
    fireEvent.click(await screen.findByText('custom_vertex', {
        selector: '.ant-select-item-option-content',
    }));
    fireEvent.click(screen.getByRole('button', {name: 'common.action.confirm'}));
    await waitFor(() => expect(idItem).toHaveClass('ant-form-item-has-error'));
});

it.each(['PRIMARY_KEY', 'AUTOMATIC'])(
    'does not require an ID column for the %s vertex strategy',
    async idStrategy => {
        const onCancel = jest.fn();
        const label = idStrategy.toLowerCase();
        render(
            <VertexForm
                open
                onCancel={onCancel}
                sourceField={[{
                    name: label,
                    id_strategy: idStrategy,
                    properties: [],
                }]}
                targetField={['id']}
                vertexList={[]}
                index={-1}
            />
        );

        fireEvent.mouseDown(document.querySelector('#vertex_form_label'));
        fireEvent.click(await screen.findByText(label, {
            selector: '.ant-select-item-option-content',
        }));
        expect(document.querySelector('#vertex_form_id')).toBeDisabled();
        fireEvent.click(screen.getByRole('button', {name: 'common.action.confirm'}));
        await waitFor(() => expect(onCancel).toHaveBeenCalledTimes(1));
    }
);

it('does not submit an edge drawer with a half-filled value mapping row', async () => {
    const onCancel = jest.fn();
    render(
        <EdgeForm
            open
            onCancel={onCancel}
            sourceField={[]}
            targetField={['status']}
            edgeList={[]}
            index={-1}
        />
    );

    expect(screen.getByText('task.edit.edge_endpoint_format')).toBeInTheDocument();

    fireEvent.click(screen.getAllByRole('button', {name: '+common.action.add'})[1]);
    fireEvent.click(screen.getByRole('button', {name: 'common.action.confirm'}));

    expect(await screen.findByText('task.edit.incomplete_value_mapping'))
        .toBeInTheDocument();
    await waitFor(() => expect(onCancel).not.toHaveBeenCalled());
});

it.each([
    ['vertex', VertexForm, 'vertexList', {id: 'record_id'}],
    ['edge', EdgeForm, 'edgeList', {source: 'from_id', target: 'to_id'}],
])('requires a new property for obsolete %s mappings after changing labels',
    async (type, DrawerForm, listProp, identityFields) => {
        const onFormFinish = jest.fn();
        const onCancel = jest.fn();
        const mapping = {
            label: 'old_label',
            ...identityFields,
            attr: [
                {key: 'name_column', val: 'obsolete_name'},
                {key: 'status_column', val: 'shared_status'},
            ],
        };
        const sourceField = [
            {name: 'old_label', id_strategy: 'CUSTOMIZE_STRING',
                properties: [{name: 'obsolete_name'}, {name: 'shared_status'}]},
            {name: 'new_label', id_strategy: 'CUSTOMIZE_STRING',
                properties: [{name: 'new_name'}, {name: 'shared_status'}]},
        ];
        render(
            <Form.Provider onFormFinish={onFormFinish}>
                <DrawerForm
                    open
                    index={0}
                    onCancel={onCancel}
                    {...{[listProp]: [mapping]}}
                    sourceField={sourceField}
                    targetField={[...Object.values(identityFields), 'name_column', 'status_column']}
                />
            </Form.Provider>
        );

        const formName = `${type}_form`;
        const choose = async (field, label) => {
            fireEvent.mouseDown(document.getElementById(`${formName}_${field}`));
            fireEvent.click(await screen.findByText(label, {selector: '.ant-select-item-option-content'}));
        };
        const confirm = screen.getByRole('button', {name: 'common.action.confirm'});
        await screen.findByText('obsolete_name', {selector: '.ant-select-content'});

        await choose('label', 'new_label');
        fireEvent.click(confirm);

        expect(await screen.findByText('task.edit.incomplete_property_mapping')).toBeInTheDocument();
        expect(onFormFinish).not.toHaveBeenCalled();
        expect(onCancel).not.toHaveBeenCalled();

        await choose('attr_0_val', 'new_name');
        fireEvent.click(confirm);

        await waitFor(() => expect(onFormFinish).toHaveBeenCalledWith(formName, expect.objectContaining({
            values: expect.objectContaining({
                label: 'new_label',
                ...identityFields,
                attr: [
                    {key: 'name_column', val: 'new_name'},
                    {key: 'status_column', val: 'shared_status'},
                ],
            }),
        })));
        expect(onCancel).toHaveBeenCalledTimes(1);
    });
