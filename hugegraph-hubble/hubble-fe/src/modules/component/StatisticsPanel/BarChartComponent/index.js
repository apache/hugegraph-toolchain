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

/**
 * @file  Echart 占比柱状图
 */

import {useEffect, useMemo, useRef} from 'react';
import {useTranslation} from 'react-i18next';
import * as echarts from 'echarts/core';
import {DatasetComponent, GridComponent} from 'echarts/components';
import {CanvasRenderer, SVGRenderer} from 'echarts/renderers';
import {BarChart} from 'echarts/charts';
import {hubbleIdText} from '../../../../visualization/hubble/adapter';

echarts.use([GridComponent, BarChart, CanvasRenderer, SVGRenderer, DatasetComponent]);

const isCount = value => Number.isFinite(value) && value >= 0;

const transformToChartDataset = (data, totalData, unavailable) => {
    const source = data.map(({name, count}) => {
        const known = isCount(count);
        const proportion = known ? count / totalData : 0;
        return {
            name: hubbleIdText(name),
            count: Number.isFinite(proportion) ? proportion : 0,
            display: known ? `${count} / ${totalData}` : unavailable,
        };
    });
    return {dimensions: ['name', 'count', 'display'], source};
};

const BarChartComponent = props => {

    const {data, totalData} = props;
    const {t} = useTranslation();
    const unavailable = t('analysis.canvas.statistics_panel.count_unavailable');
    const hasRatios = isCount(totalData) && totalData > 0 &&
        Array.isArray(data) && data.some(({count}) => isCount(count));

    const chartContainer = useRef(null);

    const barChartOptions = useMemo(
        () => hasRatios ? ({
            dataset: transformToChartDataset(data, totalData, unavailable),
            yAxis: {
                type: 'category',
                axisLabel: {
                    inside: true,
                    color: '#fff',
                    width: 155,
                    height: 100,
                    overflow: 'break',
                },
                axisTick: {show: false},
                axisLine: {show: false},
                z: 10,
            },
            xAxis: {show: false, max: 1},
            series: [{
                type: 'bar',
                showBackground: true,
                backgroundStyle: {color: '#ccc', borderRadius: 4},
                barWidth: 35,
                barCategoryGap: 5,
                itemStyle: {
                    color: new echarts.graphic.LinearGradient(0, 0, 1, 1, [
                        {offset: 0, color: '#57b09f'},
                        {offset: 1, color: '#647dc8'},
                    ]),
                    borderRadius: 4,
                },
                label: {
                    show: true,
                    formatter: '{@display}',
                    align: 'right',
                    position: [235, '35%'],
                    width: 80,
                    overflow: 'break',
                    color: '#fff',
                },
            }],
            grid: {top: 0, bottom: 0, left: 0, right: 0},
        }) : null,
        [data, totalData, hasRatios, unavailable]
    );

    useEffect(
        () => {
            if (!barChartOptions) {
                return;
            }
            const myChart = echarts.init(chartContainer.current, null);
            myChart.setOption(barChartOptions);
            return () => {
                myChart.dispose();
            };
        },
        [barChartOptions]
    );

    if (!Array.isArray(data)) {
        return <p>{unavailable}</p>;
    }
    if (data.length === 0) {
        return <p>{t('analysis.canvas.statistics_panel.no_statistics')}</p>;
    }
    if (!hasRatios) {
        return (
            <div>
                {!isCount(totalData) && <p>{t('analysis.canvas.statistics_panel.total_unavailable')}</p>}
                <ul style={{listStyle: 'none', margin: 0, padding: 0}}>
                    {data.map(({name, count}) => {
                        const label = hubbleIdText(name);
                        return (
                            <li key={`${typeof name}:${label ?? ''}`} style={{display: 'flex', gap: '8px'}}>
                                {label !== undefined && <span>{label}</span>}
                                <span>{isCount(count) ? count : unavailable}</span>
                            </li>
                        );
                    })}
                </ul>
            </div>
        );
    }
    // ECharts clears its container on disposal. Keep it separate from React-rendered fallback rows.
    return <div key='ratio-chart' ref={chartContainer} style={{width: '240px', height: `${data.length * 40}px`}} />;
};

export default BarChartComponent;
