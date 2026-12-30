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
import {useCallback, useLayoutEffect, useRef, useState} from 'react';
import {useTranslation} from 'react-i18next';
import {sanitizePublicError} from '../../../utils/publicError';
import {USER_CHANGE_EVENT} from '../../../utils/user';

const useSchemaSave = ({
    form, save, onCancel, refresh, successKey, scope, disabled = false,
}) => {
    const {t} = useTranslation();
    const activeRequest = useRef(null);
    const blocked = useRef(disabled);
    const [loading, setLoading] = useState(false);

    useLayoutEffect(() => {
        blocked.current = disabled;
    }, [disabled]);

    useLayoutEffect(() => {
        const invalidate = () => {
            activeRequest.current = null;
            setLoading(false);
        };
        setLoading(false);
        window.addEventListener(USER_CHANGE_EVENT, invalidate);
        return () => {
            window.removeEventListener(USER_CHANGE_EVENT, invalidate);
            activeRequest.current = null;
        };
    }, [scope]);

    const submit = useCallback(async () => {
        if (activeRequest.current || blocked.current) {
            return;
        }
        const request = Symbol('schema-save');
        activeRequest.current = request;
        setLoading(true);
        try {
            const values = await form.validateFields().catch(() => null);
            if (!values || activeRequest.current !== request || blocked.current) {
                return;
            }
            // The form reports a resource error itself and keeps the draft.
            const response = await save(values, {
                suppressBusinessErrorToast: true,
                suppressAnonymousResourceToast: true,
            });
            if (activeRequest.current !== request) {
                return;
            }
            if (response?.status !== 200) {
                message.error(sanitizePublicError(response?.message, t('common.msg.operation_failed')));
                return;
            }
            message.success(t(successKey));
            onCancel();
            refresh();
        }
        catch (error) {
            if (activeRequest.current !== request) {
                return;
            }
            const detail = error?.response?.data?.message || error?.data?.message;
            message.error(sanitizePublicError(detail, t('common.msg.operation_failed')));
        }
        finally {
            if (activeRequest.current === request) {
                activeRequest.current = null;
                setLoading(false);
            }
        }
    }, [form, save, onCancel, refresh, successKey, t]);

    return {loading, submit};
};

export default useSchemaSave;
