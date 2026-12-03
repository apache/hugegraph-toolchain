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

import {message} from 'antd';
import {useCallback, useRef, useState} from 'react';
import {useTranslation} from 'react-i18next';
import {sanitizePublicError} from '../../../utils/publicError';

const useSchemaSave = ({form, save, onCancel, refresh, successKey}) => {
    const {t} = useTranslation();
    const saving = useRef(false);
    const [loading, setLoading] = useState(false);

    const submit = useCallback(async () => {
        if (saving.current) {
            return;
        }
        saving.current = true;
        setLoading(true);
        try {
            const values = await form.validateFields().catch(() => null);
            if (!values) {
                return;
            }
            const response = await save(values, {suppressBusinessErrorToast: true});
            if (response?.status !== 200) {
                message.error(sanitizePublicError(response?.message, t('common.msg.operation_failed')));
                return;
            }
            message.success(t(successKey));
            onCancel();
            refresh();
        }
        catch (error) {
            const detail = error?.response?.data?.message || error?.data?.message;
            message.error(sanitizePublicError(detail, t('common.msg.operation_failed')));
        }
        finally {
            saving.current = false;
            setLoading(false);
        }
    }, [form, save, onCancel, refresh, successKey, t]);

    return {loading, submit};
};

export default useSchemaSave;
