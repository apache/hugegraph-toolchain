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

import {autocompletion, closeBrackets} from '@codemirror/autocomplete';
import {redoDepth, undoDepth} from '@codemirror/commands';
import {syntaxHighlighting, HighlightStyle} from '@codemirror/language';
import {basicSetup, EditorView} from 'codemirror';
import {useRef, useEffect} from 'react';
import {placeholder as cmplaceholder} from '@codemirror/view';
import {Annotation, Compartment, EditorState, Transaction} from '@codemirror/state';
import syntaxConfig from './syntax';
import {tags} from '@lezer/highlight';
import {useTranslation} from 'react-i18next';

const controlledValueSync = Annotation.define();

const editingExtensions = (readOnly, hints) => [
    EditorView.editable.of(!readOnly),
    EditorState.readOnly.of(readOnly),
    readOnly ? [] : closeBrackets(),
    readOnly ? [] : autocompletion({override: [context => {
        const before = context.matchBefore(/\w+/);
        if (!context.explicit && !before) {
            return null;
        }
        return {from: before ? before.from : context.pos, options: hints, validFor: /^\w*$/};
    }]}),
];

const CodeEditor = ({
    value,
    placeholder,
    onChange,
    lang = 'gremlin',
    readOnly = false,
    ariaLabel,
    id,
    'aria-invalid': ariaInvalid,
    'aria-describedby': ariaDescribedBy,
    'aria-required': ariaRequired,
    minHeight,
    lineWrapping = false,
    metaEnterNewline = false,
    resetHistoryOnExternalChange = false,
    onExecutionShortcut,
}) => {
    const {t} = useTranslation();
    const editor = useRef();
    const cm = useRef();
    const createEditorState = useRef();
    const formAccessibility = useRef(new Compartment());
    const editingMode = useRef(new Compartment());
    const restoreFocus = useRef(false);
    const currentReadOnly = useRef(readOnly);
    currentReadOnly.current = readOnly;
    const formAttributes = useRef({});
    formAttributes.current = Object.fromEntries([['id', id], ['aria-invalid', ariaInvalid],
        ['aria-describedby', ariaDescribedBy], ['aria-required', ariaRequired]]
        .filter(([, value]) => value !== undefined && value !== null)
        .map(([key, value]) => [key, String(value)]));
    const currentValue = useRef(value ?? '');
    currentValue.current = value ?? '';
    const onChangeRef = useRef(onChange);
    const executionShortcutRef = useRef(onExecutionShortcut);
    onChangeRef.current = onChange;
    executionShortcutRef.current = onExecutionShortcut;
    const resolvedPlaceholder = placeholder ?? t('analysis.query.placeholder');

    useEffect(() => {
        const syntax = syntaxConfig[lang] ?? syntaxConfig.default;

        const myHighlightStyle = HighlightStyle.define([
            {tag: tags.keyword, color: '#fc6eee'},
            {tag: tags.function, color: '#ff0'},
            {tag: tags.string, color: '#067d17'},
            {tag: tags.comment, color: '#6a737d', fontStyle: 'italic'},
            {tag: tags.propertyName, color: '#005cc5'},
        ]);

        createEditorState.current = doc => EditorState.create({
            doc,
            extensions: [
                EditorView.domEventHandlers({
                    keydown: (event, view) => {
                        if (view.state.readOnly || event.key !== 'Enter'
                            || (!event.metaKey && !event.ctrlKey)
                            || event.altKey || event.shiftKey
                            || event.isComposing
                            || !executionShortcutRef.current) {
                            return false;
                        }
                        event.preventDefault();
                        executionShortcutRef.current();
                        return true;
                    },
                }),
                basicSetup,
                formAccessibility.current.of(EditorView.contentAttributes.of(formAttributes.current)),
                editingMode.current.of(editingExtensions(currentReadOnly.current, syntax.hint)),
                lineWrapping ? EditorView.lineWrapping : [],
                syntax.language ?? [],
                syntaxHighlighting(myHighlightStyle),
                metaEnterNewline
                    ? EditorView.domEventHandlers({
                        keydown: (event, view) => {
                            if (view.state.readOnly || event.key !== 'Enter' || !event.metaKey
                                || event.ctrlKey || event.altKey || event.shiftKey
                                || event.isComposing) {
                                return false;
                            }
                            view.dispatch(view.state.replaceSelection('\n'));
                            return true;
                        },
                    })
                    : [],
                ariaLabel ? EditorView.contentAttributes.of({
                    'aria-label': ariaLabel,
                }) : [],
                EditorView.updateListener.of(e => {
                    if (e.docChanged && onChangeRef.current && e.transactions.some(transaction => (
                        transaction.docChanged && !transaction.annotation(controlledValueSync)
                    ))) {
                        onChangeRef.current(e.state.doc.toString());
                    }
                }),
                EditorView.theme(
                    {
                        '&': {
                            color: '#000',
                            'min-height': minHeight ? `${minHeight}px` : undefined,
                        },
                        '.cm-scroller': {
                            'min-height': minHeight ? `${minHeight}px` : undefined,
                        },
                        '&.cm-focused': {
                            outline: '0',
                        },
                        '.cm-activeLine': {
                            'background-color': 'transparent',
                        },
                    }
                ),
                cmplaceholder(resolvedPlaceholder),
            ],
        });
        cm.current = new EditorView({
            state: createEditorState.current(currentValue.current),
            parent: editor.current,
        });

        return () => {
            restoreFocus.current = false;
            cm.current.destroy();
        };
    }, [ariaLabel, lang, lineWrapping, metaEnterNewline, minHeight, resolvedPlaceholder]);

    useEffect(() => {
        const view = cm.current;
        if (view.state.readOnly === readOnly) return;
        const {ownerDocument} = view.contentDOM;
        if (readOnly) restoreFocus.current = view.hasFocus;
        const syntax = syntaxConfig[lang] ?? syntaxConfig.default;
        view.dispatch({effects: editingMode.current.reconfigure(editingExtensions(readOnly, syntax.hint))});
        if (!readOnly) {
            // The browser may drop focus when contenteditable becomes false.
            // Leave focus alone if the user has moved it to another control.
            if (restoreFocus.current && ownerDocument.activeElement === ownerDocument.body) view.focus();
            restoreFocus.current = false;
        }
    }, [lang, readOnly]);

    useEffect(() => {
        cm.current.dispatch({effects: formAccessibility.current.reconfigure(
            EditorView.contentAttributes.of(formAttributes.current)
        )});
    }, [id, ariaInvalid, ariaDescribedBy, ariaRequired]);

    useEffect(() => {
        const view = cm.current;
        if (value == null || value === view.state.doc.toString()) return;
        if (resetHistoryOnExternalChange && (undoDepth(view.state) || redoDepth(view.state))) {
            view.setState(createEditorState.current(value));
            return;
        }
        view.dispatch({
            changes: {from: 0, to: view.state.doc.length, insert: value},
            annotations: [controlledValueSync.of(true), Transaction.addToHistory.of(false)],
        });
    }, [resetHistoryOnExternalChange, value]);

    return (
        <div ref={editor} />
    );
};

export default CodeEditor;
