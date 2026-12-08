/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.unit;

import java.net.SocketTimeoutException;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;

import org.apache.hugegraph.api.task.TaskAPI;
import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.rest.ClientException;
import org.apache.hugegraph.rest.RestResult;
import org.apache.hugegraph.structure.Task;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.apache.hugegraph.util.TaskCache;
import org.junit.Test;
import org.mockito.Mockito;

public class TaskCacheTest {

    @Test
    public void testListingFailureDoesNotStopOtherOrFuturePolls() throws Exception {
        TaskCache cache = TaskCache.instance();
        TaskAPI failing = Mockito.mock(TaskAPI.class);
        TaskAPI healthy = Mockito.mock(TaskAPI.class);
        CountDownLatch firstRequest = new CountDownLatch(1);
        CountDownLatch bothSubscribed = new CountDownLatch(1);
        CountDownLatch retried = new CountDownLatch(1);
        CountDownLatch recovered = new CountDownLatch(1);
        CountDownLatch healthyPolled = new CountDownLatch(1);
        AtomicBoolean canRecover = new AtomicBoolean();
        AtomicInteger attempts = new AtomicInteger();
        Mockito.when(failing.list(List.of(1L))).thenAnswer(invocation -> {
            if (attempts.incrementAndGet() == 1) {
                firstRequest.countDown();
                Assert.assertTrue(bothSubscribed.await(5, TimeUnit.SECONDS));
            } else {
                retried.countDown();
            }
            if (!canRecover.get()) {
                throw new ClientException("fixture listing failure");
            }
            recovered.countDown();
            return List.of();
        });
        Mockito.when(healthy.list(List.of(2L))).thenAnswer(invocation -> {
            healthyPolled.countDown();
            return List.of();
        });

        try {
            cache.get(failing, 1);
            Assert.assertTrue(firstRequest.await(5, TimeUnit.SECONDS));
            cache.get(healthy, 2);
            bothSubscribed.countDown();

            org.junit.Assert.assertTrue("A failed listing stopped later polling",
                                        retried.await(3, TimeUnit.SECONDS));
            org.junit.Assert.assertTrue("The second API did not get polled",
                                        healthyPolled.await(3, TimeUnit.SECONDS));
            canRecover.set(true);
            org.junit.Assert.assertTrue("The failing API did not resume after recovery",
                                        recovered.await(3, TimeUnit.SECONDS));
        } finally {
            bothSubscribed.countDown();
            cache.remove(failing, 1);
            cache.remove(healthy, 2);
        }
    }

    @Test
    public void testTaskWaitRetriesAfterTransportTimeout() {
        RestClient client = Mockito.mock(RestClient.class);
        RestResult result = Mockito.mock(RestResult.class);
        TaskAPI api = new TaskAPI(client, "space", "graph");
        Task completed = task(9, "success");
        Mockito.when(result.readList("tasks", Task.class)).thenReturn(List.of(completed));
        Mockito.when(client.get(Mockito.anyString(), Mockito.eq(Map.of("ids", List.of(9L)))))
               .thenAnswer(invocation -> {
                   throw new SocketTimeoutException("fixture status request timeout");
               })
               .thenReturn(result);

        Assert.assertSame(completed, api.waitUntilTaskSuccess(9, 3));
    }

    @Test
    public void testTimingOutWaiterDoesNotUnsubscribeAnotherWaiter() throws Exception {
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        CountDownLatch firstRequest = new CountDownLatch(1);
        CountDownLatch timedOut = new CountDownLatch(1);
        Task completed = task(3, "success");
        AtomicInteger attempts = new AtomicInteger();
        Mockito.doAnswer(invocation -> {
            if (attempts.incrementAndGet() == 1) {
                firstRequest.countDown();
                Assert.assertTrue(timedOut.await(5, TimeUnit.SECONDS));
                return List.of(completed);
            }
            return List.of();
        }).when(api).list(List.of(3L));

        ExecutorService waiter = Executors.newSingleThreadExecutor();
        try {
            Future<Task> pendingTask = waiter.submit(() -> api.waitUntilTaskSuccess(3, 3));
            Assert.assertTrue(firstRequest.await(5, TimeUnit.SECONDS));
            Assert.assertThrows(ClientException.class, () -> api.waitUntilTaskSuccess(3, 0),
                                error -> Assert.assertContains("not completed in 0 seconds", error.getMessage()));
            timedOut.countDown();
            Assert.assertSame(completed, pendingTask.get(5, TimeUnit.SECONDS));
        } finally {
            timedOut.countDown();
            waiter.shutdownNow();
            Assert.assertTrue(waiter.awaitTermination(5, TimeUnit.SECONDS));
        }
    }

