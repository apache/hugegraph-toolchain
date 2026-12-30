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

import dayjs from 'dayjs';
import JSONbig from 'json-bigint';
import {filterData} from './filter';

const matches = (left, right, rule) => filterData({
    vertices: [{id: 'v1', properties: {created: left}}], edges: [],
}, {vertex: [{op_type: 'property', property: 'created', data_type: 'DATE', value: right, rule}], edge: []}, 'and')
    .vertices.length === 1;

const start = dayjs('2026-10-01');
const end = dayjs('2026-10-03');

test.each([
    ['eq', '2026-10-01', true], ['eq', '2026-10-01T12:00:00', false],
    ['neq', '2026-10-01', false], ['neq', '2026-10-02', true],
    ['gt', '2026-10-01', false], ['gt', '2026-10-01T12:00:00', true],
    ['gte', '2026-10-01', true], ['gte', '2026-09-30', false],
    ['lt', '2026-10-01', false], ['lt', '2026-09-30', true],
    ['lte', '2026-10-01', true], ['lte', '2026-10-02', false],
])('preserves DATE %s timestamp precision for %s', (rule, left, expected) => {
    expect(matches(left, start, rule)).toBe(expected);
});

test.each([
    ['ltlt', false, false], ['ltelt', true, false],
    ['ltlte', false, true], ['ltelte', true, true],
])('preserves DATE interval %s boundary inclusivity', (rule, includeStart, includeEnd) => {
    expect(matches('2026-10-01', [start, end], rule)).toBe(includeStart);
    expect(matches('2026-10-02', [start, end], rule)).toBe(true);
    expect(matches('2026-10-03', [start, end], rule)).toBe(includeEnd);
    expect(matches('2026-09-30', [start, end], rule)).toBe(false);
    expect(matches('2026-10-04', [start, end], rule)).toBe(false);
});

test('removes an edge when only its same-spelling text endpoint remains', () => {
    const numeric = {id: '9', id_type: 'NUMBER', label: 'person'};
    const text = {id: '9', label: 'external'};
    const graph = {
        vertices: [numeric, text],
        edges: [{id: 'e', source: '9', source_type: 'NUMBER', target: '9'}],
    };
    const rules = {vertex: [{op_type: 'label', value: 'external', rule: 'eq'}], edge: []};
    expect(filterData(graph, rules, 'and')).toEqual({vertices: [text], edges: []});
});

test('retains edges between exact long IDs without conflating adjacent integers or strings', () => {
    const graph = JSONbig.parse(`{
        "vertices": [
            {"id": 9007199254740992, "label": "keep"},
            {"id": 9007199254740994, "label": "keep"},
            {"id": 9007199254740993, "label": "exclude"},
            {"id": "9007199254740992", "label": "exclude"},
            {"id": 7, "label": "keep"},
            {"id": "7", "label": "exclude"}
        ],
        "edges": [
            {"id": "long-edge", "source": 9007199254740992, "target": 9007199254740994},
            {"id": "long-loop", "source": 9007199254740994, "target": 9007199254740994},
            {"id": "removed-long", "source": 9007199254740993, "target": 9007199254740994},
            {"id": "removed-string", "source": "9007199254740992", "target": 9007199254740994},
            {"id": "safe-loop", "source": 7, "target": 7},
            {"id": "removed-safe-string", "source": 7, "target": "7"}
        ]
    }`);
    expect(graph.edges[0].source).not.toBe(graph.vertices[0].id);
    expect(graph.edges[0].source.toFixed()).toBe('9007199254740992');
    expect(graph.edges[2].source.toFixed()).toBe('9007199254740993');

    const result = filterData(graph, {
        vertex: [{op_type: 'label', rule: 'eq', value: 'keep', data_type: 'TEXT'}], edge: [],
    }, 'and');
    expect(result.vertices).toEqual([graph.vertices[0], graph.vertices[1], graph.vertices[4]]);
    expect(result.edges).toEqual([graph.edges[0], graph.edges[1], graph.edges[4]]);
});

