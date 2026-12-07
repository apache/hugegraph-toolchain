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

import java.util.List;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.CancellationException;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import java.util.concurrent.atomic.AtomicInteger;

import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;

public class OperationsProbeBatchTest {

    @Test
    public void testRejectsResultCompletedAfterDeadline() throws Exception {
        CountDownLatch first = new CountDownLatch(1);
        CountDownLatch second = new CountDownLatch(1);
        CountDownLatch started = new CountDownLatch(2);
        ThreadPoolExecutor executor = executor(2);
        try (OperationsProbeBatch<Integer> batch = new OperationsProbeBatch<>(
                executor, deadline(1), List.of(0, 1), index -> {
                    started.countDown();
                    await(index == 0 ? first : second);
                    return index;
                })) {
            Assert.assertTrue(started.await(5, TimeUnit.SECONDS));
            Assert.assertThrows(TimeoutException.class, () -> batch.get(0));

            // Only the second worker can take this marker, after finishing its late result.
            second.countDown();
            executor.submit(() -> {}).get(5, TimeUnit.SECONDS);
            Assert.assertThrows(TimeoutException.class, () -> batch.get(1));
        } finally {
            first.countDown();
            second.countDown();
            executor.shutdownNow();
        }
    }

    @Test
    public void testKeepsTimelyResultWhenReadAfterTheDeadline() throws Exception {
        CountDownLatch release = new CountDownLatch(1);
        ThreadPoolExecutor executor = executor(1);
        try (OperationsProbeBatch<Integer> batch = new OperationsProbeBatch<>(
                executor, deadline(1), List.of(0, 1), index -> {
                    if (index == 1) {
                        await(release);
                    }
                    return index;
                })) {
            Assert.assertEquals(Integer.valueOf(0), batch.get(0));
            Assert.assertThrows(TimeoutException.class, () -> batch.get(1));
            Assert.assertEquals(Integer.valueOf(0), batch.get(0));
        } finally {
            release.countDown();
            executor.shutdownNow();
        }
    }

    @Test
    public void testClosingCancelsUnstartedResultsAndClearsQueue() throws Exception {
        CountDownLatch started = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        AtomicInteger unexpected = new AtomicInteger();
        ThreadPoolExecutor executor = executor(1);
        long deadline = deadline(5);
        try (OperationsProbeBatch<Integer> running = new OperationsProbeBatch<>(
                executor, deadline, List.of(0, 1), index -> {
                    if (index == 0) {
                        started.countDown();
                        await(release);
                    } else {
                        unexpected.incrementAndGet();
                    }
                    return index;
                })) {
            Assert.assertTrue(started.await(5, TimeUnit.SECONDS));
            try (OperationsProbeBatch<Integer> queued = new OperationsProbeBatch<>(
                    executor, deadline, List.of(2), index -> unexpected.incrementAndGet())) {
                Assert.assertEquals(1, executor.getQueue().size());
                try (OperationsProbeBatch<Integer> rejected = new OperationsProbeBatch<>(
                        executor, deadline, List.of(3), index -> unexpected.incrementAndGet())) {
                    Throwable failure = Assert.assertThrows(ExecutionException.class, () -> rejected.get(0));
                    Assert.assertTrue(failure.getCause() instanceof RejectedExecutionException);
                }

                queued.close();
                Assert.assertTrue(executor.getQueue().isEmpty());
                Assert.assertThrows(CancellationException.class, () -> queued.get(0));
            }

            running.close();
            Assert.assertThrows(CancellationException.class, () -> running.get(1));
            release.countDown();
            Assert.assertEquals(Integer.valueOf(4), executor.submit(() -> 4).get(5, TimeUnit.SECONDS));
            Assert.assertEquals(0, unexpected.get());
        } finally {
            release.countDown();
            executor.shutdownNow();
        }
    }

    private static ThreadPoolExecutor executor(int workers) {
        return new ThreadPoolExecutor(workers, workers, 0L, TimeUnit.MILLISECONDS,
                                      new ArrayBlockingQueue<>(1));
    }

    private static long deadline(int seconds) {
        return System.nanoTime() + TimeUnit.SECONDS.toNanos(seconds);
    }

    private static void await(CountDownLatch latch) {
        boolean finished = false;
        while (!finished) {
            try {
                latch.await();
                finished = true;
            } catch (InterruptedException e) {
                // Keep the socket surrogate occupied until the test releases it.
            }
        }
    }
}
