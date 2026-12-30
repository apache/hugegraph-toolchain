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

package org.apache.hugegraph.service.query;

import java.util.Date;
import java.util.Locale;
import java.util.concurrent.TimeUnit;

import org.apache.hugegraph.util.Ex;
import com.google.common.collect.ImmutableMap;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.http.HttpStatus;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Service;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.TransactionDefinition;
import org.springframework.transaction.annotation.Isolation;
import org.springframework.transaction.annotation.Transactional;
import org.springframework.transaction.support.TransactionTemplate;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.enums.AsyncTaskStatus;
import org.apache.hugegraph.entity.enums.ExecuteStatus;
import org.apache.hugegraph.entity.enums.ExecuteType;
import org.apache.hugegraph.entity.query.ExecuteHistory;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.mapper.query.ExecuteHistoryMapper;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.structure.Task;
import org.apache.hugegraph.util.HugeClientUtil;
import org.apache.hugegraph.util.PageUtil;
import com.baomidou.mybatisplus.core.conditions.query.QueryWrapper;
import com.baomidou.mybatisplus.core.metadata.IPage;
import com.baomidou.mybatisplus.core.toolkit.Wrappers;
import com.baomidou.mybatisplus.extension.plugins.pagination.Page;

import lombok.extern.log4j.Log4j2;

@Log4j2
@Service
public class ExecuteHistoryService {

    @Autowired
    private HugeConfig config;
    @Autowired
    private ExecuteHistoryMapper mapper;
    @Autowired
    private PlatformTransactionManager transactionManager;

    /**
     * 查询执行历史记录
     *
     * @param client HugeClient客户端
     * @param type 查询类型
     * @param current 当前页码
     * @param pageSize 每页记录数
     * @param text2Gremlin 是否需要展示text2Gremlin的执行历史记录
     * @return IPage<ExecuteHistory> 执行历史记录分页结果
     */
    public IPage<ExecuteHistory> list(HugeClient client, int type, long current,
                                      long pageSize, boolean text2Gremlin) {
        this.checkTypeValid(type);
        QueryWrapper<ExecuteHistory> query = Wrappers.query();
        query.eq("graphspace", client.getGraphSpaceName())
             .eq("graph", client.getGraphName())
             .in("execute_type", ExecuteType.getMatchedTypes(type))
             .orderByDesc("create_time");
        if (text2Gremlin) {
            query.apply("LENGTH(text) > 0");
        }
        Page<ExecuteHistory> page = new Page<>(current,
                                               PageUtil.boundedSize(pageSize));
        IPage<ExecuteHistory> results = this.mapper.selectPage(page, query);

        int limit = this.config.get(HubbleOptions.EXECUTE_HISTORY_SHOW_LIMIT);
        if (results.getTotal() > limit) {
            log.debug("Execute history total records: {}", results.getTotal());
            results.setTotal(limit);
        }
        results.getRecords().forEach(history -> this.refreshTask(client, history));
        return results;
    }

    private static boolean isAsyncQuery(ExecuteType type) {
        return type == ExecuteType.GREMLIN_ASYNC || type == ExecuteType.CYPHER_ASYNC;
    }

    private static boolean hasSubmittedTask(ExecuteHistory history) {
        Long id = history.getAsyncId();
        return isAsyncQuery(history.getType()) && id != null && id > Task.TASK_ID_NULL;
    }

    private boolean refreshTask(HugeClient client, ExecuteHistory history) {
        if (!hasSubmittedTask(history)) {
            return false;
        }
        try {
            Task task = client.task().get(history.getAsyncId());
            long end = task.completed() && task.updateTime() > 0 ?
                       task.updateTime() : System.currentTimeMillis();
            history.setDuration(task.createTime() > 0 ? Math.max(0L, end - task.createTime()) : 0L);
            history.setAsyncStatus(task.status().toUpperCase(Locale.ROOT));
            return false;
        } catch (RuntimeException e) {
            history.setDuration(0L);
            history.setAsyncStatus(AsyncTaskStatus.UNKNOWN);
            return e instanceof ServerException error &&
                   HugeClientUtil.isMissingTask(error, history.getAsyncId());
        }
    }

    private void checkTypeValid(int type) {
        Ex.check(type == ExecuteType.CYPHER.getValue() ||
                 type == ExecuteType.GREMLIN.getValue() ||
                 type == ExecuteType.ALGORITHM.getValue() ||
                 type == ExecuteType.GREMLIN_ASYNC.getValue() ||
                 type == ExecuteType.CYPHER_ASYNC.getValue() ||
                 type == ExecuteType.GREMLIN_ALL.getValue() ||
                 type == ExecuteType.CYPHER_ALL.getValue(),
                "executehistory type invalid");
    }

