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
 * @file 折叠组件
 */

import {useState} from 'react';
import Highlighter from 'react-highlight-words';
import {UpOutlined, DownOutlined} from '@ant-design/icons';
import {useTranslation} from 'react-i18next';
import c from './index.module.scss';

const ExecutionContent = ({content, highlightText}) => {
    const {t} = useTranslation();
    const [isExpand, switchExpand] = useState(false);
    const visibleContent = isExpand ? content : content.split('\n')[0];
    const label = t(isExpand ? 'analysis.query.collapse' : 'analysis.query.expand');
    const Icon = isExpand ? UpOutlined : DownOutlined;

    return (
        <button
            type='button'
            aria-expanded={isExpand}
            aria-label={`${label}: ${visibleContent}`}
            onClick={() => switchExpand(prev => !prev)}
            className={c.toggle}
        >
            <Icon aria-hidden='true' />
            <Highlighter
                highlightClassName={c.highlight}
                searchWords={[highlightText]}
                autoEscape
                textToHighlight={visibleContent}
            />
        </button>
    );
};

export default ExecutionContent;
