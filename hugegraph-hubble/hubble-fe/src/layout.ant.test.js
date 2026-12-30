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

import {render, screen} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {message} from 'antd';
import {Link, MemoryRouter, Route, Routes} from 'react-router-dom';
import LayoutAnt from './layout.ant';
import {startPendingCanvasImport} from './modules/component/ImportData/pendingCanvasImports';
import './i18n';

jest.mock('./components/Topbar/index.ant', () => () => <header>Topbar</header>);
jest.mock('./components/Sidebar/index.ant', () => () => <nav>Sidebar</nav>);

test('warns once for pending imports after moving to another graph from a same-graph page', async () => {
    const scope = {graphSpace: 'DEFAULT', graph: 'hugegraph'};
    const finishFirst = startPendingCanvasImport(scope, jest.fn());
    const finishSecond = startPendingCanvasImport(scope, jest.fn());
    const warning = jest.spyOn(message, 'warning').mockImplementation(() => {});
    try {
        render(
            <MemoryRouter initialEntries={['/gremlin/DEFAULT/hugegraph']}>
                <Routes>
                    <Route element={<LayoutAnt />}>
                        <Route path='/gremlin/DEFAULT/hugegraph'
                            element={<Link to='/algorithms/DEFAULT/hugegraph'>Algorithms</Link>} />
                        <Route path='/algorithms/DEFAULT/hugegraph'
                            element={<Link to='/algorithms/DEFAULT/second'>Second graph</Link>} />
                        <Route path='/algorithms/DEFAULT/second'
                            element={<Link to='/gremlin/DEFAULT/second'>Second graph query</Link>} />
                        <Route path='/gremlin/DEFAULT/second' element={<div>Second graph selected</div>} />
                    </Route>
                </Routes>
            </MemoryRouter>
        );
        await userEvent.click(screen.getByRole('link', {name: 'Algorithms'}));
        expect(warning).not.toHaveBeenCalled();
        await userEvent.click(screen.getByRole('link', {name: 'Second graph'}));
        expect(warning).toHaveBeenCalledWith(expect.stringContaining('DEFAULT / hugegraph'));
        await userEvent.click(screen.getByRole('link', {name: 'Second graph query'}));
        expect(warning).toHaveBeenCalledTimes(1);
    }
    finally {
        warning.mockRestore();
        finishFirst();
        finishSecond();
    }
});

test('provides a localized skip link and semantic workspace title', () => {
    render(
        <MemoryRouter
            initialEntries={['/gremlin/DEFAULT/hugegraph']}
            future={{v7_startTransition: true, v7_relativeSplatPath: true}}
        >
            <Routes>
                <Route path="*" element={<LayoutAnt />}>
                    <Route path="*" element={<div>Query content</div>} />
                </Route>
            </Routes>
        </MemoryRouter>
    );

    expect(screen.getByRole('link', {name: 'Skip to main workspace'}))
        .toHaveAttribute('href', '#workbench-main');
    expect(screen.getByRole('main')).toHaveAttribute('id', 'workbench-main');
    expect(screen.getByRole('main')).toHaveAttribute('tabindex', '-1');
    expect(screen.getByRole('main')).toHaveClass('workbench-route-gremlin');
    expect(screen.getByRole('heading', {level: 1, name: 'Graph Query'}))
        .toHaveClass('workbench-page-title');
});

test('moves keyboard focus into the workspace through the skip link', async () => {
    render(
        <MemoryRouter
            initialEntries={['/gremlin/DEFAULT/hugegraph']}
            future={{v7_startTransition: true, v7_relativeSplatPath: true}}
        >
            <Routes>
                <Route path="*" element={<LayoutAnt />}>
                    <Route path="*" element={<div>Query content</div>} />
                </Route>
            </Routes>
        </MemoryRouter>
    );

    await userEvent.tab();
    expect(screen.getByRole('link', {name: 'Skip to main workspace'})).toHaveFocus();
    await userEvent.keyboard('{Enter}');

    expect(screen.getByRole('main')).toHaveFocus();
});


test('shows the model settings title for the administrator settings route', () => {
    render(
        <MemoryRouter
            initialEntries={['/settings/text2gql']}
            future={{v7_startTransition: true, v7_relativeSplatPath: true}}
        >
            <Routes>
                <Route path='*' element={<LayoutAnt />}>
                    <Route path='*' element={<div>Model settings content</div>} />
                </Route>
            </Routes>
        </MemoryRouter>
    );
    expect(screen.getByRole('heading', {level: 1, name: 'Model settings'})).toBeInTheDocument();
});