    public ExecuteHistory get(HugeClient client, int id) {
        ExecuteHistory history = this.findHistory(client, id);
        if (history != null) {
            this.refreshTask(client, history);
        }
        return history;
    }

    private ExecuteHistory findHistory(HugeClient client, int id) {
        QueryWrapper<ExecuteHistory> query = Wrappers.query();
        query.eq("id", id)
             .eq("graphspace", client.getGraphSpaceName())
             .eq("graph", client.getGraphName());
        return this.mapper.selectOne(query);
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void save(ExecuteHistory history) {
        if (this.mapper.insert(history) != 1) {
            throw new InternalException("entity.insert.failed", history);
        }
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void update(ExecuteHistory history) {
        if (this.mapper.updateById(history) != 1) {
            throw new InternalException("entity.update.failed", history);
        }
    }

    public static void updateBestEffort(ExecuteHistoryService service, ExecuteHistory history) {
        // Call the injected service so an update or transaction commit failure is caught here.
        try {
            service.update(history);
        } catch (RuntimeException e) {
            log.warn("Execute history update failed historyId={} taskId={} type={} status={} error={}",
                     history.getId(), history.getAsyncId(), history.getType(), history.getStatus(),
                     e.getClass().getSimpleName());
        }
    }

    private boolean isSubmissionPending(ExecuteHistory history) {
        if (!isAsyncQuery(history.getType()) || hasSubmittedTask(history) ||
            history.getStatus() != ExecuteStatus.ASYNC_TASK_RUNNING) {
            return false;
        }
        Date createTime = history.getCreateTime();
        if (createTime == null) {
            return false;
        }
        long timeoutMs = TimeUnit.SECONDS.toMillis(
                this.config.get(HubbleOptions.CLIENT_REQUEST_TIMEOUT));
        return System.currentTimeMillis() - createTime.getTime() < timeoutMs;
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public ExecuteHistory remove(HugeClient client, int id) {
        ExecuteHistory history = this.findHistory(client, id);
        if (history == null) {
            return null;
        }
        boolean submitted = hasSubmittedTask(history);
        if (!submitted && this.isSubmissionPending(history)) {
            // The submitter still needs this row to record the allocated remote ID.
            throw new ExternalException(HttpStatus.CONFLICT.value(), "execute-history.async-submission-pending");
        }
        if (submitted && !this.refreshTask(client, history)) {
            HugeClientUtil.deleteTask(client, history.getAsyncId());
        }
        QueryWrapper<ExecuteHistory> query = Wrappers.query();
        query.eq("id", id)
             .eq("graphspace", client.getGraphSpaceName())
             .eq("graph", client.getGraphName());
        this.mapper.lockDeleteScope(client.getGraphSpaceName(), client.getGraphName());
        if (this.mapper.delete(query) != 1) {
            throw new InternalException("entity.delete.failed", history);
        }
        return history;
    }

    @Scheduled(fixedDelay = 24 * 60 * 60 * 1000, scheduler = "maintenanceScheduler")
    public void removeExceedLimit() {
        TransactionTemplate batch = new TransactionTemplate(this.transactionManager);
        batch.setPropagationBehavior(TransactionDefinition.PROPAGATION_REQUIRES_NEW);
        batch.setIsolationLevel(TransactionDefinition.ISOLATION_READ_COMMITTED);
        int limit = this.config.get(HubbleOptions.EXECUTE_HISTORY_SHOW_LIMIT);
        for (ExecuteHistory scope : this.mapper.findScopes()) {
            boolean removedRows;
            do {
                // Release the graph guard after each batch so manual deletes can proceed.
                removedRows = batch.execute(status -> this.deleteExcessBatch(scope, limit));
            } while (removedRows);
        }
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void deleteByGraph(String graphSpace, String graph) {
        this.mapper.lockDeleteScope(graphSpace, graph);
        this.mapper.deleteByMap(ImmutableMap.of("graphspace", graphSpace,
                                                "graph", graph));
    }

    private boolean deleteExcessBatch(ExecuteHistory scope, int limit) {
        String graphspace = scope.getGraphspace();
        String graph = scope.getGraph();
        this.mapper.lockDeleteScope(graphspace, graph);
        return this.mapper.deleteScopeBatch(graphspace, graph, limit,
                                            ExecuteHistoryMapper.DELETE_BATCH_SIZE,
                                            ExecuteType.GREMLIN_ASYNC.getValue(),
                                            ExecuteType.CYPHER_ASYNC.getValue(),
                                            ExecuteStatus.ASYNC_TASK_RUNNING.getValue(),
                                            Task.TASK_ID_NULL) > 0;
    }
}
