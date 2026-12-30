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

import {Button, Form, Input, Select, Segmented, DatePicker} from 'antd';
import {useCallback} from 'react';
import {useTranslation} from 'react-i18next';
import {ruleOptions, typeToOption} from './config';
import style from './index.module.scss';
import {integerIdInput, isContainmentRule} from '../../../../utils/filter';
import * as rules from '../../../../utils/rules';

const DateRangeForm = ({name}) => {

    return (
        <>
            <Form.Item
                name={[name, 0]}
                // getValueFromEvent={getFromEvent}
                // getValueProps={getFromProps}
                rules={[rules.required()]}
            >
                <DatePicker
                    format={'YYYY-MM-DD'}
                    style={{
                        width: '100%',
                    }}
                />
            </Form.Item>
            <Form.Item
                name={[name, 1]}
                // getValueFromEvent={getFromEvent}
                // getValueProps={getFromProps}
                rules={[rules.required()]}
            >
                <DatePicker
                    format={'YYYY-MM-DD'}
                    style={{
                        width: '100%',
                    }}
                />
            </Form.Item>
        </>
    );
};

const InputRangeForm = ({name, placeholder}) => (
    <>
        <Form.Item name={[name, 0]} rules={[rules.required()]}>
            <Input placeholder={placeholder} />
        </Form.Item>
        <Form.Item name={[name, 1]} rules={[rules.required()]}>
            <Input placeholder={placeholder} />
        </Form.Item>
    </>
);

