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

import PageHeader from '../../components/PageHeader';
import {
    Form,
    Steps,
    message,
    Modal,
    Alert,
    Button,
} from 'antd';
import {useCallback, useEffect, useRef, useState} from 'react';
import {useTranslation} from 'react-i18next';
import Style from './index.module.scss';
import BaseForm, {RejectedDatasourceContext} from './BaseForm/index';
import FieldForm from './FieldForm/index';
import MappingForm from './MappingForm/index';
import ScheduleForm from './ScheduleForm/index';
import {useNavigate} from 'react-router-dom';
import * as api from '../../api';
import JSONbig from 'json-bigint';
import DataPreparationNav from '../../components/DataPreparationNav';
import {
    createTaskOnce,
    getTaskSubmissionError,
    loadTaskBaseContext,
} from './taskFlow';

const mappingScope = values => JSON.stringify([
    values?.ingestion_option?.graphspace,
    values?.ingestion_option?.graph,
    values?.datasource_id?.toString(),
]);

const sameBaseSelection = (left, right) =>
    left.task_name === right.task_name && mappingScope(left) === mappingScope(right);

const TaskEdit = () => {
    const {t} = useTranslation();
    const [current, setCurrent] = useState(0);
    const [targetField, setTargetField] = useState([]);
    // const [datasource, setDatasource] = useState({});
    // Preserve a null source header; otherwise user-customized headers replace the original header.
    const [header, setHeader] = useState(null);
    const [form] = Form.useForm();
    const [baseForm] = Form.useForm();
    const [approvedBase, setApprovedBase] = useState(null);
    const {graphspace = '', graph = ''} = approvedBase?.values.ingestion_option ?? {};
    const datasourceID = approvedBase?.values.datasource_id.toString() ?? '';
    const datasource = approvedBase?.datasource;
    const [vertexList, setVertexList] = useState([]);
    const [edgeList, setEdgeList] = useState([]);
    const [loading, setLoading] = useState(false);
    const [baseLoading, setBaseLoading] = useState(false);
    const [baseError, setBaseError] = useState(null);
    const [submitError, setSubmitError] = useState(null);
    const baseRequest = useRef(null);
    const submitPending = useRef(false);
    const mounted = useRef(true);
    const navigate = useNavigate();
    const [rejectedDatasourceIds, setRejectedDatasourceIds] = useState(() => new Set());

    const cancel = useCallback(() => {
        navigate('/task');
    }, [navigate]);

    useEffect(() => {
        return () => {
            mounted.current = false;
            baseRequest.current = null;
        };
    }, []);

    const prev = useCallback(() => setCurrent(value => value - 1), []);

    // const addEdge = item => {
    //     edgeList.push(item);
    //     setEdgeList([...edgeList]);
    // };

    // const removeVertex = index => {
    //     //
    // };

    // const removeEdge = index => {
    //     //
    // };

    const invalidateBaseRequest = useCallback(() => {
        baseRequest.current = null;
        setBaseLoading(false);
    }, []);

    const handleFormChange = useCallback(name => {
        const request = baseRequest.current;
        if (name === 'base_form' && request && !sameBaseSelection(request, baseForm.getFieldsValue())) {
            invalidateBaseRequest();
        }
    }, [baseForm, invalidateBaseRequest]);

    const submitBase = useCallback(async values => {
        if (baseRequest.current || values.datasource_id == null
            || !sameBaseSelection(values, baseForm.getFieldsValue())) {
            return;
        }

        const request = {...values, ingestion_option: {...values.ingestion_option}};
        const isCurrent = () => baseRequest.current === request
            && sameBaseSelection(request, baseForm.getFieldsValue());
        baseRequest.current = request;
        setBaseLoading(true);
        setBaseError(null);
        try {
            const context = await loadTaskBaseContext(api.manage, request);
            if (!isCurrent()) {
                return;
            }
            if (context.graphspace.storage_percent >= 1) {
                Modal.error({
                    title: t('common.label.warning'),
                    content: t('task.edit.graphspace_full', {
                        graphspace: request.ingestion_option.graphspace,
                    }),
                });
                return;
            }
            if (mappingScope(request) !== mappingScope(approvedBase?.values)) {
                setVertexList([]);
                setEdgeList([]);
                setSubmitError(null);
            }
            setApprovedBase({values: request, datasource: context.datasource});
            setCurrent(1);
        }
        catch (error) {
            if (isCurrent()) {
                setBaseError(error.reason || 'request');
                if (error.reason === 'unsupported_datasource') {
                    setRejectedDatasourceIds(ids => ids.has(values.datasource_id)
                        ? ids : new Set([...ids, values.datasource_id]));
                }
            }
        }
        finally {
            if (baseRequest.current === request) {
                invalidateBaseRequest();
            }
        }
    }, [approvedBase, baseForm, invalidateBaseRequest, t]);

    const submitField = useCallback(values => {
        const {source_keys, target_keys} = values;
        if (vertexList.length || edgeList.length) {
            const selected = new Set(target_keys);
            const selectedRow = row => selected.has(row.key);
            const stillSelected = ({id, source, target, attr = [], value = []}) =>
                (!id || selected.has(id))
                && (!source || selected.has(source))
                && (!target || selected.has(target))
                && attr.every(selectedRow) && value.every(selectedRow);
            setVertexList(vertexList.filter(stillSelected));
            setEdgeList(edgeList.filter(stillSelected));
        }
        setTargetField(target_keys);
        setHeader(source_keys.map(item => item.key));

        setCurrent(2);
    }, [edgeList, vertexList]);

    const submitMapping = useCallback(() => {
        setCurrent(3);
    }, []);

    const submitVertex = useCallback(values => {
        const {index} = values;

        if (index >= 0) {
            vertexList[index] = values;
        }
        else {
            vertexList.push(values);
        }

        setVertexList([...vertexList]);
    }, [vertexList]);

    const submitEdge = useCallback(values => {
        const {index} = values;

        if (index >= 0) {
            edgeList[index] = values;
        }
        else {
            edgeList.push(values);
        }

        setEdgeList([...edgeList]);
    }, [edgeList]);

    const submitForms = useCallback(async ({base_form, mapping_form, schedule_form}) => {
        if (!approvedBase) {
            return;
        }
        const baseValues = approvedBase.values;
        // A late list refresh can clear the selection while the base form is hidden.
        if (base_form.getFieldsValue().datasource_id?.toString() !== datasource.datasource_id?.toString()) {
            setBaseError('unsupported_datasource');
            setCurrent(0);
            return;
        }
        const mappingValues = mapping_form.getFieldsValue();
        const scheduleValues = schedule_form.getFieldsValue();

        setLoading(true);
        setSubmitError(null);

        const values = {
            ...baseValues,
            ...scheduleValues,
            datasource_id: datasource.datasource_id,
            ingestion_mapping: {
                version: '2.0',
                structs: [
                    {
                        id: '1',
                        skip: false,
                        input: {
                            ...datasource.datasource_config,
                            header: header,
                        },
                        ...mappingValues,
                    },
                ],
            },
        };

        try {
            const result = await createTaskOnce(
                api.manage,
                JSONbig.stringify(values),
                submitPending
            );
            if (!result || result.skipped || !mounted.current) {
                return;
            }
            setLoading(false);
            message.success(t('common.msg.create_success'));
            navigate('/task');
        }
        catch (error) {
            if (mounted.current) {
                setLoading(false);
                setSubmitError(getTaskSubmissionError(error) || true);
            }
        }
    }, [approvedBase, datasource, header, navigate, t]);

    const handleFinish = useCallback((name, {values, forms}) => {
        // console.log(name, values, forms, JSONbig.stringify(values));
        if (name === 'base_form') {
            submitBase(values);
        }

        if (name === 'field_form') {
            submitField(values);
        }

        if (name === 'vertex_form') {
            submitVertex(values);
        }

        if (name === 'edge_form') {
            submitEdge(values);
        }

        if (name === 'mapping_form') {
            submitMapping();
        }

        if (name === 'schedule_form') {
            submitForms(forms);
        }
    }, [submitBase, submitEdge, submitField, submitForms, submitMapping, submitVertex]);

    // const onFinish = () => {
    //     form.validateFields().then(values => {
    //         const {vertices, edges} = values;
    //         values.datasource_id = datasource.datasource_id;
    //         values.ingestion_mapping = {
    //             version: '2.0',
    //             structs: [
    //                 {
    //                     id: '1',
    //                     skip: false,
    //                     input: {
    //                         ...datasource.datasource_config,
    //                         header: header,
    //                     },
    //                     vertices,
    //                     edges,
    //                 },
    //             ],
    //         };
    //         delete values.edge_form;
    //         delete values.vertex_form;
    //         api.manage.addTask(JSONbig.stringify(values)).then(res => {
    //             if (res.status === 200) {
    //                 message.success(t('common.msg.create_success'));
    //                 navigate('/task');
    //                 return;
    //             }

    //             message.error(res.message);
    //         });
    //     });
    // };

    return (
        <RejectedDatasourceContext value={rejectedDatasourceIds}>
            <PageHeader
                onBack={false}
                title={t('task.title')}
            />

            <DataPreparationNav active='task' />

            <div className='container'>
                {baseError && current === 0 && (
                    <Alert
                        showIcon
                        type='error'
                        title={t(`task.edit.${baseError}_failed`)}
                        action={baseError !== 'unsupported_datasource' && (
                            <Button size='small' form='base_form' htmlType='submit' loading={baseLoading}>
                                {t('task.edit.retry_context')}
                            </Button>
                        )}
                    />
                )}
                {submitError && current === 3 && (
                    <Alert
                        showIcon
                        type='error'
                        title={t('task.edit.submit_failed')}
                        description={typeof submitError === 'string'
                            ? submitError : undefined}
                    />
                )}
                <Steps
                    titlePlacement='vertical'
                    current={current}
                    items={[
                        {key: '1', title: t('task.edit.step_basic')},
                        {key: '2', title: t('task.edit.step_source_fields')},
                        {key: '3', title: t('task.edit.step_mapping_fields')},
                        {key: '4', title: t('task.edit.step_schedule')},
                    ]}
                />
                <br />

                <div className={Style.form}>
                    <Form.Provider
                        labelCol={{span: 4}}
                        onFormChange={handleFormChange}
                        onFormFinish={handleFinish}
                    >
                        <BaseForm
                            form={baseForm}
                            cancel={cancel}
                            visible={current === 0}
                            loading={baseLoading}
                            onDraftChange={invalidateBaseRequest}
                        />
                        <FieldForm
                            datasourceID={datasourceID}
                            prev={prev}
                            visible={current === 1}
                            setTargetField={setTargetField}
                            setHeader={setHeader}
                        />
                        <MappingForm
                            key={mappingScope(approvedBase?.values)}
                            targetField={targetField}
                            graphspace={graphspace}
                            graph={graph}
                            vertexList={vertexList}
                            changeVertexList={setVertexList}
                            edgeList={edgeList}
                            changeEdgeList={setEdgeList}
                            prev={prev}
                            visible={current === 2}
                        />
                        <ScheduleForm
                            form={form}
                            prev={prev}
                            visible={current === 3}
                            loading={loading}
                        />
                    </Form.Provider>
                </div>
            </div>
        </RejectedDatasourceContext>
    );
};

export default TaskEdit;
