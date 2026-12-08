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

import {useCallback, useLayoutEffect, useState} from 'react';
import {useAuthContext} from '../../../auth/AuthContext';

const useSchemaEditor = (canWrite, graphspace, graph) => {
    const {context, identityEpoch, error} = useAuthContext();
    const scope = JSON.stringify([identityEpoch, graphspace, graph]);
    const [openScope, setOpenScope] = useState(null);
    const status = error?.response?.data?.status ?? error?.data?.status
        ?? error?.response?.status ?? error?.status;
    const denied = !canWrite && (Boolean(context) || status === 401 || status === 403);

    useLayoutEffect(() => {
        setOpenScope(open => open === scope && !denied ? open : null);
    }, [scope, denied]);

    const setVisible = useCallback(visible => {
        if (!visible || canWrite) {
            setOpenScope(visible ? scope : null);
        }
    }, [scope, canWrite]);

    // Missing context can mean a permission refresh, so keep an existing draft
    // in this scope only. The editor still disables submission until confirmed.
    return [openScope === scope && !denied, setVisible, scope];
};

export default useSchemaEditor;
