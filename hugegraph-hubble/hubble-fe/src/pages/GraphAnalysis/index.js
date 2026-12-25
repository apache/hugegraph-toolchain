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

import GraphAnalysisHome from '../../modules/GraphAnalysis';
import {Empty} from 'antd';
import {useLocation, useSearchParams} from 'react-router-dom';
import {useTranslation} from 'react-i18next';
import {isPdEnabled} from '../../utils/config';
import {
    extractWorkbenchGraphContext,
    isUnscopedAnalysisPath,
    readWorkbenchGraphContext,
    resolveWorkbenchGraphContext,
} from '../../utils/workbenchGraphContext';

const GraphAnalysis = ({moduleName}) => {
    const [searchParams, setSearchParams] = useSearchParams();
    const {pathname, search} = useLocation();
    const {t} = useTranslation();
    const {graphSelectionPending} = resolveWorkbenchGraphContext({
        pdEnabled: isPdEnabled(),
        routeContext: extractWorkbenchGraphContext(pathname, search),
        storedContext: isUnscopedAnalysisPath(pathname) ? readWorkbenchGraphContext() : {},
    });
    if (graphSelectionPending) {
        return <Empty description={t('workbench.context.select_graph')} />;
    }
    const algorithmEngine = searchParams.get('engine') === 'olap' ? 'olap' : 'oltp';
    const onAlgorithmEngineChange = engine => {
        const params = new URLSearchParams(searchParams);
        if (engine === 'olap') params.set('engine', 'olap');
        else params.delete('engine');
        setSearchParams(params, {replace: true});
    };

    return (
        <GraphAnalysisHome moduleName={moduleName}
            algorithmEngine={algorithmEngine} onAlgorithmEngineChange={onAlgorithmEngineChange} />
    );
};

export default GraphAnalysis;
