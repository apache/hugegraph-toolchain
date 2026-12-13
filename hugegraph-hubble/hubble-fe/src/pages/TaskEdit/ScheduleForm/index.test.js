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
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

import {fireEvent, render, screen, waitFor} from '@testing-library/react';

import {Form} from 'antd';
import ScheduleForm from './index';

jest.mock('react-i18next', () => ({
    useTranslation: () => ({t: key => key}),
    initReactI18next: {
        type: '3rdParty',
        init: jest.fn(),
    },
}));

beforeEach(() => {
    window.matchMedia = jest.fn().mockImplementation(query => ({
        matches: false,
        media: query,
        addListener: jest.fn(),
        removeListener: jest.fn(),
        addEventListener: jest.fn(),
        removeEventListener: jest.fn(),
    }));
});

test('the file import can only submit the supported Run Once schedule', async () => {
    const finish = jest.fn();
    render(
        <Form.Provider onFormFinish={(name, {values}) => finish(name, values)}>
            <ScheduleForm visible prev={jest.fn()} loading={false} />
        </Form.Provider>
    );

    expect(screen.getByLabelText('task.edit.schedule_once')).toBeChecked();
    expect(screen.getAllByRole('radio')).toHaveLength(1);
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', {name: 'common.action.confirm'}));
    await waitFor(() => expect(finish).toHaveBeenCalledWith('schedule_form', {
        task_schedule_type: 'ONCE',
        task_schedule_status: 'ENABLE',
        task_load_type: 'FULL',
    }));
});