const FilterForm = ({index, remove, propertyList}) => {
    const {t} = useTranslation();
    const [form] = Form.useForm();

    const handleType = useCallback(() => {
        form.resetFields(['op_type', 'property', 'data_type', 'rule', 'value']);
    }, [form]);

    const handleOpType = useCallback(value => {
        const dataType = (value === 'id' || value === 'label') ? 'TEXT' : '';

        form.setFieldValue('data_type', dataType);
        form.resetFields(['rule', 'value', 'property']);
    }, [form]);

    const handleRemove = useCallback(() => remove(index), [remove, index]);

    const resetRule = useCallback(() => form.resetFields(['rule', 'value']), [form]);

    const handleProperty = useCallback(value => {
        const dataType = propertyList.find(item => item.name === value).data_type;

        form.setFieldValue('data_type', dataType);
        resetRule();
    }, [propertyList, form, resetRule]);

    const handleRule = useCallback(() => {
        form.resetFields(['value']);
    }, [form]);

    const vertexTypeOptions = [
        {label: t('analysis.canvas.filter_drawer.vertex_property'), value: 'property'},
        {label: t('analysis.canvas.filter_drawer.vertex_id'), value: 'id'},
        {label: t('analysis.canvas.filter_drawer.vertex_label'), value: 'label'},
    ];

    const edgeTypeOptions = [
        {label: t('analysis.canvas.filter_drawer.edge_property'), value: 'property'},
        {label: t('analysis.canvas.filter_drawer.edge_id'), value: 'id'},
        {label: t('analysis.canvas.filter_drawer.edge_label'), value: 'label'},
    ];

    const valuePlaceholder = t('analysis.canvas.filter_drawer.value');

    const renderRuleFields = ({getFieldValue}) => {
        const type = getFieldValue('type');
        const opType = getFieldValue('op_type');
        const showIdType = type === 'vertex' && opType === 'id';
        const ruleType = getFieldValue('data_type');
        const rule = getFieldValue('rule');
        const valueRules = [rules.required()];
        if (ruleType === 'INTEGER_ID' && !isContainmentRule(rule)) {
            valueRules.push({validator: (_, value) => (
                value == null || value === '' || integerIdInput(value) !== undefined
                    ? Promise.resolve()
                    : Promise.reject(new Error(t('analysis.canvas.filter_drawer.invalid_integer_id')))
            )});
        }

        return (
            <>
                <Form.Item label={t('analysis.canvas.filter_drawer.operation_type')} name='op_type'>
                    <Select
                        options={type === 'vertex' ? vertexTypeOptions : edgeTypeOptions}
                        placeholder={t('analysis.canvas.filter_drawer.operation_type')}
                        onChange={handleOpType}
                    />
                </Form.Item>
                {opType === 'property' && (
                    <Form.Item
                        label={t('analysis.canvas.filter_drawer.property')}
                        name='property'
                        rules={[rules.required()]}
                    >
                        <Select
                            options={propertyList.map(item => ({
                                label: item.name,
                                value: item.name,
                                disabled: !typeToOption[item.data_type],
                            }))}
                            placeholder={t('analysis.canvas.filter_drawer.property')}
                            onChange={handleProperty}
                        />
                    </Form.Item>
                )}
                <Form.Item
                    label={showIdType ? t('analysis.canvas.filter_drawer.id_value_type') : undefined}
                    name='data_type'
                    hidden={!showIdType}
                >
                    {showIdType
                        ? <Select
                            options={[
                                {value: 'TEXT', label: t('analysis.canvas.filter_drawer.text_id')},
                                {value: 'INTEGER_ID', label: t('analysis.canvas.filter_drawer.integer_id')},
                            ]}
                            onChange={resetRule}
                        />
                        : <Input hidden />}
                </Form.Item>
                <Form.Item label={t('analysis.canvas.filter_drawer.rule')} name='rule' rules={[rules.required()]}>
                    <Select
                        options={ruleOptions.filter(item => (
                            ruleType
                            && typeToOption[ruleType]
                            && typeToOption[ruleType].includes(item.value)
                        ))}
                        placeholder={t('analysis.canvas.filter_drawer.rule')}
                        onChange={handleRule}
                    />
                </Form.Item>
                <Form.Item label={t('analysis.canvas.filter_drawer.value')}>
                    {['ltlt', 'ltlte', 'ltelt', 'ltelte'].includes(rule)
                        ? (
                            ruleType === 'DATE'
                                ? <DateRangeForm name='value' />
                                : <InputRangeForm name='value' placeholder={valuePlaceholder} />
                        )
                        : (
                            ruleType === 'BOOLEAN'
                                ? (
                                    <Form.Item
                                        noStyle
                                        name='value'
                                        rules={[rules.required()]}
                                        getValueFromEvent={value => value === 'true'}
                                        getValueProps={value => ({value: value?.toString()})}
                                    >
                                        <Select
                                            aria-label={valuePlaceholder}
                                            options={[
                                                {label: 'true', value: 'true'},
                                                {label: 'false', value: 'false'},
                                            ]}
                                        />
                                    </Form.Item>
                                )
                                : (ruleType === 'DATE' ? (
                                    <Form.Item
                                        noStyle
                                        name='value'
                                        rules={[rules.required()]}
                                    >
                                        <DatePicker
                                            format={'YYYY-MM-DD'}
                                            allowClear={false}
                                            style={{
                                                width: '100%',
                                            }}
                                        />
                                    </Form.Item>
                                ) : (
                                    <Form.Item noStyle name='value' rules={valueRules}>
                                        <Input aria-label={valuePlaceholder} placeholder={valuePlaceholder} />
                                    </Form.Item>
                                ))
                        )}
                </Form.Item>
            </>
        );
    };

    return (
        <Form
            form={form}
            name={`form_${index}`}
            layout='vertical'
            className={style.form}
            initialValues={{
                op_type: 'property',
                type: 'vertex',
            }}
        >
            <Form.Item label={t('analysis.canvas.filter_drawer.filter_type')} name='type'>
                <Segmented
                    block
                    options={[
                        {label: t('analysis.canvas.filter_drawer.vertex'), value: 'vertex'},
                        {label: t('analysis.canvas.filter_drawer.edge'), value: 'edge'},
                    ]}
                    onChange={handleType}
                />
            </Form.Item>
            <Form.Item
                noStyle
                shouldUpdate={(previous, current) => ['type', 'op_type', 'data_type', 'rule']
                    .some(field => previous[field] !== current[field])}
            >
                {renderRuleFields}
            </Form.Item>
            <Form.Item>
                <Button block danger onClick={handleRemove}>
                    {t('analysis.canvas.filter_drawer.delete_expression')}
                </Button>
            </Form.Item>
        </Form>
    );
};

export default FilterForm;
