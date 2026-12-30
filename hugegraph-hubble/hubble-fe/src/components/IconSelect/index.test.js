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

import {render, screen, waitFor} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {Modal} from 'antd';
import IconSelect from './index';

jest.mock('react-i18next', () => ({useTranslation: () => ({t: key => key})}));

const getTrigger = () => screen.getByRole('button', {name: /selector.select_icon/});

test.each(['UserOutlined', 'user', 'unknown-saved-icon', '__proto__'])(
    'renders saved icon %s safely without rewriting the form value', value => {
        const onChange = jest.fn();
        const {container} = render(<IconSelect value={value} onChange={onChange} />);
        expect(getTrigger()).toHaveTextContent(value);
        expect(container.querySelector('svg[data-icon="user"]')).toBeInTheDocument();
        expect(onChange).not.toHaveBeenCalled();
    }
);

test('selects a supported icon and resets safely when the parent clears it', async () => {
    const onChange = jest.fn();
    const {rerender, container} = render(<IconSelect value='user' onChange={onChange} />);
    await userEvent.click(getTrigger());
    await userEvent.click(await screen.findByRole('button', {name: 'home', exact: true}));
    expect(onChange).toHaveBeenCalledWith('HomeOutlined');
    rerender(<IconSelect value={undefined} onChange={onChange} />);
    expect(container.querySelector('svg[data-icon="user"]')).toBeInTheDocument();
    expect(getTrigger()).toHaveTextContent('selector.placeholder');
});

test('opens, traverses, selects and dismisses the picker by keyboard', async () => {
    const user = userEvent.setup();
    const onChange = jest.fn();
    const onCancel = jest.fn();
    render(
        <Modal open title='Create vertex type' onCancel={onCancel} footer={null}>
            <button type='button'>Before</button>
            <IconSelect onChange={onChange} />
            <button type='button'>After</button>
        </Modal>
    );
    const trigger = getTrigger();
    screen.getByRole('button', {name: 'Before'}).focus();
    await user.tab();
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveAttribute('aria-expanded', 'false');

    await user.keyboard('{Enter}');
    const dialog = await screen.findByRole('dialog', {name: 'selector.select_icon'});
    expect(screen.getByRole('dialog', {name: 'Create vertex type'})).toContainElement(dialog);
    expect(trigger).toHaveAttribute('aria-expanded', 'true');
    expect(trigger).toHaveAttribute('aria-controls', dialog.id);
    await waitFor(() => expect(screen.getByRole('button', {name: 'user', exact: true})).toHaveFocus());

    await user.tab();
    const group = screen.getByRole('button', {name: 'add user', exact: true});
    expect(group).toHaveFocus();
    await user.keyboard(' ');
    expect(onChange).toHaveBeenCalledWith('UsergroupAddOutlined');
    expect(group).toHaveAttribute('aria-pressed', 'true');

    await user.keyboard('{Escape}');
    expect(screen.queryByRole('dialog', {name: 'selector.select_icon'})).not.toBeInTheDocument();
    expect(trigger).toHaveAttribute('aria-expanded', 'false');
    expect(trigger).toHaveFocus();
    expect(onCancel).not.toHaveBeenCalled();
    await user.keyboard(' ');
    await waitFor(() => expect(screen.getByRole('button', {name: 'add user', exact: true})).toHaveFocus());
    await user.tab({shift: true});
    await user.tab({shift: true});
    expect(trigger).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getByRole('button', {name: 'Before'})).toHaveFocus();
});

test('exposes a labelled but disabled trigger', async () => {
    const user = userEvent.setup();
    const onChange = jest.fn();
    render(<IconSelect id='vertex-icon' disabled onChange={onChange} />);
    const trigger = getTrigger();
    expect(trigger).toBeDisabled();
    expect(trigger).toHaveAccessibleName('selector.select_icon: selector.placeholder');
    expect(trigger).toHaveAttribute('id', 'vertex-icon');
    await user.click(trigger);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(onChange).not.toHaveBeenCalled();
});
