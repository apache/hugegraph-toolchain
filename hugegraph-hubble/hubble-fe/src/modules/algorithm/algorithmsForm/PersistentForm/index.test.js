/*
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

import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {Input} from 'antd';
import fs from 'fs';
import path from 'path';
import GraphAnalysisContext from '../../../Context';
import {
    AlgorithmPersistenceContext,
    algorithmFormStorageKey,
    clearPersistedAlgorithmForms,
    clearPersistedAlgorithmFormsForUser,
} from '../algorithmFormPersistence';
import Form, {inferExampleValue} from './index';
import {edgeStepSkipDegreeRule, formatEdgeStepRequest, formatPropertiesValue, groupPropertyValidator,
    skipDegreeValidator} from '../utils';
import MaxDepthItem from '../MaxDepthItem';
import OlapComputerItem from '../Olap/OlapComputerItem';
import CustomizedPathsStepItem from '../Oltp/CustomizedPaths/StepItem';

jest.mock('react-i18next', () => ({
    initReactI18next: {type: '3rdParty', init: jest.fn()},
    useTranslation: () => ({
        t: (key, values) => {
            return key === 'analysis.algorithm.parameter_example'
                ? `For example: ${values.value}`
                : key;
        },
    }),
}));

test('preserves the positions and SDK defaults of empty OLTP edge steps', () => {
    expect(formatEdgeStepRequest({step: {}}).step).toEqual({});
    expect(formatEdgeStepRequest({steps: [{max_times: 2}, {}, {labels: 'last'}]}).steps)
        .toEqual([{max_times: 2}, {}, {labels: ['last']}]);
});

test('uses the shared skip degree range for CustomizedPaths without changing the input', async () => {
    const onFinish = jest.fn();
    const onFinishFailed = jest.fn();
    const {container} = render(
        <Form onFinish={onFinish} onFinishFailed={onFinishFailed}>
            <CustomizedPathsStepItem />
        </Form>
    );
    const skipDegree = screen.getByRole('spinbutton', {name: /^skip_degree/});
    const form = container.querySelector('form');
    expect(skipDegree).toHaveValue('0');

    fireEvent.change(skipDegree, {target: {value: '900000'}});
    fireEvent.submit(form);
    await waitFor(() => expect(onFinish).toHaveBeenCalledWith(expect.objectContaining({
        steps: [expect.objectContaining({skip_degree: 900_000})],
    })));

    fireEvent.change(skipDegree, {target: {value: '10000001'}});
    fireEvent.submit(form);
    await waitFor(() => {
        expect(onFinish).toHaveBeenCalledTimes(1);
        expect(onFinishFailed).toHaveBeenCalledTimes(1);
    });
    expect(await screen.findByText(/\[0, 10000000\]/)).toBeInTheDocument();
    expect(skipDegree).toHaveValue('10000001');
});

test('keeps the general skip degree limit for the other forms', async () => {
    const {validator} = edgeStepSkipDegreeRule(['step', 'max_degree'])({
        getFieldValue: () => 10_000,
    });
    await expect(skipDegreeValidator({}, 10_000_000)).resolves.toBeUndefined();
    await expect(validator({}, 10_000_000)).resolves.toBeUndefined();
    await expect(validator({}, 10_000_001)).rejects.toThrow(/\[0, 10000000\]/);
});

const formTree = (graph = 'hugegraph', algorithm = 'K-out') => (
    <GraphAnalysisContext.Provider value={{graphSpace: 'DEFAULT', graph}}>
        <AlgorithmPersistenceContext.Provider value={algorithm}>
            <Form>
                <Form.Item name='source'>
                    <Input aria-label='source' />
                </Form.Item>
            </Form>
        </AlgorithmPersistenceContext.Provider>
    </GraphAnalysisContext.Provider>
);

const renderForm = (graph = 'hugegraph', algorithm = 'K-out') => render(
    formTree(graph, algorithm)
);
const validField = () => Promise.resolve();

test('explains Computer resource settings only for named graph spaces', () => {
    const view = (graphSpace, isVermeer = false) => (
        <GraphAnalysisContext.Provider value={{graphSpace, graph: 'g', isVermeer}}>
            <Form>
                <OlapComputerItem />
            </Form>
        </GraphAnalysisContext.Provider>
    );
    const policy = 'analysis.algorithm.olap.computer_item.graph_space_resources';
    const {rerender} = render(view('DEFAULT'));
    expect(screen.queryByText(policy)).not.toBeInTheDocument();
    expect(screen.getByLabelText('k8s.worker_cpu')).toBeEnabled();

    rerender(view('analytics'));
    expect(screen.getByText(policy)).toBeVisible();

    rerender(view(null));
    expect(screen.queryByText(policy)).not.toBeInTheDocument();

    rerender(view('analytics', true));
    expect(screen.queryByText(policy)).not.toBeInTheDocument();
    expect(screen.queryByLabelText('k8s.worker_cpu')).not.toBeInTheDocument();
});

beforeEach(() => {
    window.localStorage.clear();
    window.localStorage.setItem('user', 'alice');
});

beforeAll(() => {
    window.matchMedia = window.matchMedia || (() => ({
        matches: false,
        addListener: jest.fn(),
        removeListener: jest.fn(),
    }));
});

test('persists and restores parameters per graph and algorithm', async () => {
    const first = renderForm();
    const source = screen.getByLabelText('source');
    expect(source).toHaveAttribute('placeholder', 'For example: 1:marko');

    fireEvent.change(source, {target: {value: '1:alice'}});
    expect(JSON.parse(window.localStorage.getItem(
        algorithmFormStorageKey('DEFAULT', 'hugegraph', 'K-out')
    ))).toEqual({source: '1:alice'});
    first.unmount();

    renderForm();
    await waitFor(() => expect(screen.getByLabelText('source')).toHaveValue('1:alice'));
});

test('submits with Cmd/Ctrl+Enter', async () => {
    const onFinish = jest.fn();
    const {container} = render(
        <Form onFinish={onFinish}>
            <Form.Item name='source' initialValue='1:marko'>
                <Input />
            </Form.Item>
        </Form>
    );
    const form = container.querySelector('form');

    fireEvent.keyDown(form, {key: 'Enter', metaKey: true});
    await waitFor(() => expect(onFinish).toHaveBeenCalledTimes(1));

    fireEvent.keyDown(form, {key: 'Enter', ctrlKey: true});
    await waitFor(() => expect(onFinish).toHaveBeenCalledTimes(2));
});

test.each([
    ['plain Enter', {key: 'Enter'}],
    ['Alt modifier', {key: 'Enter', metaKey: true, altKey: true}],
    ['Shift modifier', {key: 'Enter', metaKey: true, shiftKey: true}],
    ['composition', {key: 'Enter', metaKey: true, isComposing: true}],
    ['repeat', {key: 'Enter', metaKey: true, repeat: true}],
])('ignores shortcut during %s', async (name, event) => {
    const onFinish = jest.fn();
    const {container} = render(<Form onFinish={onFinish} />);

    fireEvent.keyDown(container.querySelector('form'), event);

    await Promise.resolve();
    expect(onFinish).not.toHaveBeenCalled();
});

test.each([
    ['disabled', {isDisabled: true}],
    ['loading', {isRunning: true}],
])('does not submit while the run action is %s', async (name, state) => {
    const onFinish = jest.fn();
    const {container} = render(<Form {...state} onFinish={onFinish} />);

    fireEvent.keyDown(container.querySelector('form'), {
        key: 'Enter',
        metaKey: true,
    });

    await Promise.resolve();
    expect(onFinish).not.toHaveBeenCalled();
});

const algorithmSourceFiles = directory => fs.readdirSync(directory, {withFileTypes: true})
    .flatMap(entry => {
        const entryPath = path.join(directory, entry.name);
        if (entry.isDirectory()) {
            return algorithmSourceFiles(entryPath);
        }
        return entry.name === 'index.js' ? [entryPath] : [];
    });

const literalFieldName = block => {
    const match = block.match(
        /name\s*=\s*(?:['"]([^'"]+)['"]|\{\s*\[(?:[\s\S]*,\s*)?['"]([^'"]+)['"]\s*\]\s*\})/
    );
    const name = match?.[1] || match?.[2];
    return name?.split('.').pop();
};

test('derives every uncovered named parameter from the real algorithm source tree', () => {
    const algorithmRoot = path.resolve(__dirname, '..');
    const missingExamples = [];
    const directAntFormImports = [];

    algorithmSourceFiles(algorithmRoot).forEach(file => {
        if (file === path.resolve(__dirname, 'index.js')) {
            return;
        }
        const source = fs.readFileSync(file, 'utf8');
        if (/import\s*\{[^}]*\bForm\b[^}]*\}\s*from\s*['"]antd['"]/.test(source)) {
            directAntFormImports.push(path.relative(algorithmRoot, file));
        }

        const itemBlocks = source.match(/<Form\.Item\b[\s\S]*?<\/Form\.Item>/g) || [];
        itemBlocks.forEach(block => {
            const fieldName = literalFieldName(block);
            if (!fieldName || /\binitialValue\s*=/.test(block)
                || /\bplaceholder\s*=/.test(block)) {
                return;
            }
            const example = inferExampleValue(fieldName);
            if (!example || /^example_/.test(example)) {
                missingExamples.push(
                    `${path.relative(algorithmRoot, file)}:${fieldName}`
                );
            }
        });
    });

    expect(directAntFormImports).toEqual([]);
    expect(missingExamples).toEqual([]);
});

test('uses examples accepted by the existing list and property converters', () => {
    expect(inferExampleValue('sources').split(','))
        .toEqual(['1:marko', '2:vadas']);
    expect(inferExampleValue('vertex_list').split(','))
        .toEqual(['1:marko', '2:vadas', '4:josh', '6:peter']);
    expect(formatPropertiesValue(inferExampleValue('properties')))
        .toEqual({weight: 0.1});
    expect(inferExampleValue('weight_by')).toBe('weight');
    expect(inferExampleValue('default_weight')).toBe('1.0');
});

test('keeps group_property compatible with its real numeric control and validator', async () => {
    const fusiformSource = fs.readFileSync(
        path.resolve(__dirname, '../Oltp/FusiformSimilarity/index.js'),
        'utf8'
    );
    const groupPropertyPattern = new RegExp(
        '<Form\\.Item(?:(?!<\\/Form\\.Item>)[\\s\\S])*?'
        + 'name=[\'"]group_property[\'"]'
        + '(?:(?!<\\/Form\\.Item>)[\\s\\S])*?<\\/Form\\.Item>'
    );
    const groupPropertyItem = fusiformSource.match(groupPropertyPattern)?.[0];
    const example = inferExampleValue('group_property');
    const numericExample = Number(example);

    expect(groupPropertyItem).toContain('<InputNumber />');
    expect(Number.isInteger(numericExample)).toBe(true);
    await expect(groupPropertyValidator(null, numericExample)).resolves.toBeUndefined();
});

test('renders examples through real shared and OLAP resource field components', () => {
    render(
        <GraphAnalysisContext.Provider
            value={{graphSpace: 'DEFAULT', graph: 'hugegraph', isVermeer: false}}
        >
            <AlgorithmPersistenceContext.Provider value='resource-example-test'>
                <Form>
                    <MaxDepthItem validator={validField} />
                    <OlapComputerItem />
                </Form>
            </AlgorithmPersistenceContext.Provider>
        </GraphAnalysisContext.Provider>
    );

    expect(screen.getByLabelText('max_depth')).toHaveValue('3');
    expect(screen.getByLabelText('k8s.computer_cpu'))
        .toHaveAttribute('placeholder', 'For example: 2');
    expect(screen.getByLabelText('k8s.worker_request_memory'))
        .toHaveAttribute('placeholder', 'For example: 1Gi');
});

test('defaults optional max_depth parameters to 3', () => {
    const algorithmRoot = path.resolve(__dirname, '..');
    const requiredFields = [];
    const fieldsWithoutDefault = [];

    algorithmSourceFiles(algorithmRoot).forEach(file => {
        const source = fs.readFileSync(file, 'utf8');
        const itemBlocks = source.match(/<Form\.Item\b[\s\S]*?<\/Form\.Item>/g) || [];

        itemBlocks.forEach(block => {
            if (!/name\s*=\s*['"]max_depth['"]/.test(block)) {
                return;
            }
            const isRequired = /required\s*:\s*true/.test(block);
            const hasDefault = /initialValue\s*=\s*\{3\}/.test(block)
                || /max_depth\s*:\s*3/.test(source);
            if (isRequired) {
                requiredFields.push(path.relative(algorithmRoot, file));
            }
            if (!hasDefault) {
                fieldsWithoutDefault.push(path.relative(algorithmRoot, file));
            }
        });
    });

    expect(requiredFields).toEqual([]);
    expect(fieldsWithoutDefault).toEqual([]);
});

test('resets an existing form when the next graph has no saved draft', async () => {
    const view = renderForm();
    fireEvent.change(screen.getByLabelText('source'), {target: {value: '1:alice'}});

    view.rerender(formTree('empty-graph'));

    await waitFor(() => expect(screen.getByLabelText('source')).toHaveValue(''));
});

test('isolates storage keys by login user and schema version', () => {
    const alice = algorithmFormStorageKey('DEFAULT', 'hugegraph', 'K-out', 'alice');
    const bob = algorithmFormStorageKey('DEFAULT', 'hugegraph', 'K-out', 'bob');

    expect(alice).not.toBe(bob);
    expect(alice).toContain('hubble.algorithm.v1.alice.');
});

test('logout cleanup removes only the current user algorithm drafts', () => {
    const alice = algorithmFormStorageKey('DEFAULT', 'hugegraph', 'K-out', 'alice');
    const bob = algorithmFormStorageKey('DEFAULT', 'hugegraph', 'K-out', 'bob');
    window.localStorage.setItem(alice, '{"source":"1:alice"}');
    window.localStorage.setItem(bob, '{"source":"1:bob"}');

    clearPersistedAlgorithmFormsForUser('alice');

    expect(window.localStorage.getItem(alice)).toBeNull();
    expect(window.localStorage.getItem(bob)).not.toBeNull();
});

test('ignores malformed drafts and unavailable browser storage', async () => {
    const key = algorithmFormStorageKey('DEFAULT', 'hugegraph', 'K-out');
    window.localStorage.setItem(key, '{bad json');
    const setItem = jest.spyOn(Storage.prototype, 'setItem')
        .mockImplementationOnce(() => {
            throw new DOMException('quota exceeded', 'QuotaExceededError');
        });

    renderForm();
    await waitFor(() => expect(screen.getByLabelText('source')).toHaveValue(''));
    expect(() => fireEvent.change(
        screen.getByLabelText('source'), {target: {value: '1:alice'}}
    )).not.toThrow();

    setItem.mockRestore();
});

test('isolates drafts and reset only clears the current graph', () => {
    const current = algorithmFormStorageKey('DEFAULT', 'hugegraph', 'K-out');
    const other = algorithmFormStorageKey('DEFAULT', 'other', 'K-out');
    window.localStorage.setItem(current, '{"source":"1:alice"}');
    window.localStorage.setItem(other, '{"source":"1:bob"}');

    clearPersistedAlgorithmForms('DEFAULT', 'hugegraph');

    expect(window.localStorage.getItem(current)).toBeNull();
    expect(window.localStorage.getItem(other)).not.toBeNull();
});