    @Test
    public void testLateAndUnexpectedResultsDoNotPopulateNewSubscriptions() throws Exception {
        TaskCache cache = TaskCache.instance();
        TaskAPI api = Mockito.mock(TaskAPI.class);
        CountDownLatch firstRequest = new CountDownLatch(1);
        CountDownLatch returnFirstReply = new CountDownLatch(1);
        CountDownLatch nextRequest = new CountDownLatch(1);
        List<Task> initialReply = List.of(task(4, "success"), task(5, "success"));
        Mockito.when(api.list(List.of(4L))).thenAnswer(invocation -> {
            firstRequest.countDown();
            Assert.assertTrue(returnFirstReply.await(5, TimeUnit.SECONDS));
            return initialReply;
        });
        Mockito.when(api.list(Mockito.argThat(ids -> ids.containsAll(List.of(4L, 5L)))))
               .thenAnswer(invocation -> {
                   nextRequest.countDown();
                   return List.of();
               });

        try (TaskCache.Subscription original = cache.subscribe(api, 4)) {
            Assert.assertTrue(firstRequest.await(5, TimeUnit.SECONDS));
            try (TaskCache.Subscription keepsPolling = cache.subscribe(api, 5)) {
                original.close();
                try (TaskCache.Subscription replacement = cache.subscribe(api, 4)) {
                    returnFirstReply.countDown();
                    Assert.assertTrue(nextRequest.await(5, TimeUnit.SECONDS));
                    Assert.assertFalse(replacement.task().completed());
                    Assert.assertFalse(keepsPolling.task().completed());
                }
            }
        } finally {
            returnFirstReply.countDown();
        }
    }

    @Test
    public void testCancelledTaskStillCompletesTheWaitWithAnError() {
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        Mockito.doReturn(List.of(task(6, "cancelled"))).when(api).list(List.of(6L));
        Assert.assertThrows(ClientException.class, () -> api.waitUntilTaskSuccess(6, 3),
                            error -> Assert.assertContains("Task '6' is cancelled", error.getMessage()));
    }

    @Test
    public void testTimeoutIdentifiesLatestFailedStatusQueryWithoutRawDetails() {
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        Mockito.doThrow(new ClientException("fixture-private-status-response")).when(api).list(List.of(7L));
        Assert.assertThrows(ClientException.class, () -> api.waitUntilTaskSuccess(7, 2), error -> {
            Assert.assertContains("not completed in 2 seconds", error.getMessage());
            Assert.assertContains("Last status query failed (" + ClientException.class.getName() + ")",
                                  error.getMessage());
            Assert.assertFalse(error.getMessage().contains("fixture-private-status-response"));
            Assert.assertNull(error.getCause());
        });
    }

    @Test
    public void testSuccessfulStatusQueryClearsTheEarlierFailure() {
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        Mockito.doThrow(new ClientException("fixture listing failure"))
               .doReturn(List.of(task(8, "running"))).when(api).list(List.of(8L));
        Assert.assertThrows(ClientException.class, () -> api.waitUntilTaskSuccess(8, 3), error -> {
            Assert.assertContains("not completed in 3 seconds", error.getMessage());
            Assert.assertFalse(error.getMessage().contains("Last status query failed"));
        });
        Mockito.verify(api, Mockito.atLeast(2)).list(List.of(8L));
    }

    @Test
    public void testSlowPollLeavesDelayBeforeRetry() throws Exception {
        TaskCache cache = TaskCache.instance();
        TaskAPI api = Mockito.mock(TaskAPI.class);
        AtomicInteger attempts = new AtomicInteger();
        AtomicLong completedAt = new AtomicLong();
        AtomicLong retriedAt = new AtomicLong();
        CountDownLatch retried = new CountDownLatch(1);
        Mockito.when(api.list(List.of(10L))).thenAnswer(invocation -> {
            if (attempts.incrementAndGet() == 1) {
                TimeUnit.MILLISECONDS.sleep(1250);
                completedAt.set(System.nanoTime());
                throw new SocketTimeoutException("fixture slow poll");
            }
            retriedAt.compareAndSet(0L, System.nanoTime());
            retried.countDown();
            return List.of();
        });

        try (TaskCache.Subscription ignored = cache.subscribe(api, 10)) {
            Assert.assertTrue(retried.await(5, TimeUnit.SECONDS));
            long delay = TimeUnit.NANOSECONDS.toMillis(retriedAt.get() - completedAt.get());
            org.junit.Assert.assertTrue("Delay after slow poll was " + delay + "ms", delay >= 900L);
        }
    }

    @Test
    public void testStatusQueryRejectionFailsWithoutRetryOrRawDetails() {
        for (int status : List.of(401, 403, 404)) {
            TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
            ServerException rejection = new ServerException("fixture-private-status-response");
            rejection.status(status);
            Mockito.doThrow(rejection).when(api).list(List.of(11L));

            Assert.assertThrows(ClientException.class, () -> api.waitUntilTaskSuccess(11, 3), error -> {
                Assert.assertContains("Failed to query status for task '11'", error.getMessage());
                Assert.assertContains("HTTP " + status, error.getMessage());
                Assert.assertFalse(error.getMessage().contains("fixture-private-status-response"));
                Assert.assertNull(error.getCause());
            });
            Mockito.verify(api).list(List.of(11L));
        }
    }

    @Test
    public void testRateLimitAndMissingTaskRowCanRecover() {
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        ServerException rateLimit = new ServerException("fixture rate limit");
        rateLimit.status(429);
        Task completed = task(12, "success");
        Mockito.doThrow(rateLimit).doReturn(List.of()).doReturn(List.of(completed))
               .when(api).list(List.of(12L));

        Assert.assertSame(completed, api.waitUntilTaskSuccess(12, 5));
    }

