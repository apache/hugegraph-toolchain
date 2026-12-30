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

import {DEFAULT_GRAPHSPACE} from './productMode';
import {scopedStorageKey} from './user';

const STORAGE_KEY = 'hubble_workbench_graph_context';
const GRAPHSPACE_TO_SELECT = 'selectGraphspace';
const WORKBENCH_GRAPH_TARGET_CHANGING = 'hubble:workbench-graph-target-changing';
const isUnscopedAnalysisPath = pathname => /^\/(?:gremlin|algorithms|asyncTasks)\/?$/.test(pathname);

const getAnalysisPath = (module, {graphspace, graph, graphSelectionPending}, search = '') => {
    const path = graphspace && graph
        ? `/${module}/${encodeURIComponent(graphspace)}/${encodeURIComponent(graph)}`
        : `/${module}`;
    const query = new URLSearchParams();
    if (graphSelectionPending) query.set(GRAPHSPACE_TO_SELECT, graphspace);
    if (module === 'algorithms' && new URLSearchParams(search).get('engine') === 'olap') {
        query.set('engine', 'olap');
    }
    const queryString = query.toString();
    return queryString ? `${path}?${queryString}` : path;
};

const decodePathPart = value => {
    try {
        return decodeURIComponent(value);
    }
    catch {
        return value;
    }
};

const extractWorkbenchGraphContext = (pathname, search = '') => {
    if (isUnscopedAnalysisPath(pathname)) {
        const graphspace = new URLSearchParams(search).get(GRAPHSPACE_TO_SELECT);
        if (graphspace) return {graphspace, graphSelectionPending: true};
    }
    const asyncResultRoute = pathname.match(
        /^\/asyncTasks\/result\/([^/]+)\/([^/]+)\/[^/]+\/?$/
    );
    if (asyncResultRoute) {
        return {
            graphspace: decodePathPart(asyncResultRoute[1]),
            graph: decodePathPart(asyncResultRoute[2]),
        };
    }

    const graphRoute = pathname.match(
        /^\/graphspace\/([^/]+)\/graph\/([^/]+)\/(?:detail|meta)\/?$/
    );
    if (graphRoute) {
        return {
            graphspace: decodePathPart(graphRoute[1]),
            graph: decodePathPart(graphRoute[2]),
        };
    }

    const analysisRoute = pathname.match(
        /^\/(?:gremlin|algorithms|asyncTasks)\/([^/]+)\/([^/]+)\/?$/
    );
    if (analysisRoute) {
        return {
            graphspace: decodePathPart(analysisRoute[1]),
            graph: decodePathPart(analysisRoute[2]),
        };
    }

    const graphspaceRoute = pathname.match(/^\/graphspace\/([^/]+)(?:\/schema)?\/?$/);
    if (graphspaceRoute) {
        return {graphspace: decodePathPart(graphspaceRoute[1])};
    }

    return {};
};

const resolveWorkbenchGraphContext = ({pdEnabled, routeContext = {}, storedContext = {}}) => {
    if (!pdEnabled) {
        const routeIsDefault = routeContext.graphspace === DEFAULT_GRAPHSPACE;
        const storedIsDefault = storedContext.graphspace === DEFAULT_GRAPHSPACE;
        const graph = routeIsDefault
            ? (routeContext.graph || (storedIsDefault ? storedContext.graph : undefined))
            : (!routeContext.graphspace && storedIsDefault ? storedContext.graph : undefined);

        return graph
            ? {graphspace: DEFAULT_GRAPHSPACE, graph}
            : {graphspace: DEFAULT_GRAPHSPACE};
    }

    if (routeContext.graphSelectionPending) return routeContext;

    if (storedContext.graphSelectionPending && !routeContext.graph &&
        (!routeContext.graphspace || routeContext.graphspace === storedContext.graphspace)) {
        return storedContext;
    }

    if (routeContext.graphspace) {
        const graph = routeContext.graph || (
            routeContext.graphspace === storedContext.graphspace ? storedContext.graph : undefined
        );
        return graph
            ? {graphspace: routeContext.graphspace, graph}
            : {graphspace: routeContext.graphspace};
    }

    if (storedContext.graphspace) {
        return storedContext.graph
            ? {graphspace: storedContext.graphspace, graph: storedContext.graph}
            : {graphspace: storedContext.graphspace};
    }

    return {};
};

const readWorkbenchGraphContext = (storage = localStorage) => {
    try {
        const value = JSON.parse(storage.getItem(scopedStorageKey(STORAGE_KEY)) || '{}');
        if (!value || typeof value.graphspace !== 'string' || !value.graphspace) {
            return {};
        }
        if (typeof value.graph === 'string' && value.graph) {
            return {graphspace: value.graphspace, graph: value.graph};
        }
        return value.graphSelectionPending === true
            ? {graphspace: value.graphspace, graphSelectionPending: true}
            : {graphspace: value.graphspace};
    }
    catch {
        return {};
    }
};

const writeWorkbenchGraphContext = (storage = localStorage, context = {}) => {
    if (typeof context.graphspace !== 'string' || !context.graphspace) {
        return false;
    }
    const value = {graphspace: context.graphspace};
    if (typeof context.graph === 'string' && context.graph) {
        value.graph = context.graph;
    }
    else if (context.graphSelectionPending === true) {
        value.graphSelectionPending = true;
    }
    try {
        storage.setItem(scopedStorageKey(STORAGE_KEY), JSON.stringify(value));
        return true;
    }
    catch {
        return false;
    }
};

const clearWorkbenchGraphContext = (storage = localStorage) => {
    storage.removeItem(scopedStorageKey(STORAGE_KEY));
};

export {
    extractWorkbenchGraphContext,
    isUnscopedAnalysisPath,
    getAnalysisPath,
    resolveWorkbenchGraphContext,
    readWorkbenchGraphContext,
    writeWorkbenchGraphContext,
    clearWorkbenchGraphContext,
    WORKBENCH_GRAPH_TARGET_CHANGING,
};
