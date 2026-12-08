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

import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import * as api from '../../../../../api';
import GraphAnalysisContext from '../../../../Context';
import TriangleCount from './index';

jest.mock('../../AlgorithmPanel', () => ({children}) => <div>{children}</div>);
jest.mock('../OlapComputerItem', () => () => null);
jest.mock('../../../../../api', () => ({analysis: {postOlapInfo: jest.fn()}}));
jest.mock('react-i18next', () => ({
    ...jest.requireActual('react-i18next'),
    useTranslation: () => ({t: key => key}),
}));

beforeAll(() => {
    window.matchMedia = () => ({
        matches: false,
        addListener: jest.fn(),
        removeListener: jest.fn(),
        addEventListener: jest.fn(),
        removeEventListener: jest.fn(),
    });
});

beforeEach(() => {
    api.analysis.postOlapInfo.mockReset();
    api.analysis.postOlapInfo.mockResolvedValue({status: 200, data: {task_id: 42}});
});

test.each([
    ['default', null, {'input.limit_edges_in_one_vertex': -1}],
    ['explicit', '23', {'input.limit_edges_in_one_vertex': 23}],
    ['cleared', '', {}],
])('sends the %s edge limit through Computer params', async (_case, input, expected) => {
    const {container} = render(
        <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph: 'g'}}>
            <TriangleCount handleFormSubmit={() => jest.fn()} updateCurrentAlgorithm={jest.fn()} />
        </GraphAnalysisContext.Provider>
    );
    fireEvent.change(screen.getByLabelText('worker'), {target: {value: '2'}});
    if (input !== null) {
        fireEvent.change(screen.getByLabelText('input.limit_edges_in_one_vertex'), {
            target: {value: input},
        });
    }
    fireEvent.submit(container.querySelector('form'));

    await waitFor(() => expect(api.analysis.postOlapInfo).toHaveBeenCalledWith('DEFAULT', 'g', {
        algorithm: 'triangle-count',
        worker: 2,
        params: {
            'input.minimum_edges_use_superedge_cache': 100,
            'bsp.max_super_step': 10,
            ...expected,
        },
    }));
});