    @Test
    public void testInterruptedWaitPreservesInterruptStatus() {
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        Mockito.doReturn(List.of()).when(api).list(List.of(13L));
        Thread.currentThread().interrupt();
        try {
            Assert.assertThrows(ClientException.class, () -> api.waitUntilTaskSuccess(13, 1), error -> {
                Assert.assertContains("Interrupted while waiting for task '13'", error.getMessage());
                Assert.assertTrue(Thread.currentThread().isInterrupted());
            });
        } finally {
            Thread.interrupted();
        }
    }

    @Test
    public void testBatchBadRequestDoesNotRejectPeerWaiters() throws Exception {
        TaskCache cache = TaskCache.instance();
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        Task first = task(14, "success");
        Task peer = task(15, "success");
        CountDownLatch initialPoll = new CountDownLatch(1);
        CountDownLatch releaseInitial = new CountDownLatch(1);
        CountDownLatch retryStarted = new CountDownLatch(1);
        CountDownLatch releaseRetry = new CountDownLatch(1);
        ServerException badRequest = new ServerException("fixture batched request rejected");
        badRequest.status(400);
        Mockito.doAnswer(invocation -> {
            initialPoll.countDown();
            Assert.assertTrue(releaseInitial.await(5, TimeUnit.SECONDS));
            return List.of();
        }).when(api).list(List.of(14L));
        Mockito.doThrow(badRequest).doAnswer(invocation -> {
            retryStarted.countDown();
            Assert.assertTrue(releaseRetry.await(5, TimeUnit.SECONDS));
            return List.of(first, peer);
        }).when(api).list(Mockito.argThat(ids -> ids.size() == 2 &&
                                                ids.containsAll(List.of(14L, 15L))));

        try (TaskCache.Subscription firstWaiter = cache.subscribe(api, 14)) {
            Assert.assertTrue(initialPoll.await(5, TimeUnit.SECONDS));
            try (TaskCache.Subscription peerWaiter = cache.subscribe(api, 15)) {
                releaseInitial.countDown();
                Assert.assertTrue(retryStarted.await(5, TimeUnit.SECONDS));
                Assert.assertEquals(ServerException.class.getName(), firstWaiter.pollFailureType());
                Assert.assertEquals(ServerException.class.getName(), peerWaiter.pollFailureType());
                firstWaiter.checkPollRejection();
                peerWaiter.checkPollRejection();
                releaseRetry.countDown();
                Assert.assertSame(first, api.waitUntilTaskSuccess(14, 3));
                Assert.assertSame(peer, api.waitUntilTaskSuccess(15, 3));
            }
        } finally {
            releaseInitial.countDown();
            releaseRetry.countDown();
        }
    }

    @Test
    public void testFreshWaiterIgnoresOnlyRejectionFromBeforeSubscription() throws Exception {
        TaskCache cache = TaskCache.instance();
        TaskAPI api = Mockito.spy(new TaskAPI(Mockito.mock(RestClient.class), "space", "graph"));
        Task completed = task(16, "success");
        ServerException rejection = new ServerException("fixture rejected request");
        rejection.status(401);
        CountDownLatch secondPoll = new CountDownLatch(1);
        CountDownLatch releaseSecond = new CountDownLatch(1);
        CountDownLatch thirdPoll = new CountDownLatch(1);
        CountDownLatch releaseThird = new CountDownLatch(1);
        Mockito.doThrow(rejection).doAnswer(invocation -> {
            secondPoll.countDown();
            Assert.assertTrue(releaseSecond.await(5, TimeUnit.SECONDS));
            throw rejection;
        }).doAnswer(invocation -> {
            thirdPoll.countDown();
            Assert.assertTrue(releaseThird.await(5, TimeUnit.SECONDS));
            return List.of(completed);
        }).when(api).list(List.of(16L));

        try (TaskCache.Subscription older = cache.subscribe(api, 16)) {
            Assert.assertTrue(secondPoll.await(5, TimeUnit.SECONDS));
            Assert.assertThrows(ClientException.class, older::checkPollRejection);
            try (TaskCache.Subscription fresh = cache.subscribe(api, 16)) {
                fresh.checkPollRejection();
                Assert.assertNull(fresh.pollFailureType());
                releaseSecond.countDown();
                Assert.assertTrue(thirdPoll.await(5, TimeUnit.SECONDS));
                Assert.assertThrows(ClientException.class, fresh::checkPollRejection,
                                    error -> Assert.assertContains("HTTP 401", error.getMessage()));
                releaseThird.countDown();
                Assert.assertSame(completed, api.waitUntilTaskSuccess(16, 3));
                fresh.checkPollRejection();
            }
        } finally {
            releaseSecond.countDown();
            releaseThird.countDown();
        }
    }

    private static Task task(long id, String status) {
        return JsonUtil.fromJson("{\"id\":" + id + ",\"task_status\":\"" + status + "\"}", Task.class);
    }
}
