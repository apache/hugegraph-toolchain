/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import {message} from 'antd';
import i18n from 'i18next';
import {USER_CHANGE_EVENT} from '../../../utils/user';

const pendingImports = new Set();

const showPendingCanvasImportWarning = scope => {
    message.warning(i18n.t('analysis.canvas.import_outcome_unknown', scope));
};

export const isDifferentCanvasImportTarget = ({graphSpace, graph}, target) => Boolean(
    target.graphSelectionPending
    || (target.graphspace && target.graphspace !== graphSpace)
    || (target.graph && target.graph !== graph)
);

export const startPendingCanvasImport = (scope, cancel) => {
    const pending = {scope, cancel, warned: false};
    pendingImports.add(pending);
    return ({confirmed = false, outcomeUnseen = false, destination} = {}) => {
        if (!pendingImports.has(pending)) return;
        // A confirmed response settles this request before routing warns about outstanding work.
        if (confirmed) pendingImports.delete(pending);
        if (destination) warnPendingCanvasImportsForTarget(destination);
        if (!confirmed) pendingImports.delete(pending);
        if (outcomeUnseen && !pending.warned) {
            if (confirmed) {
                message.success(i18n.t('analysis.canvas.import_outcome_success', scope));
            } else {
                showPendingCanvasImportWarning(scope);
            }
        }
    };
};

export const takePendingCanvasImportWarnings = target => {
    const scopes = new Map();
    for (const pending of pendingImports) {
        if (pending.warned || !isDifferentCanvasImportTarget(pending.scope, target)) continue;
        pending.warned = true;
        const {graphSpace, graph} = pending.scope;
        scopes.set(JSON.stringify([graphSpace, graph]), pending.scope);
    }
    return [...scopes.values()];
};

export const warnPendingCanvasImportsForTarget = target => {
    for (const scope of takePendingCanvasImportWarnings(target)) {
        showPendingCanvasImportWarning(scope);
    }
};

const cancelPendingImports = () => {
    const canceled = [...pendingImports];
    pendingImports.clear();
    for (const {cancel} of canceled) cancel();
};

// The canvas can be absent when the login identity changes.
if (typeof window !== 'undefined') window.addEventListener(USER_CHANGE_EVENT, cancelPendingImports);
