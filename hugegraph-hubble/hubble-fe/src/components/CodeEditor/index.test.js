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

import {act, fireEvent, render} from '@testing-library/react';
import {EditorView} from 'codemirror';
import {Transaction} from '@codemirror/state';
import {undo, undoDepth} from '@codemirror/commands';
import CodeEditor from './index';

jest.mock('react-i18next', () => {
    const translate = key => key;
    return {useTranslation: () => ({t: translate})};
});

it('keeps focus when controlled callbacks change after input', () => {
    const firstExecution = jest.fn();
    const nextExecution = jest.fn();
    const firstChange = jest.fn();
    const nextChange = jest.fn();
    const {container, rerender} = render(
        <CodeEditor
            value=''
            onChange={firstChange}
            onExecutionShortcut={firstExecution}
        />
    );
    const originalEditor = container.querySelector('.cm-editor');
    const content = container.querySelector('.cm-content');
    content.focus();

    rerender(
        <CodeEditor
            value='x'
            onChange={nextChange}
            onExecutionShortcut={nextExecution}
        />
    );

    expect(container.querySelector('.cm-editor')).toBe(originalEditor);
    expect(document.activeElement).toBe(content);
    expect(firstChange).not.toHaveBeenCalled();
    expect(nextChange).not.toHaveBeenCalled();

    fireEvent.keyDown(content, {key: 'Enter', ctrlKey: true});
    expect(firstExecution).not.toHaveBeenCalled();
    expect(nextExecution).toHaveBeenCalledTimes(1);
});


it('preserves the generated controlled value through pending read-only transitions', () => {
    const onChange = jest.fn();
    const {container, rerender} = render(<CodeEditor value='' onChange={onChange} />);
    const originalEditor = container.querySelector('.cm-editor');
    const gremlin = 'g.V().hasLabel("person").limit(3)';
    rerender(<CodeEditor value={gremlin} readOnly onChange={onChange} />);
    expect(container.querySelector('.cm-editor')).toBe(originalEditor);
    expect(container.querySelector('.cm-content')).toHaveTextContent(gremlin);
    rerender(<CodeEditor value={gremlin} readOnly={false} onChange={onChange} />);
    expect(container.querySelector('.cm-content')).toHaveTextContent(gremlin);
    fireEvent.focus(container.querySelector('.cm-content'));
    expect(onChange).not.toHaveBeenCalled();
});

it('keeps selection and undo across a temporary read-only query run', () => {
    const onChange = jest.fn();
    const execute = jest.fn();
    const original = 'g.V()';
    const edited = 'g.V().limit(3)';
    const selected = {anchor: 10, head: 13};
    const props = {onChange, onExecutionShortcut: execute, ariaLabel: 'Gremlin query'};
    const {container, rerender} = render(<CodeEditor {...props} value={original} />);
    const root = container.querySelector('.cm-editor');
    const content = container.querySelector('.cm-content');
    const view = EditorView.findFromDOM(root);
    act(() => view.dispatch({
        changes: {from: original.length, insert: '.limit(3)'},
        selection: selected,
        annotations: Transaction.userEvent.of('input.type'),
    }));
    expect(onChange).toHaveBeenCalledWith(edited);
    onChange.mockClear();

    rerender(<CodeEditor {...props} value={edited} readOnly />);
    expect(container.querySelector('.cm-editor')).toBe(root);
    expect(view.state.selection.main).toMatchObject(selected);
    expect(content).toHaveAttribute('contenteditable', 'false');
    expect(content).toHaveAttribute('aria-readonly', 'true');
    expect(content).toHaveAccessibleName('Gremlin query');
    fireEvent.keyDown(content, {key: 'Enter', ctrlKey: true});
    expect(execute).not.toHaveBeenCalled();
    act(() => { expect(undo(view)).toBe(false); });
    expect(view.state.doc.toString()).toBe(edited);
    expect(onChange).not.toHaveBeenCalled();

    rerender(<CodeEditor {...props} value={edited} />);
    expect(container.querySelector('.cm-editor')).toBe(root);
    expect(view.state.selection.main).toMatchObject(selected);
    expect(content).toHaveAttribute('contenteditable', 'true');
    expect(content).not.toHaveAttribute('aria-readonly');
    fireEvent.keyDown(content, {key: 'Enter', ctrlKey: true});
    expect(execute).toHaveBeenCalledTimes(1);
    act(() => { expect(undo(view)).toBe(true); });
    expect(view.state.doc.toString()).toBe(original);
    expect(onChange).toHaveBeenLastCalledWith(original);
});

