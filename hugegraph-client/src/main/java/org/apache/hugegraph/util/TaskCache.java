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

package org.apache.hugegraph.util;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;

import org.apache.hugegraph.api.task.TaskAPI;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.rest.ClientException;
import org.apache.hugegraph.structure.Task;
import org.slf4j.Logger;

public class TaskCache {

    private static final Logger LOG = Log.logger(TaskCache.class);
    private static final Task FAKE_TASK = new Task();

    private final Map<TaskAPI, ConnectionTasks> taskTable;
    private ScheduledExecutorService service;

    private static final TaskCache INSTANCE = new TaskCache();

    private TaskCache() {
        this.taskTable = new ConcurrentHashMap<>();
        this.service = null;
    }

    public static TaskCache instance() {
        return INSTANCE;
    }

    public synchronized Task get(TaskAPI api, long task) {
        TrackedTask tracked = this.track(api, task);
        tracked.lookupRequested = true;
        this.start();
        return tracked.result;
    }

    public synchronized void remove(TaskAPI api, long task) {
        ConnectionTasks connection = this.taskTable.get(api);
        if (connection == null) {
            return;
        }
        TrackedTask tracked = connection.tasks.get(task);
        if (tracked != null) {
            tracked.lookupRequested = false;
            this.removeIfUnused(api, task, tracked);
        }
    }

    public synchronized Subscription subscribe(TaskAPI api, long task) {
        TrackedTask tracked = this.track(api, task);
        tracked.waiters++;
        Subscription subscription = new Subscription(this, api, task, tracked);
        this.start();
        return subscription;
    }

    private synchronized void unsubscribe(Subscription subscription) {
        if (subscription.closed) {
            return;
        }
        subscription.closed = true;
        TrackedTask tracked = subscription.tracked;
        tracked.waiters--;
        this.removeIfUnused(subscription.api, subscription.taskId, tracked);
    }

    private void removeIfUnused(TaskAPI api, long task, TrackedTask tracked) {
        if (tracked.lookupRequested || tracked.waiters > 0) {
            return;
        }
        ConnectionTasks connection = this.taskTable.get(api);
        connection.tasks.remove(task);
        if (connection.tasks.isEmpty()) {
            this.taskTable.remove(api);
        }
        if (this.taskTable.isEmpty()) {
            this.service.shutdown();
            this.service = null;
        }
    }

    private TrackedTask track(TaskAPI api, long task) {
        ConnectionTasks connection = this.taskTable.computeIfAbsent(api, key -> new ConnectionTasks());
        return connection.tasks.computeIfAbsent(task, key -> new TrackedTask());
    }

    private void start() {
        if (this.service == null) {
            ScheduledExecutorService worker = ExecutorUtil.newScheduledThreadPool("task-worker");
            this.service = worker;
            worker.scheduleWithFixedDelay(() -> this.asyncQueryTask(worker), 0L, 1L, TimeUnit.SECONDS);
        }
    }

    private void asyncQueryTask(ScheduledExecutorService worker) {
        for (Map.Entry<TaskAPI, ConnectionTasks> query : this.taskTable.entrySet()) {
            if (worker.isShutdown()) {
                return;
            }
            ConnectionTasks connection = query.getValue();
            Map<Long, TrackedTask> targets = new HashMap<>(connection.tasks);
            if (targets.isEmpty()) {
                continue;
            }
            try {
                for (Task task : query.getKey().list(new ArrayList<>(targets.keySet()))) {
                    TrackedTask tracked = targets.get(task.id());
                    if (tracked != null) {
                        // A late result only updates the entry captured for this request.
                        tracked.result = task;
                    }
                }
                targets.values().forEach(tracked -> tracked.pollFailure = null);
                connection.pollFailed = false;
            } catch (Exception e) {
                int status = e instanceof ServerException serverError ? serverError.status() : 0;
                PollFailure failure = new PollFailure(e.getClass().getName(), status);
                targets.values().forEach(tracked -> tracked.pollFailure = failure);
                if (!connection.pollFailed) {
                    LOG.warn("Failed to poll task status ({}).", failure.type());
                    connection.pollFailed = true;
                }
            }
        }
    }

    private static final class ConnectionTasks {

        private final Map<Long, TrackedTask> tasks = new ConcurrentHashMap<>();
        private boolean pollFailed;
    }

    private record PollFailure(String type, int status) {

        private boolean rejectsConnection() {
            // A missing task is an absent list entry. A 404 rejects the list itself.
            return this.status == 401 || this.status == 403 || this.status == 404;
        }
    }

    private static final class TrackedTask {

        private volatile Task result = FAKE_TASK;
        private volatile PollFailure pollFailure;
        private boolean lookupRequested;
        private int waiters;
    }

    public static final class Subscription implements AutoCloseable {

        private final TaskCache cache;
        private final TaskAPI api;
        private final long taskId;
        private final TrackedTask tracked;
        private final PollFailure initialFailure;
        private boolean closed;

        private Subscription(TaskCache cache, TaskAPI api, long taskId, TrackedTask tracked) {
            this.cache = cache;
            this.api = api;
            this.taskId = taskId;
            this.tracked = tracked;
            this.initialFailure = tracked.pollFailure;
        }

        public Task task() {
            return this.tracked.result;
        }

        public void checkPollRejection() {
            PollFailure failure = this.pollFailureSinceSubscription();
            if (failure != null && failure.rejectsConnection()) {
                throw new ClientException("Failed to query status for task '%s' (HTTP %s, %s)",
                                          this.taskId, failure.status(), failure.type());
            }
        }

        public String pollFailureType() {
            PollFailure failure = this.pollFailureSinceSubscription();
            return failure == null ? null : failure.type();
        }

        private PollFailure pollFailureSinceSubscription() {
            PollFailure failure = this.tracked.pollFailure;
            return failure == this.initialFailure ? null : failure;
        }

        @Override
        public void close() {
            this.cache.unsubscribe(this);
        }
    }
}
