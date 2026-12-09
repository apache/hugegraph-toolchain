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

package org.apache.hugegraph.service.op;

import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.Future;
import java.util.concurrent.FutureTask;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.function.Function;

final class OperationsProbeBatch<T> implements AutoCloseable {

    private final ThreadPoolExecutor executor;
    private final long deadline;
    private final List<FutureTask<T>> results;
    private final List<Future<?>> workers = new ArrayList<>();
    private final AtomicInteger next = new AtomicInteger();
    private final RejectedExecutionException rejected;
    private volatile boolean closed;

    <I> OperationsProbeBatch(ThreadPoolExecutor executor, long deadline, List<I> input, Function<I, T> probe) {
        this.executor = executor;
        this.deadline = deadline;
        this.results = new ArrayList<>(input.size());
        for (I node : input) {
            this.results.add(new FutureTask<>(() -> this.probe(node, probe)));
        }

        // Only workers join the shared queue. A large topology stays in its request's batch.
        RejectedExecutionException rejection = null;
        int workerCount = Math.min(input.size(), executor.getMaximumPoolSize());
        for (int i = 0; i < workerCount; i++) {
            try {
                this.workers.add(executor.submit(this::run));
            } catch (RejectedExecutionException e) {
                // Workers already accepted can keep draining this batch.
                rejection = e;
                break;
            }
        }
        this.rejected = this.workers.isEmpty() ? rejection : null;
    }

    T get(int index) throws InterruptedException, ExecutionException, TimeoutException {
        if (this.rejected != null) {
            throw new ExecutionException(this.rejected);
        }
        long remaining = Math.max(0L, this.deadline - System.nanoTime());
        try {
            return this.results.get(index).get(remaining, TimeUnit.NANOSECONDS);
        } catch (ExecutionException e) {
            if (e.getCause() instanceof TimeoutException) {
                throw (TimeoutException) e.getCause();
            }
            throw e;
        }
    }

    private <I> T probe(I node, Function<I, T> collect) throws TimeoutException {
        // The worker can be descheduled after taking an index and before the probe begins.
        this.requireActive();
        T result;
        try {
            result = collect.apply(node);
        } catch (RuntimeException | Error e) {
            this.requireActive();
            throw e;
        }
        // A socket can return after the deadline even if the worker was interrupted.
        this.requireActive();
        return result;
    }

    private boolean active() {
        return !this.closed && !Thread.currentThread().isInterrupted() &&
               this.deadline - System.nanoTime() > 0L;
    }

    private void requireActive() throws TimeoutException {
        if (!this.active()) {
            throw new TimeoutException();
        }
    }

    private void run() {
        while (this.active()) {
            int index = this.next.getAndIncrement();
            if (index >= this.results.size()) {
                return;
            }
            this.results.get(index).run();
        }
    }

    @Override
    public void close() {
        this.closed = true;
        this.workers.forEach(worker -> cancelQueued(this.executor, worker));
        this.results.forEach(result -> result.cancel(false));
    }

    static void cancelQueued(ThreadPoolExecutor executor, Future<?> future) {
        future.cancel(true);
        if (future instanceof Runnable) {
            executor.remove((Runnable) future);
        }
    }
}
