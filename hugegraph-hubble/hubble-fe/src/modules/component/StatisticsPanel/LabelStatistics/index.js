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
 * @file  标签统计
 */

import {useMemo} from 'react';
import {Tooltip, Collapse} from 'antd';
import {QuestionCircleOutlined} from '@ant-design/icons';
import {useTranslation} from 'react-i18next';
import c from './index.module.scss';
import BarChartComponent from '../BarChartComponent';
import _ from 'lodash';

const countByLabel = rows => Array.isArray(rows)
    ? rows.map(item => ({name: item.label, count: item.count})) : undefined;

const LabelStatistics = props => {

    const {t} = useTranslation();
    const {graphDataNums, statistics} = props;

    const {edge_label, vertex_label, highest_degree_vertices} = statistics || {};

    const convertedVertexTypeData = useMemo(() => countByLabel(vertex_label), [vertex_label]);
    const convertedEdgeTypeData = useMemo(() => countByLabel(edge_label), [edge_label]);

    const convertedHighestDegreeVerticesData = useMemo(
        () => Array.isArray(highest_degree_vertices)
            ? _.sortBy(highest_degree_vertices.map(item => ({name: item.id, count: item.degree})), ['count'])
            : undefined,
        [highest_degree_vertices]
    );

    const renderHeader = info => {
        const {name, description} = info;
        return (
            <>
                <span style={{marginRight: '10px'}}>{name}</span>
                <Tooltip title={description}>
                    <QuestionCircleOutlined />
                </Tooltip>
            </>
        );
    };

    return (
        <div className={c.labelStatistics}>
            <Collapse defaultActiveKey={['type', 'highestDegree']} ghost items={[
                {
                    key: 'type',
                    label: renderHeader({
                        name: t('analysis.canvas.statistics_panel.type_count'),
                        description: t('analysis.canvas.statistics_panel.type_count_desc'),
                    }),
                    children: <>
                        <BarChartComponent data={convertedVertexTypeData} totalData={graphDataNums?.nodesNum} />
                        <BarChartComponent data={convertedEdgeTypeData} totalData={graphDataNums?.edgesNum} />
                    </>,
                },
                {
                    key: 'highestDegree',
                    label: renderHeader({
                        name: t('analysis.canvas.statistics_panel.degree_top10'),
                        description: t('analysis.canvas.statistics_panel.degree_top10_desc'),
                    }),
                    children: <BarChartComponent
                        data={convertedHighestDegreeVerticesData} totalData={graphDataNums?.edgesNum} />,
                },
            ]} />
        </div>
    );
};

export default LabelStatistics;
