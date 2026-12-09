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

import {Button, Select, Space} from 'antd';
import {useCallback, useEffect, useId, useState} from 'react';
import {useTranslation} from 'react-i18next';

export const LABEL_PAGE_SIZE = 10;
export const LABEL_PAGE_DEFAULTS = {page_size: LABEL_PAGE_SIZE, name_order: 'asc'};
export const LABEL_ERROR_CONFIG = {suppressBusinessErrorToast: true};
const SEARCH_DELAY_MS = 250;
const EMPTY_LABELS = [];
const EMPTY_LABEL = {};

export const useMappingLabel = (name, initialLabels, fetchLabel) => {
    const [selected, setSelected] = useState(null);
    const [failedName, setFailedName] = useState(null);
    const [retry, setRetry] = useState(0);
    const knownLabel = selected ?? initialLabels.find(item => item.name === name);
    const needsLookup = Boolean(name && !knownLabel && fetchLabel);
    const error = needsLookup && name === failedName;

    useEffect(() => {
        if (!needsLookup) {
            return undefined;
        }
        let active = true;
        setFailedName(null);
        fetchLabel(name).then(response => {
            if (response.status !== 200 || response.data?.name !== name) {
                throw new Error('mapping label unavailable');
            }
            if (active) {
                setSelected(response.data);
            }
        }).catch(() => {
            if (active) {
                setFailedName(name);
            }
        });
        return () => { active = false; };
    }, [fetchLabel, name, needsLookup, retry]);

    const retryLabel = useCallback(() => setRetry(value => value + 1), []);
    const clearLabel = useCallback(() => setSelected(null), []);

    return {
        label: knownLabel ?? EMPTY_LABEL,
        setSelected,
        clearLabel,
        loading: needsLookup && !error,
        error,
        retry: retryLabel,
    };
};

const initialBrowse = {query: '', page: 1};

const MappingLabelSelect = ({
    initialLabels, initialTotal, fetchPage, selection, onChange, ...selectProps
}) => {
    const {t} = useTranslation();
    const hintId = useId();
    const [browse, setBrowse] = useState(initialBrowse);
    const [result, setResult] = useState(null);
    const [open, setOpen] = useState(false);
    const [failed, setFailed] = useState(null);
    const {query, page} = browse;
    const fromInitialPage = query === '' && page === 1;
    const currentResult = !fromInitialPage && result?.query === query && result?.page === page ? result : null;
    const loading = Boolean(fetchPage && !fromInitialPage && !currentResult && failed !== browse);
    const canAdvance = fetchPage && !loading && failed !== browse
        && (currentResult?.total ?? initialTotal) > page * LABEL_PAGE_SIZE;
    const labelOptions = [...(currentResult?.records ?? (fromInitialPage ? initialLabels : EMPTY_LABELS))];
    if (selection.label.name && !labelOptions.some(item => item.name === selection.label.name)) {
        labelOptions.unshift(selection.label);
    }

    useEffect(() => {
        if (!fetchPage || fromInitialPage) {
            return undefined;
        }

        let active = true;
        const timer = setTimeout(() => {
            fetchPage({
                page_no: page,
                ...LABEL_PAGE_DEFAULTS,
                ...(query ? {content: query} : {}),
            }).then(response => {
                if (response.status !== 200 || !Array.isArray(response.data?.records)) {
                    throw new Error('mapping labels unavailable');
                }
                if (active) {
                    const {records, total} = response.data;
                    setResult({query, page, total, records});
                }
            }).catch(() => {
                if (active) {
                    setFailed(browse);
                }
            });
        }, query && page === 1 ? SEARCH_DELAY_MS : 0);

        return () => {
            active = false;
            clearTimeout(timer);
        };
    }, [browse, fetchPage, fromInitialPage, page, query]);

    const search = useCallback(nextQuery => {
        setResult(null);
        setBrowse({query: nextQuery, page: 1});
    }, []);
    const loadMore = useCallback(() => {
        setBrowse(current => ({...current, page: current.page + 1}));
    }, []);
    const previousPage = useCallback(() => {
        setBrowse(current => ({...current, page: Math.max(1, current.page - 1)}));
    }, []);
    const retryPage = useCallback(() => {
        setBrowse(current => ({...current}));
    }, []);

    const change = useCallback((value, option) => {
        onChange?.(value, option);
        if (query) {
            search('');
        }
    }, [onChange, query, search]);

    return (
        <Space orientation='vertical' size={4} style={{display: 'flex'}}>
            {(selection.error || (failed === browse && !open)) && (
                <Space size={4} role='alert'>
                    <span>{t('task.edit.mapping_labels_failed')}</span>
                    <Button type='link' size='small' onClick={failed === browse && !open ? retryPage : selection.retry}>
                        {t('task.edit.mapping_labels_retry')}
                    </Button>
                </Space>
            )}
            <Select
                {...selectProps}
                style={{width: '100%'}}
                showSearch={fetchPage ? {filterOption: false, onSearch: search, searchValue: query} : false}
                onChange={change}
                aria-describedby={fetchPage
                    ? [selectProps['aria-describedby'], hintId].filter(Boolean).join(' ')
                    : selectProps['aria-describedby']}
                onOpenChange={setOpen}
                onInputKeyDown={event => {
                    if (event.key === 'PageDown' && failed === browse) {
                        event.preventDefault();
                        retryPage();
                    } else if (event.key === 'PageDown' && canAdvance) {
                        event.preventDefault();
                        loadMore();
                    } else if (event.key === 'PageUp' && page > 1 && !loading) {
                        event.preventDefault();
                        previousPage();
                    }
                }}
                loading={loading || selection.loading}
                options={labelOptions.map(item => ({label: item.name, value: item.name, info: item}))}
                popupRender={menu => (
                    <>
                        {menu}
                        {failed === browse && (
                            <Space size={4} role='alert' onMouseDown={event => event.preventDefault()}>
                                <span>{t('task.edit.mapping_labels_failed')}</span>
                                <Button type='link' size='small' onClick={retryPage}>
                                    {t('task.edit.mapping_labels_retry')}
                                </Button>
                            </Space>
                        )}
                        {(page > 1 || canAdvance) && (
                            <Space size={4} onMouseDown={event => event.preventDefault()}>
                                {page > 1 && (
                                    <Button type='link' size='small' disabled={loading} onClick={previousPage}>
                                        {t('task.edit.mapping_labels_previous')}
                                    </Button>
                                )}
                                {canAdvance && (
                                    <Button type='link' size='small' onClick={loadMore}>
                                        {t('task.edit.mapping_labels_next')}
                                    </Button>
                                )}
                            </Space>
                        )}
                    </>
                )}
            />
            {fetchPage && <span id={hintId}>{t('task.edit.mapping_labels_keyboard')}</span>}
        </Space>
    );
};

export default MappingLabelSelect;