it.each([false, true])('restores dropped focus only when no other control has focus (%s)', movedFocus => {
    const fields = readOnly => (
        <>
            <CodeEditor value='g.V()' readOnly={readOnly} />
            <button type='button'>Other control</button>
        </>
    );
    const {container, rerender} = render(fields(false));
    const content = container.querySelector('.cm-content');
    const other = container.querySelector('button');
    content.focus();
    rerender(fields(true));
    if (movedFocus) {
        other.focus();
    }
    else {
        content.blur();
    }
    rerender(fields(false));
    expect(document.activeElement).toBe(movedFocus ? other : content);
});

it('blocks the newline shortcut in read-only mode and restores it for the same view', () => {
    const {container, rerender} = render(<CodeEditor value='g.V()' readOnly metaEnterNewline />);
    const root = container.querySelector('.cm-editor');
    const content = container.querySelector('.cm-content');
    const view = EditorView.findFromDOM(root);
    fireEvent.keyDown(content, {key: 'Enter', metaKey: true});
    expect(view.state.doc.lines).toBe(1);

    rerender(<CodeEditor value='g.V()' metaEnterNewline />);
    expect(container.querySelector('.cm-editor')).toBe(root);
    fireEvent.keyDown(content, {key: 'Enter', metaKey: true});
    expect(view.state.doc.lines).toBe(2);
});

it('does not turn focus and layout updates into document changes', () => {
    const onChange = jest.fn();
    const {container} = render(<CodeEditor value='g.V()' onChange={onChange} />);
    fireEvent.focus(container.querySelector('.cm-content'));
    expect(onChange).not.toHaveBeenCalled();
});

it('synchronizes external history and generated values without echoing them as user edits', () => {
    const onChange = jest.fn();
    const {container, rerender} = render(<CodeEditor value='g.V()' onChange={onChange} />);
    const view = EditorView.findFromDOM(container.querySelector('.cm-editor'));
    rerender(<CodeEditor value='g.E()' onChange={onChange} />);
    expect(view.state.doc.toString()).toBe('g.E()');
    rerender(<CodeEditor value='' onChange={onChange} />);
    expect(view.state.doc.toString()).toBe('');
    expect(onChange).not.toHaveBeenCalled();
    expect(undo(view)).toBe(false);
});

it('clears the previous query history when a new generated draft replaces it', () => {
    const onChange = jest.fn();
    const oldQuery = 'g.V().limit(10)';
    const edited = 'g.V()';
    const generated = 'g.V().limit(3)';
    const fields = (value, readOnly = false) => (
        <CodeEditor value={value} readOnly={readOnly} onChange={onChange} resetHistoryOnExternalChange />
    );
    const {container, rerender} = render(fields(oldQuery));
    const root = container.querySelector('.cm-editor');
    const view = EditorView.findFromDOM(root);
    act(() => view.dispatch({
        changes: {from: edited.length, to: oldQuery.length},
        annotations: Transaction.userEvent.of('delete.backward'),
    }));
    expect(onChange).toHaveBeenLastCalledWith(edited);
    onChange.mockClear();
    rerender(fields(edited));
    expect(undoDepth(view.state)).toBe(1);
    rerender(fields('', true));
    rerender(fields(generated, true));
    rerender(fields(generated));
    expect(container.querySelector('.cm-editor')).toBe(root);
    expect(view.state.doc.toString()).toBe(generated);
    expect(onChange).not.toHaveBeenCalled();
    expect(undoDepth(view.state)).toBe(0);
    expect(undo(view)).toBe(false);
});

