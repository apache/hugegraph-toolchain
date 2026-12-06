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

import {render, screen, within} from '@testing-library/react';
import * as echarts from 'echarts/core';
import JSONbig from 'json-bigint';
import BarChartComponent from './index';

jest.mock('react-i18next', () => ({useTranslation: () => ({t: key => key})}));
jest.mock('echarts/core', () => ({
    use: jest.fn(),
    init: jest.fn(() => ({setOption: jest.fn(), dispose: jest.fn()})),
    graphic: {LinearGradient: jest.fn()},
}));
jest.mock('echarts/components', () => ({DatasetComponent: {}, GridComponent: {}}));
jest.mock('echarts/renderers', () => ({CanvasRenderer: {}, SVGRenderer: {}}));
jest.mock('echarts/charts', () => ({BarChart: {}}));

beforeEach(() => jest.clearAllMocks());

test('keeps measured zero and ordinary proportions when a positive total is known', () => {
    render(<BarChartComponent data={[{name: 'person', count: 3}, {name: 'city', count: 0}]} totalData={4} />);
    const chart = echarts.init.mock.results[0].value;
    expect(chart.setOption.mock.calls[0][0].dataset.source).toEqual([
        {name: 'person', count: 0.75, display: '3 / 4'},
        {name: 'city', count: 0, display: '0 / 4'},
    ]);
});

test('preserves ratios above one and excludes non-finite or missing count inputs', () => {
    render(<BarChartComponent data={[
        {name: 'self-loop', count: 2}, {name: 'invalid', count: Infinity}, {name: 'missing'},
    ]} totalData={1} />);
    const chart = echarts.init.mock.results[0].value;
    expect(chart.setOption.mock.calls[0][0].dataset.source).toEqual([
        {name: 'self-loop', count: 2, display: '2 / 1'},
        {name: 'invalid', count: 0, display: 'analysis.canvas.statistics_panel.count_unavailable'},
        {name: 'missing', count: 0, display: 'analysis.canvas.statistics_panel.count_unavailable'},
    ]);
});

test.each([0, undefined, Infinity])('shows measured counts without bars when the total is %p', totalData => {
    render(<BarChartComponent data={[{name: 'person', count: 3}, {name: 'city', count: 0}]} totalData={totalData} />);
    expect(screen.getByText('person')).toBeInTheDocument();
    expect(screen.getByText('3', {exact: true})).toBeInTheDocument();
    expect(screen.getByText('city')).toBeInTheDocument();
    expect(screen.getByText('0', {exact: true})).toBeInTheDocument();
    expect(Boolean(screen.queryByText('analysis.canvas.statistics_panel.total_unavailable'))).toBe(totalData !== 0);
    expect(echarts.init).not.toHaveBeenCalled();
});

test('shows unavailable counts explicitly and distinguishes them from measured zero', () => {
    render(<BarChartComponent data={[{name: 'person'}, {name: 'city', count: 0}]} />);
    expect(screen.getByText('analysis.canvas.statistics_panel.count_unavailable')).toBeInTheDocument();
    expect(screen.getByText('0', {exact: true})).toBeInTheDocument();
});

test('shows an empty dataset without drawing a chart', () => {
    render(<BarChartComponent data={[]} totalData={0} />);
    expect(screen.getByText('analysis.canvas.statistics_panel.no_statistics')).toBeInTheDocument();
    expect(echarts.init).not.toHaveBeenCalled();
});

test('does not equate omitted rows with an empty dataset', () => {
    render(<BarChartComponent totalData={0} />);
    expect(screen.getByText('analysis.canvas.statistics_panel.count_unavailable')).toBeInTheDocument();
    expect(screen.queryByText('analysis.canvas.statistics_panel.no_statistics')).not.toBeInTheDocument();
    expect(echarts.init).not.toHaveBeenCalled();
});

test('does not draw an artificial bar when a total exists but no count was measured', () => {
    render(<BarChartComponent data={[{name: 'person'}]} totalData={4} />);
    expect(screen.getByText('person')).toBeInTheDocument();
    expect(screen.getByText('analysis.canvas.statistics_panel.count_unavailable')).toBeInTheDocument();
    expect(echarts.init).not.toHaveBeenCalled();
});

test('keeps zero and lossless numeric IDs in the zero-edge degree rows', () => {
    const largeId = '9007199254740993123456789';
    const labels = JSONbig.parse(`[{"name":0,"count":0},{"name":${largeId},"count":0}]`);
    render(<BarChartComponent data={labels} totalData={0} />);

    const [zero, large] = screen.getAllByRole('listitem');
    expect(within(zero).getAllByText('0', {exact: true})).toHaveLength(2);
    expect(within(large).getByText(largeId, {exact: true})).toBeInTheDocument();
    expect(within(large).getByText('0', {exact: true})).toBeInTheDocument();
    expect(echarts.init).not.toHaveBeenCalled();
});

test('keeps the count list when a discarded chart clears its own DOM node', () => {
    const row = [{name: 'neighbors', count: 1}];
    echarts.init.mockImplementationOnce(element => ({
        setOption: jest.fn(),
        dispose: jest.fn(() => element.replaceChildren()),
    }));
    const view = render(<BarChartComponent data={row} totalData={2} />);
    const chart = echarts.init.mock.results[0].value;

    view.rerender(<BarChartComponent data={row} />);
    expect(chart.dispose).toHaveBeenCalledTimes(1);
    expect(within(screen.getByRole('listitem')).getByText('neighbors')).toBeInTheDocument();
    expect(within(screen.getByRole('listitem')).getByText('1', {exact: true})).toBeInTheDocument();

    view.rerender(<BarChartComponent data={row} totalData={2} />);
    expect(echarts.init).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole('list')).not.toBeInTheDocument();
});
