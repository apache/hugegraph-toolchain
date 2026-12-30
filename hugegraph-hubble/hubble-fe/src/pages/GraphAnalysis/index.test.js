/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */
import {fireEvent, render, screen} from '@testing-library/react';
import {MemoryRouter, useLocation} from 'react-router-dom';
import {writeWorkbenchGraphContext} from '../../utils/workbenchGraphContext';
import GraphAnalysis from './index';

jest.mock('../../modules/GraphAnalysis', () => ({moduleName, algorithmEngine, onAlgorithmEngineChange}) => (
    <div>
        <span>{moduleName}:{algorithmEngine}</span>
        <button onClick={() => onAlgorithmEngineChange(algorithmEngine === 'olap' ? 'oltp' : 'olap')}>
            Change engine
        </button>
    </div>
));

const CurrentSearch = () => <output>{useLocation().search}</output>;

test.each([
    ['gremlin', '/gremlin', false],
    ['algorithms', '/algorithms', false],
    ['asyncTasks', '/asyncTasks', false],
    ['gremlin', '/gremlin/task-1', false],
    ['algorithms', '/algorithms/task-1', false],
    ['asyncTasks', '/asyncTasks/task-1', false],
    ['gremlin', '/gremlin/space_a/graph_a', true],
    ['asyncTasks', '/asyncTasks/space_a/graph_a', true],
])(
    'keeps pending GraphSpace selection separate from explicitly scoped %s routes (%s)',
    (module, path, showsAnalysis) => {
        sessionStorage.setItem('hubble_config_', JSON.stringify({pd_enabled: true}));
        writeWorkbenchGraphContext(localStorage, {graphspace: 'space_b', graphSelectionPending: true});
        try {
            render(<MemoryRouter initialEntries={[path]}>
                <GraphAnalysis moduleName={module} />
            </MemoryRouter>);
            expect(Boolean(screen.queryByText(`${module}:oltp`))).toBe(showsAnalysis);
        }
        finally {
            sessionStorage.clear();
            localStorage.clear();
        }
    }
);

test.each([
    ['/algorithms/space/g?engine=olap', 'olap'],
    ['/algorithms/space/g?engine=unknown', 'oltp'],
    ['/algorithms/space/g', 'oltp'],
])('selects an explicit compute tab for %s', (path, expected) => {
    render(<MemoryRouter initialEntries={[path]}><GraphAnalysis moduleName='algorithms' /></MemoryRouter>);
    expect(screen.getByText(`algorithms:${expected}`)).toBeVisible();
});

test('updates the URL to reflect the selected algorithm engine', () => {
    render(<MemoryRouter initialEntries={['/algorithms/space/g?other=value']}>
        <GraphAnalysis moduleName='algorithms' />
        <CurrentSearch />
    </MemoryRouter>);
    const change = screen.getByRole('button', {name: 'Change engine'});
    fireEvent.click(change);
    expect(screen.getByText('algorithms:olap')).toBeVisible();
    expect(screen.getByText('?other=value&engine=olap')).toBeVisible();
    fireEvent.click(change);
    expect(screen.getByText('algorithms:oltp')).toBeVisible();
    expect(screen.getByText('?other=value')).toBeVisible();
});