it.each(['input.type', 'input.paste'])(
    'emits real CodeMirror %s edits and undo after an external value sync', userEvent => {
        const onChange = jest.fn();
        const {container, rerender} = render(<CodeEditor value='' onChange={onChange} />);
        rerender(<CodeEditor value='g.V()' onChange={onChange} />);
        const view = EditorView.findFromDOM(container.querySelector('.cm-editor'));
        act(() => view.dispatch({
            changes: {from: 5, insert: '.limit(3)'},
            annotations: Transaction.userEvent.of(userEvent),
        }));
        expect(onChange).toHaveBeenNthCalledWith(1, 'g.V().limit(3)');
        act(() => {
            expect(undo(view)).toBe(true);
        });
        expect(onChange).toHaveBeenNthCalledWith(2, 'g.V()');
    }
);


it.each([
    ['gremlin', "g.V().hasLabel('person').has('name', '" + 'a'.repeat(200) + "').limit(10)"],
    ['cypher', "MATCH (n:person) WHERE n.name = '" + 'a'.repeat(200) + "' RETURN n LIMIT 10"],
])('keeps editing, undo and execution intact with %s soft-wrapping', (lang, value) => {
    const onChange = jest.fn();
    const execute = jest.fn();
    const {container} = render(
        <CodeEditor value={value} lang={lang} lineWrapping onChange={onChange} onExecutionShortcut={execute} />
    );
    const view = EditorView.findFromDOM(container.querySelector('.cm-editor'));
    expect(view.lineWrapping).toBe(true);
    expect(view.state.doc.lines).toBe(1);
    expect(view.state.doc.toString()).toBe(value);
    const limitStart = value.lastIndexOf('10');
    act(() => view.dispatch({
        changes: {from: limitStart, to: limitStart + 2, insert: '25'},
        annotations: Transaction.userEvent.of('input.type'),
    }));
    const edited = value.slice(0, limitStart) + '25' + value.slice(limitStart + 2);
    expect(onChange).toHaveBeenLastCalledWith(edited);
    expect(view.state.doc.lines).toBe(1);
    act(() => {
        expect(undo(view)).toBe(true);
    });
    expect(view.state.doc.toString()).toBe(value);
    expect(onChange).toHaveBeenLastCalledWith(value);
    onChange.mockClear();
    fireEvent.keyDown(container.querySelector('.cm-content'), {key: 'Enter', ctrlKey: true});
    expect(execute).toHaveBeenCalledTimes(1);
    expect(onChange).not.toHaveBeenCalled();
});


it('connects form errors to the real editable content and updates accessibility without rebuilding or losing undo', () => {
    const onChange = jest.fn();
    const {container, rerender} = render(<>
        <div id='schema_help'>Schema is required</div>
        <CodeEditor id='schema' value='g.V()' onChange={onChange} aria-required />
    </>);
    const root = container.querySelector('.cm-editor');
    const content = container.querySelector('.cm-content');
    const view = EditorView.findFromDOM(root);
    expect(content).toHaveAttribute('id', 'schema');
    expect(content).toHaveAttribute('aria-required', 'true');
    content.focus();
    act(() => view.dispatch({changes: {from: 5, insert: '.limit(1)'},
        annotations: Transaction.userEvent.of('input.type')}));
    rerender(<>
        <div id='schema_help'>Schema is required</div>
        <CodeEditor id='schema' value='g.V().limit(1)' onChange={onChange}
            aria-required aria-invalid='true' aria-describedby='schema_help' />
    </>);
    expect(container.querySelector('.cm-editor')).toBe(root);
    expect(document.activeElement).toBe(content);
    expect(content).toHaveAttribute('aria-invalid', 'true');
    expect(content).toHaveAccessibleDescription('Schema is required');
    expect(onChange).toHaveBeenCalledTimes(1);
    act(() => { expect(undo(view)).toBe(true); });
    expect(view.state.doc.toString()).toBe('g.V()');
    rerender(<>
        <div id='schema_help'>Schema is required</div>
        <CodeEditor value='g.V()' onChange={onChange} aria-required={false} />
    </>);
    expect(container.querySelector('.cm-editor')).toBe(root);
    expect(content).not.toHaveAttribute('id');
    expect(content).not.toHaveAttribute('aria-invalid');
    expect(content).not.toHaveAttribute('aria-describedby');
    expect(content).toHaveAttribute('aria-required', 'false');
});
