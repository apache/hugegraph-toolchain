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

import PageHeader from '../../components/PageHeader';
import {
    Alert, Button, Empty, Row, Col, Input, Modal, Table, Space, Spin, Tag,
    message,
} from 'antd';
import {LinkOutlined} from '@ant-design/icons';
import {useState, useEffect, useLayoutEffect, useCallback, useRef} from 'react';
import {useTranslation} from 'react-i18next';
import EditLayer from './EditLayer';
import TableHeader from '../../components/TableHeader';
import {LOADER_DOCS_URL, sourceTypeOptions} from './config';
import * as api from '../../api';
import {useAuthContext} from '../../auth/AuthContext';
import {USER_CHANGE_EVENT} from '../../utils/user';
import RowActionButton from '../../components/RowActionButton';
import DataPreparationNav from '../../components/DataPreparationNav';
import styles from './index.module.scss';

const feedbackForDelete = status => status === 403 ? 'datasource.delete_forbidden' : 'datasource.delete_unconfirmed';

const DatasourceContent = () => {
    const {t} = useTranslation();
    const [data, setData] = useState([]);
    const [selectedItems, setSelectedItems] = useState([]);
    const [editLayer, setEditLayer] = useState(false);
    const [refresh, setRefresh] = useState(false);
    const [query, setQuery] = useState('');
    const [pagination, setPagination] = useState({pageSize: 10, current: 1});
    const {current: page} = pagination;
    const [loading, setLoading] = useState(true);
    const [loadError, setLoadError] = useState(false);
    const [reloadToken, setReloadToken] = useState(0);
    const listRequest = useRef(null);

    const [deleteTarget, setDeleteTarget] = useState(null);
    const [deleting, setDeleting] = useState(false);
    const [deleteFeedback, setDeleteFeedback] = useState(null);
    const deleteRequest = useRef(null);
    const active = useRef(false);

    useLayoutEffect(() => {
        // Retire immediately when the session changes, before the provider commits the new identity.
        const retire = () => {
            active.current = false;
            deleteRequest.current?.abort();
        };
        active.current = true;
        window.addEventListener(USER_CHANGE_EVENT, retire);
        return () => {
            retire();
            window.removeEventListener(USER_CHANGE_EVENT, retire);
        };
    }, []);

    const confirmDelete = useCallback(id => {
        setDeleteFeedback(null);
        setDeleteTarget({ids: [id], batch: false});
    }, []);

    const cancelDelete = useCallback(() => {
        if (!deleteRequest.current) {
            setDeleteTarget(null);
        }
    }, []);

    const handleDelete = useCallback(async () => {
        if (!active.current || !deleteTarget || deleteRequest.current) {
            return;
        }
        const controller = new AbortController();
        deleteRequest.current = controller;
        setDeleting(true);
        setDeleteFeedback(null);
        const {ids, batch} = deleteTarget;
        try {
            const config = {
                suppressBusinessErrorToast: true,
                preserveThrottleStatus: true,
                signal: controller.signal,
            };
            const response = await (batch ? api.manage.delBatchDatasource(ids, config)
                : api.manage.delDatasource(ids[0], config));
            if (!active.current) {
                return;
            }
            if (response?.status !== 200) {
                // The request layer already displays the server's rate-limit warning.
                if (response?.status !== 429) {
                    setDeleteFeedback(feedbackForDelete(response?.status));
                }
                return;
            }
            message.success(t('common.msg.delete_success'));
            setSelectedItems(current => current.filter(id => !ids.includes(id)));
            setRefresh(value => !value);
            setDeleteTarget(null);
        }
        catch (error) {
            const rejection = error?.response ?? error;
            const {status, data} = rejection ?? {};
            // The request layer owns session expiry and redirect handling.
            if (active.current && status !== 401 && data?.status !== 401) {
                setDeleteFeedback(feedbackForDelete(status === 403 ? status : data?.status));
            }
        }
        finally {
            deleteRequest.current = null;
            if (active.current) {
                setDeleting(false);
            }
        }
    }, [deleteTarget, t]);

    const handleTable = useCallback(newPagination => {
        setPagination(newPagination);
    }, []);

    const handleSearch = useCallback(val => setQuery(val), []);

    const handleShowLayer = useCallback(() => setEditLayer(true), []);

    const handleHideLayer = useCallback(() => setEditLayer(false), []);

    const handleRefresh = useCallback(() => setRefresh(!refresh), [refresh]);

    const retryList = useCallback(() => setReloadToken(value => value + 1), []);

    const rowKey = useCallback(record => record.datasource_id, []);

    const columns = [
        {
            title: t('datasource.col.name'),
            dataIndex: 'datasource_name',
        },
        {
            title: t('datasource.col.type'),
            dataIndex: 'datasource_config',
            width: 200,
            align: 'center',
            render: config => {
                const option = sourceTypeOptions.find(item => item.value === config.type);
                return option?.labelKey ? t(option.labelKey) : option?.label;
            },
        },
        {
            title: t('datasource.col.creator'),
            dataIndex: 'creator',
            align: 'center',
            width: 200,
            render: value => value || t('datasource.creator_not_recorded'),
        },
        {
            title: t('datasource.col.create_time'),
            dataIndex: 'create_time',
            width: 240,
            align: 'center',
        },
        {
            title: t('datasource.col.operation'),
            dataIndex: 'datasource_id',
            align: 'center',
            width: 140,
            render: val => {
                return (
                    <Space>
                        <RowActionButton onAction={confirmDelete} value={val}>
                            {t('common.action.delete')}
                        </RowActionButton>
                    </Space>
                );
            },
        },
    ];

    const delBatch = useCallback(() => {
        if (selectedItems.length === 0) {
            message.error(t('common.msg.select_one'));
            return;
        }

        setDeleteFeedback(null);
        setDeleteTarget({ids: selectedItems, batch: true});
    }, [selectedItems, t]);

    useEffect(() => {
        const token = Symbol('datasource-list');
        listRequest.current = token;
        setLoading(true);
        setLoadError(false);
        api.manage.getDatasourceList({
            query,
            page_no: page,
        }).then(res => {
            if (listRequest.current !== token) {
                return;
            }
            if (res.status === 200) {
                setData(res.data.records);
                setPagination(value => ({...value, total: res.data.total}));
                return;
            }
            setData([]);
            setLoadError(true);
        }).catch(() => {
            if (listRequest.current === token) {
                setData([]);
                setLoadError(true);
            }
        }).finally(() => {
            if (listRequest.current === token) {
                setLoading(false);
            }
        });

        return () => {
            if (listRequest.current === token) {
                listRequest.current = null;
            }
        };
    }, [refresh, reloadToken, query, page]);

    return (
        <>
            <PageHeader
                onBack={false}
                title={t('datasource.title')}
            >
                <Row justify='space-between' align='middle' gutter={[12, 12]}>
                    <Col>
                        <Button
                            type='link'
                            href={LOADER_DOCS_URL}
                            target='_blank'
                            rel='noopener noreferrer'
                            icon={<LinkOutlined />}
                        >
                            {t('datasource.form.loader_docs')}
                        </Button>
                    </Col>
                    <Col><Input.Search placeholder={t('datasource.search_placeholder')} onSearch={handleSearch} /></Col>
                </Row>
            </PageHeader>

            <DataPreparationNav active='datasource' />

            <div className='container'>
                {loadError && (
                    <Alert
                        showIcon
                        type='error'
                        title={t('datasource.load_failed')}
                        action={(
                            <Button size='small' onClick={retryList}>
                                {t('datasource.retry')}
                            </Button>
                        )}
                    />
                )}
                <TableHeader>
                    <Space>
                        <Button type='primary' onClick={handleShowLayer}>{t('datasource.create')}</Button>
                        <Button disabled={selectedItems.length === 0} onClick={delBatch}>
                            {t('datasource.delete')}
                        </Button>
                        <span>{t('datasource.selected_count', {
                            selected: selectedItems.length,
                            total: data.length,
                        })}
                        </span>
                    </Space>
                </TableHeader>
                <Spin spinning={loading}>
                    <Table
                        columns={columns}
                        rowKey={rowKey}
                        dataSource={data}
                        rowSelection={{
                            type: 'checkbox',
                            selectedRowKeys: selectedItems,
                            onChange: selectedRowKeys => {
                                setSelectedItems(selectedRowKeys);
                            },
                        }}
                        pagination={pagination}
                        onChange={handleTable}
                        locale={{
                            emptyText: (
                                <Empty
                                    description={(
                                        <div>
                                            <strong>{t('datasource.empty_title')}</strong>
                                            <p>{t('datasource.empty_description')}</p>
                                            <div className={styles.supportedSources}>
                                                <span>{t('datasource.supported_types')}</span>
                                                <Space size={[6, 6]} wrap>
                                                    {sourceTypeOptions.map(option => (
                                                        <Tag key={option.value}>
                                                            {option.labelKey
                                                                ? t(option.labelKey)
                                                                : option.label}
                                                        </Tag>
                                                    ))}
                                                </Space>
                                            </div>
                                            <a
                                                href={LOADER_DOCS_URL}
                                                target='_blank'
                                                rel='noopener noreferrer'
                                            >
                                                {t('datasource.form.loader_docs')}
                                            </a>
                                        </div>
                                    )}
                                >
                                    <Button type='primary' onClick={handleShowLayer}>
                                        {t('datasource.create')}
                                    </Button>
                                </Empty>
                            ),
                        }}
                    />
                </Spin>
                <Modal
                    open={deleteTarget !== null}
                    title={t('datasource.delete_title')}
                    onOk={handleDelete}
                    onCancel={cancelDelete}
                    confirmLoading={deleting}
                    cancelButtonProps={{disabled: deleting}}
                    closable={false}
                    maskClosable={false}
                    keyboard={!deleting}
                >
                    <p>{t('datasource.delete_content')}</p>
                    {deleteFeedback && <Alert type='error' message={t(deleteFeedback)} showIcon />}
                </Modal>
                <EditLayer
                    visible={editLayer}
                    onCancel={handleHideLayer}
                    refresh={handleRefresh}
                />
            </div>
        </>
    );
};

const Datasource = () => {
    const {identityEpoch} = useAuthContext();
    return <DatasourceContent key={identityEpoch} />;
};

export default Datasource;
