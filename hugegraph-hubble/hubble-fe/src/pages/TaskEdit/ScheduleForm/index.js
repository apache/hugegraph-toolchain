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

import {Alert, Typography, Form, Radio, Input, Space, Button} from 'antd';
import {useTranslation} from 'react-i18next';
import FormHelpLabel from '../../../components/FormHelpLabel';

const ScheduleForm = ({prev, visible, loading}) => {
    const {t} = useTranslation();
    const [scheduleForm] = Form.useForm();
    return (
        <div style={{display: visible ? '' : 'none'}}>
            <Form
                form={scheduleForm}
                name='schedule_form'
                initialValues={{
                    task_schedule_type: 'ONCE',
                    task_schedule_status: 'ENABLE',
                    task_load_type: 'FULL',
                }}
            >
                <Typography.Title level={5}>{t('task.edit.sync_type')}</Typography.Title>
                <Alert
                    showIcon
                    type='info'
                    title={t('task.edit.schedule_help_title')}
                    description={t('task.edit.schedule_help')}
                />
                <Form.Item
                    label={(
                        <FormHelpLabel
                            label={t('task.edit.sync_type')}
                            help={t('task.edit.sync_type_help')}
                        />
                    )}
                    required
                    name='task_schedule_type'
                >
                    <Radio.Group options={[{label: t('task.edit.schedule_once'), value: 'ONCE'}]} />
                </Form.Item>
                <Form.Item name='task_load_type' hidden>
                    <Input type='hidden' />
                </Form.Item>
                <Form.Item name='task_schedule_status' hidden>
                    <Input type='hidden' />
                </Form.Item>

                <Form.Item wrapperCol={{offset: 4}}>
                    <Space>
                        <Button onClick={prev}>{t('common.action.back')}</Button>
                        <Button type='primary' htmlType='submit' loading={loading}>
                            {t('common.action.confirm')}
                        </Button>
                    </Space>
                </Form.Item>
            </Form>
        </div>
    );
};

export default ScheduleForm;
