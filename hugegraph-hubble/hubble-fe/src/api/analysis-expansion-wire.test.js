/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership. The ASF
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

import axios from 'axios';
import {putExecutionQuery} from './analysis';

jest.mock('axios', () => {
    const axios = jest.requireActual('axios');
    const adapter = jest.fn(config => Promise.resolve({
        data: '{"status":200}',
        headers: {'content-type': 'application/json'},
        status: 200,
        statusText: 'OK',
        config,
    }));
    return {
        ...axios,
        create: options => axios.create({...options, adapter}),
        adapter,
    };
});

jest.mock('../i18n', () => ({t: key => key}));

test('sends adjacent signed long values as distinct JSON numbers through the request interceptor', async () => {
    await expect(putExecutionQuery('DEFAULT', 'hugegraph', {
        vertex_id: '9007199254740993',
        vertex_label: 'person',
        edge_label: 'knows',
        direction: 'OUT',
        conditions: [
            {key: 'lower', operator: 'gte', value: 9007199254740992n},
            {key: 'upper', operator: 'lte', value: 9007199254740993n},
            {key: 'count', operator: 'eq', value: 0},
            {key: 'active', operator: 'eq', value: false},
            {key: 'code', operator: 'eq', value: '9007199254740993'},
        ],
    })).resolves.toEqual({status: 200});

    expect(axios.adapter).toHaveBeenCalledTimes(1);
    const [wire] = axios.adapter.mock.calls[0];
    expect(wire.method).toBe('put');
    expect(axios.getUri(wire)).toBe('/api/v1.3/graphspaces/DEFAULT/graphs/hugegraph/gremlin-query');
    expect(wire.headers.getContentType()).toBe('application/json;charset=UTF-8');
    expect(wire.data).toBe(
        '{"vertex_id":"9007199254740993","vertex_label":"person","edge_label":"knows","direction":"OUT",'
        + '"conditions":[{"key":"lower","operator":"gte","value":9007199254740992},'
        + '{"key":"upper","operator":"lte","value":9007199254740993},'
        + '{"key":"count","operator":"eq","value":0},{"key":"active","operator":"eq","value":false},'
        + '{"key":"code","operator":"eq","value":"9007199254740993"}]}'
    );
});
