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

package org.apache.hugegraph.loader.test.unit;

import java.io.IOException;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.CancellationException;
import java.util.concurrent.FutureTask;
import java.util.concurrent.ThreadFactory;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;

import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.loader.builder.Record;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.EdgeMapping;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.metrics.LoadMetrics;
import org.apache.hugegraph.loader.progress.LoadProgress;
import org.apache.hugegraph.loader.source.file.FileSource;
import org.apache.hugegraph.loader.task.BatchInsertTask;
import org.apache.hugegraph.loader.task.TaskManager;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.testutil.Whitebox;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

/**
 * Batch insert retries against a local fake server
 */
public class BatchInsertRetryTest {

    private static final String VERSIONS =
            "{\"versions\":{\"version\":\"v1\",\"core\":\"1.8.0\"," +
            "\"gremlin\":\"3.8.1\",\"api\":\"0.72.0.0\"}}";

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    private HttpServer server;
    private LoadContext context;
    private final AtomicInteger edgeWrites = new AtomicInteger();
    private final AtomicInteger batchRequests = new AtomicInteger();
    private final List<Handler> batchHandlers = Collections.synchronizedList(new ArrayList<>());

    @Before
    public void setup() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", exchange -> {
            String path = exchange.getRequestURI().getPath();
            if (path.endsWith("/versions")) {
                reply(exchange, 200, VERSIONS);
            } else if (path.endsWith("/graph/edges/batch")) {
                this.edgeWrites.incrementAndGet();
                int index = this.batchRequests.getAndIncrement();
                Handler handler = index < this.batchHandlers.size() ?
                                  this.batchHandlers.get(index) :
                                  e -> reply(e, 201, "[\"e1\"]");
                handler.handle(exchange);
            } else if (path.endsWith("/graph/edges")) {
                this.edgeWrites.incrementAndGet();
                reply(exchange, 201, "{\"id\":\"e1\"}");
            } else {
                reply(exchange, 404, "{\"exception\":\"NotFoundException\"," +
                                     "\"message\":\"" + path + "\"}");
            }
        });
        this.server.start();
    }

    @After
    public void teardown() {
        if (this.context != null && !this.context.closed()) {
            this.context.client().close();
        }
        this.server.stop(0);
    }

    @Test
    public void testServerErrorIsRetriedUntilSuccess() throws Exception {
        this.batchHandlers.add(e -> reply(e, 500, serverError("java.lang.IllegalStateException",
                                                              "backend busy")));
        this.batchHandlers.add(e -> reply(e, 503, "<html>Service Unavailable</html>"));
        LoadContext context = this.context(3);
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);

        new BatchInsertTask(context, struct, mapping, batch()).execute();

        Assert.assertEquals(3, this.batchRequests.get());
        Assert.assertEquals(1L, context.summary().metrics(struct).insertSuccess(mapping));
    }

    @Test
    public void testServerErrorFailsAfterRetries() throws Exception {
        for (int i = 0; i < 3; i++) {
            this.batchHandlers.add(e -> reply(e, 500, serverError(
                                   "java.lang.IllegalStateException", "backend busy")));
        }
        LoadContext context = this.context(2);
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);

        Assert.assertThrows(ServerException.class, () -> {
            new BatchInsertTask(context, struct, mapping, batch()).execute();
        }, e -> {
            Assert.assertEquals(500, ((ServerException) e).status());
        });
        // The first request and two retries
        Assert.assertEquals(3, this.batchRequests.get());
        Assert.assertEquals(0L, context.summary().metrics(struct).insertSuccess(mapping));
    }

    @Test
    public void testIllegalArgumentIsNotRetried() throws Exception {
        this.batchHandlers.add(e -> reply(e, 400, serverError(
                               "class java.lang.IllegalArgumentException",
                               "Invalid edge label 'knows'")));
        LoadContext context = this.context(3);
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);

        Assert.assertThrows(ServerException.class, () -> {
            new BatchInsertTask(context, struct, mapping, batch()).execute();
        }, e -> {
            Assert.assertEquals("Invalid edge label 'knows'", e.getMessage());
        });
        Assert.assertEquals(1, this.batchRequests.get());
    }

    @Test
    public void testUnacceptableMessageIsNotRetried() throws Exception {
        this.batchHandlers.add(e -> reply(e, 500, serverError(
                               "java.lang.IllegalStateException",
                               "The server is being shutting down")));
        LoadContext context = this.context(3);
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);

        Assert.assertThrows(ServerException.class, () -> {
            new BatchInsertTask(context, struct, mapping, batch()).execute();
        });
        Assert.assertEquals(1, this.batchRequests.get());
    }

    @Test(timeout = 15000)
    public void testRetryInterruptionRetainsInterruptSignal() throws Exception {
        this.batchHandlers.add(e -> reply(e, 500, serverError("java.lang.IllegalStateException",
                                                              "backend busy")));
        LoadContext context = this.context(1);
        context.options().retryInterval = 60;
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);
        BatchInsertTask task = new BatchInsertTask(context, struct, mapping, batch());
        FutureTask<Boolean> attempt = new FutureTask<>(() -> {
            Assert.assertThrows(CancellationException.class, task::execute);
            return Thread.currentThread().isInterrupted();
        });
        Thread worker = new Thread(attempt, "batch-retry-test");
        worker.setDaemon(true);
        worker.start();
        try {
            awaitRetrySleep(worker);
            worker.interrupt();
            Assert.assertTrue(attempt.get(5, TimeUnit.SECONDS));
            Assert.assertEquals(1, this.edgeWrites.get());
            Assert.assertEquals(0L, context.summary().metrics(struct).insertSuccess(mapping));
        } finally {
            attempt.cancel(true);
            worker.join(1000L);
        }
    }

    @Test(timeout = 15000)
    public void testShutdownCancelsRetryWithoutSingleFallbackOrCheckpoint() throws Exception {
        Handler unavailable = e -> reply(e, 500, serverError("java.lang.IllegalStateException", "backend busy"));
        this.batchHandlers.addAll(Collections.nCopies(2, unavailable));
        LoadContext context = this.context(1);
        context.options().retryInterval = 60;
        context.options().shutdownTimeout = 1;
        context.options().batchFailureFallback = true;
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);
        TaskManager manager = new TaskManager(context);
        ThreadPoolExecutor batches = Whitebox.getInternalState(manager, "batchService");
        ThreadFactory factory = batches.getThreadFactory();
        AtomicReference<Thread> worker = new AtomicReference<>();
        batches.setThreadFactory(runnable -> {
            Thread thread = factory.newThread(runnable);
            worker.set(thread);
            return thread;
        });

        try {
            // Single fallback writes the same endpoint with one record per request.
            List<Record> records = List.of(edgeRecord("vadas"), edgeRecord("josh"));
            manager.submitBatch(struct, mapping, records);
            awaitRetrySleep(worker.get());

            manager.shutdown();

            Assert.assertTrue(batches.isTerminated());
            Assert.assertEquals(1, this.edgeWrites.get());
            Assert.assertEquals(0L, context.summary().metrics(struct).insertSuccess(mapping));
            Assert.assertEquals(0L, context.summary().metrics(struct).insertFailure(mapping));
            Assert.assertThrows(LoadException.class, context::close);
            Path checkpoint = Path.of(LoadProgress.format(context.options(), context.timestamp()));
            Assert.assertFalse(Files.exists(checkpoint));
        } finally {
            manager.shutdown();
        }
    }

    private static void awaitRetrySleep(Thread worker) throws InterruptedException {
        long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5);
        while (System.nanoTime() < deadline) {
            if (worker.getState() == Thread.State.TIMED_WAITING) {
                for (StackTraceElement frame : worker.getStackTrace()) {
                    if (frame.getClassName().equals(BatchInsertTask.class.getName()) &&
                        frame.getMethodName().equals("waitThenRetry")) {
                        return;
                    }
                }
            }
            Thread.sleep(5L);
        }
        throw new AssertionError("Batch worker did not enter retry sleep");
    }

    private LoadContext context(int retryTimes) throws Exception {
        LoadOptions options = new LoadOptions();
        options.retryTimes = retryTimes;
        // No sleep between retries
        options.retryInterval = 0;
        options.file = this.folder.newFile("mapping.json").getAbsolutePath();
        options.host = "127.0.0.1";
        options.port = this.server.getAddress().getPort();
        options.timeout = 1;
        this.context = new LoadContext(options);
        return this.context;
    }

    private static InputStruct edgeStruct(LoadContext context) {
        EdgeMapping mapping = new EdgeMapping(Arrays.asList("s"), false,
                                              Arrays.asList("t"), false);
        mapping.label("knows");
        InputStruct struct = new InputStruct(new ArrayList<>(), new ArrayList<>());
        struct.id("1");
        struct.input(new FileSource());
        struct.add(mapping);
        context.summary().inputMetricsMap().put(struct.id(), new LoadMetrics(struct));
        return struct;
    }

    private static List<Record> batch() {
        return Collections.singletonList(edgeRecord("vadas"));
    }

    private static Record edgeRecord(String target) {
        Edge edge = new Edge("knows");
        edge.sourceLabel("person");
        edge.targetLabel("person");
        edge.sourceId("1:marko");
        edge.targetId("1:" + target);
        return new Record("marko," + target, edge);
    }

    private static String serverError(String exception, String message) {
        return "{\"exception\":\"" + exception + "\",\"message\":\"" + message + "\"}";
    }

    private static void reply(HttpExchange exchange, int status, String body)
                              throws IOException {
        byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.sendResponseHeaders(status, bytes.length);
        try (OutputStream output = exchange.getResponseBody()) {
            output.write(bytes);
        }
    }

    @FunctionalInterface
    private interface Handler {

        void handle(HttpExchange exchange) throws IOException;
    }
}