test.each([
    ['label', 'contains', ['literal']],
    ['label', 'notcontains', ['plain', 'missing']],
    ['property', 'contains', ['literal']],
    ['property', 'notcontains', ['plain', 'missing']],
])('applies %s %s as a literal text match', (op_type, rule, ids) => {
    const graph = {
        vertices: [
            {id: 'literal', label: 'x.a.b', properties: {name: 'x.a.b'}},
            {id: 'plain', label: 'x.acb', properties: {name: 'x.acb'}},
            {id: 'missing', label: 'unknown', properties: {}},
        ],
        edges: [],
    };
    const result = filterData(graph, {
        vertex: [{op_type, property: 'name', data_type: 'TEXT', rule, value: 'a.b'}],
        edge: [],
    }, 'and');
    expect(result.vertices.map(vertex => vertex.id)).toEqual(ids);
});

test.each([
    ['contains', ['literal']],
    ['notcontains', ['split', 'empty', 'missing']],
])('checks each value of a multiple-valued TEXT property for %s', (rule, ids) => {
    const graph = {
        vertices: [
            {id: 'literal', properties: {name: ['other', 'x.a,b.y']}},
            {id: 'split', properties: {name: ['a', 'b']}},
            {id: 'empty', properties: {name: []}},
            {id: 'missing'},
        ],
        edges: [],
    };
    const result = filterData(graph, {
        vertex: [{op_type: 'property', property: 'name', data_type: 'TEXT', rule, value: 'a,b'}],
        edge: [],
    }, 'and');
    expect(result.vertices.map(vertex => vertex.id)).toEqual(ids);
});

test('matches integer IDs by exact decimal value and keeps text IDs distinct', () => {
    const graph = JSONbig.parse(`{
        "vertices": [
            {"id":0},
            {"id":"0"},
            {"id":9007199254740992},
            {"id":9007199254740993},
            {"id":"9007199254740993"}
        ],
        "edges": [{"id":"zero-loop","source":0,"target":0}]
    }`);
    const filter = (data_type, value, rule = 'eq') => filterData(graph, {
        vertex: [{op_type: 'id', data_type, rule, value}], edge: [],
    }, 'and');

    expect(filter('INTEGER_ID', '0').vertices).toEqual([graph.vertices[0]]);
    expect(filter('INTEGER_ID', '0').edges).toEqual(graph.edges);
    expect(filter('TEXT', '0').vertices).toEqual([graph.vertices[1]]);
    expect(filter('TEXT', '0').edges).toEqual([]);
    expect(filter('INTEGER_ID', '9007199254740992').vertices).toEqual([graph.vertices[2]]);
    expect(filter('INTEGER_ID', '9007199254740993').vertices).toEqual([graph.vertices[3]]);
    expect(filter('TEXT', '9007199254740993').vertices).toEqual([graph.vertices[4]]);
    expect(filter('INTEGER_ID', '9007199254740993', 'neq').vertices)
        .toEqual(graph.vertices.filter((_, index) => index !== 3));
});

test.each([
    ['INTEGER_ID', 'contains', '123', ['safe']],
    ['INTEGER_ID', 'contains', '0993', ['large']],
    ['INTEGER_ID', 'contains', '-90', ['negative']],
    ['INTEGER_ID', 'contains', '-', ['negative']],
    ['INTEGER_ID', 'notcontains', '0993', ['safe', 'adjacent', 'negative', 'text']],
    ['TEXT', 'contains', '0993', ['text']],
])('%s %s matches a decimal ID fragment %s without rounding', (data_type, rule, value, names) => {
    const graph = JSONbig.parse(`{
        "vertices": [
            {"id":91234,"label":"safe"},
            {"id":9007199254740992,"label":"adjacent"},
            {"id":9007199254740993,"label":"large"},
            {"id":-9007199254740994,"label":"negative"},
            {"id":"9007199254740993","label":"text"}
        ],
        "edges": []
    }`);
    const result = filterData(graph, {
        vertex: [{op_type: 'id', data_type, rule, value}], edge: [],
    }, 'and');
    expect(result.vertices.map(vertex => vertex.label)).toEqual(names);
});
