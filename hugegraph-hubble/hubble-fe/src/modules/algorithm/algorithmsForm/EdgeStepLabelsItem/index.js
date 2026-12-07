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
 * @file MaxDegreeItem
 */

import {Checkbox, Input} from 'antd';
import {useTranslation} from 'react-i18next';
import Form from '../PersistentForm';
import {edgeStepLabelsRule} from '../utils';

const EdgeStepLabelsItem = ({name, listName}) => {
    const {t} = useTranslation();
    const modeName = [...name.slice(0, -1), 'labels_as_json'];
    const modePath = listName ? [listName, ...modeName] : modeName;

    return (
        <>
            <Form.Item
                name={name}
                label="labels"
                dependencies={[modePath]}
                rules={[edgeStepLabelsRule(modePath)]}
                tooltip={t('analysis.algorithm.form.step.edge_step_labels')}
            >
                <Input />
            </Form.Item>
            <Form.Item name={modeName} valuePropName='checked'>
                <Checkbox>{t('analysis.algorithm.form.step.edge_step_labels_json')}</Checkbox>
            </Form.Item>
        </>
    );
};

export default EdgeStepLabelsItem;
