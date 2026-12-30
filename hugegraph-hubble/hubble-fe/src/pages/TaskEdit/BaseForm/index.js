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

import {
    Alert,
    Form,
    Input,
    Typography,
    Select,
    Space,
    Button,
    Modal,
    message,
} from 'antd';
import {createContext, useCallback, useContext, useEffect, useRef, useState} from 'react';
import {Link} from 'react-router-dom';
import {useTranslation} from 'react-i18next';
import * as api from '../../../api';
import * as rules from '../../../utils/rules';
import {isPdEnabled} from '../../../utils/config';
import {
    DEFAULT_GRAPHSPACE,
    getTaskGraphspaceOptions,
} from '../../../utils/productMode';
import {readWorkbenchGraphContext} from '../../../utils/workbenchGraphContext';
import FormHelpLabel from '../../../components/FormHelpLabel';
import {getResourceDisplayName} from '../../../utils/displayName';
import {scopedStorageKey} from '../../../utils/user';
import {isFileDatasource} from '../taskFlow';

const DATASOURCE_STORAGE_KEY = 'hubble_task_datasource';
export const RejectedDatasourceContext = createContext(new Set());

const BaseForm = ({form, cancel, visible, loading, onDraftChange}) => {
    const {t} = useTranslation();
    const pdMode = isPdEnabled();
    const [datasourceOptions, setDatasourceOptions] = useState([]);
    const [graphspaceOptions, setGraphsapceOptions] = useState([]);
    const [graphOptions, setGraphOptions] = useState([]);
    const [selectGraphspace, setSelectGraphspace] = useState('');
    const [datasourceError, setDatasourceError] = useState(false);
    const [graphspaceError, setGraphspaceError] = useState(false);
    const [graphError, setGraphError] = useState(false);
    const [datasourceRetry, setDatasourceRetry] = useState(0);
    const rejectedDatasourceIds = useContext(RejectedDatasourceContext);
    const [graphspaceRetry, setGraphspaceRetry] = useState(0);
    const [graphRetry, setGraphRetry] = useState(0);
    const [demoLoading, setDemoLoading] = useState('');
    const [demoError, setDemoError] = useState('');
    const [lastDemo, setLastDemo] = useState('');
    const [baseForm] = Form.useForm(form);
    const demoRequest = useRef(null);
    const mounted = useRef(true);
    const selectedGraphspace = Form.useWatch(
        ['ingestion_option', 'graphspace'], baseForm
    );
    const selectedGraph = Form.useWatch(['ingestion_option', 'graph'], baseForm);

    useEffect(() => {
        return () => {
            mounted.current = false;
            demoRequest.current = null;
        };
    }, []);

    useEffect(() => {
        demoRequest.current = null;
        setDemoLoading('');
        setDemoError('');
        setLastDemo('');
    }, [selectedGraph, selectedGraphspace]);

    useEffect(() => {
        if (selectedGraphspace && selectedGraph) {
            baseForm.validateFields([['ingestion_option', 'graph']]).catch(() => {});
        }
    }, [baseForm, selectedGraph, selectedGraphspace]);

    const checkExistName = () => ({
        validator: async (_, value) => {
            const {graphspace, graph} = baseForm.getFieldValue('ingestion_option') || {};
            if (!value || !graphspace || !graph) {
                return;
            }
            const response = await api.manage.getTaskNameExists({
                graphspace, graph, name: value,
            }, {suppressBusinessErrorToast: true}).catch(() => null);
            const current = baseForm.getFieldValue('ingestion_option') || {};
            if (current.graphspace !== graphspace || current.graph !== graph ||
                baseForm.getFieldValue('task_name') !== value) {
                return;
            }
            if (response?.status !== 200 || typeof response.data?.exists !== 'boolean') {
                throw new Error(t('task.edit.duplicate_check_failed'));
            }
            if (response.data.exists) {
                throw new Error(t('task.edit.duplicate_name'));
            }
        },
        validateTrigger: ['onBlur'],
    });

    const handleChange = useCallback(val => setSelectGraphspace(val), []);
    const handleDatasourceChange = useCallback(value => {
        try {
            window.localStorage.setItem(
                scopedStorageKey(DATASOURCE_STORAGE_KEY), value.toString()
            );
        }
        catch {
            // The selected value remains valid even when storage is unavailable.
        }
    }, []);
    const retryDatasources = useCallback(() => setDatasourceRetry(v => v + 1), []);
    const retryGraphspaces = useCallback(() => setGraphspaceRetry(v => v + 1), []);
    const retryGraphs = useCallback(() => setGraphRetry(v => v + 1), []);

    useEffect(() => {
        if (!selectGraphspace) {
            return;
        }

        let active = true;
        setGraphOptions([]);
        setGraphError(false);
        api.manage.getGraphList(selectGraphspace, {page_size: -1}).then(res => {
            if (!active) {
                return;
            }
            if (res.status === 200) {
                const options = res.data.records.map(item => ({
                    label: getResourceDisplayName(item.name, item.nickname),
                    value: item.name,
                }));
                setGraphOptions(options);

                const current = readWorkbenchGraphContext();
                const currentOption = options.find(option => option.value === current.graph);
                if (current.graphspace === selectGraphspace
                    && currentOption
                    && !baseForm.getFieldValue(['ingestion_option', 'graph'])) {
                    baseForm.setFieldsValue({
                        ingestion_option: {graph: current.graph},
                    });
                    if (baseForm.getFieldValue('task_name')) {
                        baseForm.validateFields(['task_name']).catch(() => {});
                    }
                }

                return;
            }

            setGraphError(true);
        }).catch(() => active && setGraphError(true));

        // setVertex([]);
        // setEdge([]);
        baseForm.resetFields([['ingestion_option', 'graph']]);
        return () => {
            active = false;
        };
    }, [selectGraphspace, baseForm, graphRetry]);

    useEffect(() => {
        let active = true;
        const hasRejections = rejectedDatasourceIds.size > 0;
        const isAvailable = option => !rejectedDatasourceIds.has(option.value);
        if (hasRejections) {
            setDatasourceOptions(options => options.filter(isAvailable));
            if (rejectedDatasourceIds.has(baseForm.getFieldValue('datasource_id'))) {
                baseForm.setFieldValue('datasource_id', undefined);
            }
        }
        else {
            setDatasourceOptions([]);
        }
        setDatasourceError(false);
        api.manage.getDatasourceList({page_size: -1}).then(res => {
            if (!active) {
                return;
            }
            if (res.status === 200) {
                const {records, total} = res.data;
                const options = records.filter(isFileDatasource).map(item => ({
                    label: item.datasource_name,
                    value: BigInt(item.datasource_id.toString()),
                    info: item,
                })).filter(isAvailable);
                setDatasourceOptions(options);
                const current = baseForm.getFieldValue('datasource_id');
                if (!options.some(option => option.value === current)) {
                    if (hasRejections) {
                        // A partial page can disqualify a listed source, but cannot prove absence.
                        const currentID = current?.toString();
                        if (currentID && (records.length === total
                            || records.some(item => item?.datasource_id?.toString() === currentID))) {
                            baseForm.setFieldValue('datasource_id', undefined);
                            // Programmatic changes do not trigger onValuesChange.
                            onDraftChange?.();
                        }
                        return;
                    }
                    let saved;
                    try {
                        saved = window.localStorage.getItem(
                            scopedStorageKey(DATASOURCE_STORAGE_KEY)
                        );
                    }
                    catch {
                        saved = null;
                    }
                    const selected = options.find(option => option.value.toString() === saved)
                        || options[0];
                    baseForm.setFieldValue('datasource_id', selected?.value);
                }

                return;
            }
            setDatasourceError(true);
        }).catch(() => active && setDatasourceError(true));

        return () => {
            active = false;
        };
    }, [baseForm, datasourceRetry, onDraftChange, rejectedDatasourceIds]);

    useEffect(() => {
        if (!pdMode) {
            return;
        }

        let active = true;
        setGraphsapceOptions([]);
        setGraphspaceError(false);
        api.manage.getGraphSpaceList({page_size: -1}).then(res => {
            if (!active) {
                return;
            }
            if (res.status === 200) {
                const options = getTaskGraphspaceOptions(pdMode, res.data.records);
                setGraphsapceOptions(options);
                const current = readWorkbenchGraphContext();
                const currentOption = options.find(option => option.value === current.graphspace);
                if (currentOption
                    && !baseForm.getFieldValue(['ingestion_option', 'graphspace'])) {
                    setSelectGraphspace(currentOption.value);
                    baseForm.setFieldsValue({
                        ingestion_option: {graphspace: currentOption.value},
                    });
                }

                return;
            }
            setGraphspaceError(true);
        }).catch(() => active && setGraphspaceError(true));

        return () => {
            active = false;
        };
    }, [baseForm, graphspaceRetry, pdMode]);

    useEffect(() => {
        if (pdMode) {
            return;
        }

        setGraphsapceOptions(getTaskGraphspaceOptions(false));
        setSelectGraphspace(DEFAULT_GRAPHSPACE);
        baseForm.setFieldsValue({
            ingestion_option: {
                graphspace: DEFAULT_GRAPHSPACE,
            },
        });
    }, [baseForm, pdMode]);

    const prepareDemo = useCallback(async dataset => {
        if (!selectedGraphspace || !selectedGraph) {
            return;
        }
        const token = Symbol('task-demo');
        const target = {graphspace: selectedGraphspace, graph: selectedGraph};
        demoRequest.current = token;
        setDemoLoading(dataset);
        setDemoError('');
        setLastDemo(dataset);
        try {
            const res = await api.manage.loadSampleGraph(
                target.graphspace,
                target.graph,
                dataset,
                {suppressBusinessErrorToast: true}
            );
            const currentTarget = baseForm.getFieldValue('ingestion_option') || {};
            if (!mounted.current || demoRequest.current !== token
                || currentTarget.graphspace !== target.graphspace
                || currentTarget.graph !== target.graph) {
                return;
            }
            if (res.status !== 200) {
                throw new Error(res.message || t('graph.sample.failed'));
            }
            baseForm.validateFields([['ingestion_option', 'graph']]).catch(() => {});
            setDemoError('');
            message.success(t('graph.sample.success', {
                vertices: res.data.vertices,
                edges: res.data.edges,
            }));
        }
        catch (error) {
            if (mounted.current && demoRequest.current === token) {
                setDemoError(error.message || t('task.edit.demo_failed'));
            }
        }
        finally {
            if (mounted.current && demoRequest.current === token) {
                demoRequest.current = null;
                setDemoLoading('');
            }
        }
    }, [baseForm, selectedGraph, selectedGraphspace, t]);

    const confirmDemo = useCallback(dataset => {
        if (!selectedGraphspace || !selectedGraph) {
            return;
        }
        Modal.confirm({
            title: t(`graph.sample.${dataset}_title`),
            content: t(`graph.sample.${dataset}_description`, {graph: selectedGraph}),
            okText: t('graph.sample.confirm'),
            cancelText: t('common.action.cancel'),
            onOk: () => prepareDemo(dataset),
        });
    }, [prepareDemo, selectedGraph, selectedGraphspace, t]);

    const loadHlmDemo = useCallback(() => confirmDemo('hlm'), [confirmDemo]);
    const loadLoaderDemo = useCallback(() => confirmDemo('loader'), [confirmDemo]);
    const loadRankDemo = useCallback(() => confirmDemo('rank'), [confirmDemo]);
    const retryDemo = useCallback(() => prepareDemo(lastDemo), [lastDemo, prepareDemo]);

    return (
        <div style={{display: visible ? '' : 'none'}}>
            <Form
                form={baseForm}
                name='base_form'
                onValuesChange={loading ? onDraftChange : undefined}
                labelCol={{span: 3}}
            >
                <Typography.Title level={5}>{t('task.edit.basic_info')}</Typography.Title>
                <Alert
                    showIcon
                    type='info'
                    title={t('task.edit.workflow_title')}
                    description={t('task.edit.workflow_description')}
                />
                {datasourceError && (
                    <Alert
                        showIcon
                        type='error'
                        title={t('task.edit.load_datasources_failed')}
                        action={(
                            <Button size='small' onClick={retryDatasources}>
                                {t('task.edit.retry_datasources')}
                            </Button>
                        )}
                    />
                )}
                {graphspaceError && (
                    <Alert
                        showIcon
                        type='error'
                        title={t('task.edit.load_graphspaces_failed')}
                        action={(
                            <Button size='small' onClick={retryGraphspaces}>
                                {t('task.edit.retry_graphspaces')}
                            </Button>
                        )}
                    />
                )}
                {graphError && (
                    <Alert
                        showIcon
                        type='error'
                        title={t('task.edit.load_graphs_failed')}
                        action={(
                            <Button size='small' onClick={retryGraphs}>
                                {t('task.edit.retry_graphs')}
                            </Button>
                        )}
                    />
                )}
                <Form.Item
                    label={(
                        <FormHelpLabel
                            label={t('task.edit.name')}
                            help={t('task.edit.name_help')}
                        />
                    )}
                    name='task_name'
                    dependencies={[
                        ['ingestion_option', 'graphspace'],
                        ['ingestion_option', 'graph'],
                    ]}
                    validateFirst
                    validateTrigger={['onBlur', 'onChange']}
                    rules={[
                        rules.required(),
                        rules.isNoramlName(t('task.edit.name_rule')),
                        checkExistName,
                    ]}
                >
                    <Input placeholder={t('task.edit.name_placeholder')} showCount maxLength={48} />
                </Form.Item>
                <Form.Item
                    label={(
                        <FormHelpLabel
                            label={t('task.edit.source')}
                            help={t('task.edit.source_help')}
                        />
                    )}
                    wrapperCol={{span: 6}}
                    name='datasource_id'
                    rules={[rules.required()]}
                >
                    <Select
                        options={datasourceOptions}
                        onChange={handleDatasourceChange}
                        placeholder={t('task.edit.select_source')}
                        notFoundContent={
                            <div style={{textAlign: 'center', padding: '4px 0'}}>
                                <span>{t('task.edit.no_datasource')}</span>
                                <Link to="/source" style={{marginLeft: 8}}>
                                    {t('task.edit.go_create_datasource')}
                                </Link>
                            </div>
                        }
                    />
                </Form.Item>
                <Form.Item
                    label={(
                        <FormHelpLabel
                            label={t('task.edit.target')}
                            help={t('task.edit.target_help')}
                        />
                    )}
                    required
                >
                    <Space>
                        <Form.Item
                            name={['ingestion_option', 'graphspace']}
                            rules={[rules.required(t('task.edit.select_graphspace'))]}
                        >
                            <Select
                                placeholder={t('task.edit.select_graphspace')}
                                options={graphspaceOptions}
                                style={{width: 200}}
                                onChange={handleChange}
                                disabled={!pdMode}
                            />
                        </Form.Item>
                        <Form.Item
                            name={['ingestion_option', 'graph']}
                            hasFeedback
                            validateTrigger={[]}
                            rules={[
                                rules.required(t('task.edit.select_graph')),
                                {
                                    validator: async (_, value) => {
                                        if (!value) {
                                            return;
                                        }
                                        const graphspace = baseForm.getFieldValue(
                                            ['ingestion_option', 'graphspace']
                                        );
                                        if (!graphspace || !graphOptions.some(option => option.value === value)) {
                                            throw new Error(t('task.edit.select_graph'));
                                        }
                                        let response;
                                        try {
                                            response = await api.manage.getGraphView(graphspace, value, {
                                                suppressBusinessErrorToast: true,
                                            });
                                        }
                                        catch {
                                            throw new Error(t('graph.card.schema_unavailable'));
                                        }
                                        const current = baseForm.getFieldValue('ingestion_option') || {};
                                        if (current.graphspace !== graphspace || current.graph !== value) {
                                            throw new Error(t('task.edit.select_graph'));
                                        }
                                        const view = response?.data;
                                        if (response?.status !== 200 ||
                                            !Array.isArray(view?.vertices) || !Array.isArray(view?.edges)) {
                                            throw new Error(t('graph.card.schema_unavailable'));
                                        }
                                        if (!view.vertices.length && !view.edges.length) {
                                            throw new Error(t('task.edit.prepare_schema_first'));
                                        }
                                    },
                                },
                            ]}
                        >
                            <Select
                                placeholder={t('task.edit.select_graph')}
                                options={graphOptions}
                                style={{width: 200}}
                            />
                        </Form.Item>
                    </Space>
                </Form.Item>
                <Alert
                    showIcon
                    type='info'
                    title={t('task.edit.demo_title')}
                    description={(
                        <Space orientation='vertical' size='small' style={{width: '100%'}}>
                            <div>{selectedGraph
                                ? t('task.edit.demo_target', {
                                    graphspace: selectedGraphspace,
                                    graph: selectedGraph,
                                })
                                : t('task.edit.demo_choose_graph')}</div>
                            <Space wrap>
                                <Button
                                    loading={demoLoading === 'hlm'}
                                    disabled={!selectedGraph || Boolean(demoLoading)}
                                    onClick={loadHlmDemo}
                                >
                                    {t('graph.menu.load_hlm_sample')}
                                </Button>
                                <Button
                                    loading={demoLoading === 'loader'}
                                    disabled={!selectedGraph || Boolean(demoLoading)}
                                    onClick={loadLoaderDemo}
                                >
                                    {t('graph.menu.load_loader_sample')}
                                </Button>
                                <Button
                                    loading={demoLoading === 'rank'}
                                    disabled={!selectedGraph || Boolean(demoLoading)}
                                    onClick={loadRankDemo}
                                >
                                    {t('graph.menu.load_rank_sample')}
                                </Button>
                            </Space>
                        </Space>
                    )}
                />
                {demoError && (
                    <Alert
                        showIcon
                        type='error'
                        title={t('task.edit.demo_failed')}
                        description={demoError}
                        action={(
                            <Button size='small' onClick={retryDemo} loading={Boolean(demoLoading)}>
                                {t('task.edit.retry_demo')}
                            </Button>
                        )}
                    />
                )}
                <Typography.Paragraph type="secondary" style={{marginLeft: '12.5%'}}>
                    {t('task.edit.loader_docs_intro')}{' '}
                    <a
                        href="https://hugegraph.apache.org/docs/quickstart/toolchain/hugegraph-loader/"
                        target="_blank"
                        rel="noreferrer"
                    >
                        {t('task.edit.loader_docs')}
                    </a>
                </Typography.Paragraph>
                <Form.Item wrapperCol={{offset: 3}}>
                    <Space>
                        <Button onClick={cancel}>{t('common.action.cancel')}</Button>
                        <Button type='primary' htmlType='submit' loading={loading}>
                            {t('common.action.next')}
                        </Button>
                    </Space>
                </Form.Item>
            </Form>
        </div>
    );
};

export default BaseForm;
