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

import java.io.File;
import java.io.IOException;
import java.io.OutputStream;
import java.io.StringWriter;
import java.net.InetSocketAddress;
import java.net.ProtocolException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CancellationException;
import java.util.concurrent.CountDownLatch;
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
import org.apache.hugegraph.loader.mapping.VertexMapping;
import org.apache.hugegraph.loader.metrics.LoadMetrics;
import org.apache.hugegraph.loader.progress.LoadProgress;
import org.apache.hugegraph.loader.source.file.FileSource;
import org.apache.hugegraph.loader.task.BatchInsertTask;
import org.apache.hugegraph.loader.task.InsertTask;
import org.apache.hugegraph.loader.task.TaskManager;
import org.apache.hugegraph.loader.util.HugeClientHolder;
import org.apache.hugegraph.loader.util.LoadUtil;
import org.apache.hugegraph.structure.graph.BatchEdgeRequest;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.UpdateStrategy;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.testutil.Whitebox;
import org.apache.log4j.Logger;
import org.apache.log4j.PatternLayout;
import org.apache.log4j.WriterAppender;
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
            "\"gremlin\":\"3.8.1\",\"api\":\"%s\"}}";

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    private final StringWriter diagnostics = new StringWriter();
    private final WriterAppender appender = new WriterAppender(new PatternLayout("%m%n"), this.diagnostics);
    private HttpServer server;
    private volatile String apiVersion = "0.72.0.0";
    private final AtomicInteger puts = new AtomicInteger();
    private LoadContext context;
    private final AtomicInteger edgeWrites = new AtomicInteger();
    private final AtomicInteger batchRequests = new AtomicInteger();
    private final List<Handler> batchHandlers = Collections.synchronizedList(new ArrayList<>());

    @Before
    public void setup() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", exchange -> {
            if ("PUT".equals(exchange.getRequestMethod())) {
                this.puts.incrementAndGet();
            }
            String path = exchange.getRequestURI().getPath();
            if (path.endsWith("/versions")) {
                reply(exchange, 200, String.format(VERSIONS, this.apiVersion));
            } else if (path.endsWith("/graph/edges/batch") || path.endsWith("/graph/vertices/batch")) {
                if (path.endsWith("/graph/edges/batch")) {
                    this.edgeWrites.incrementAndGet();
                }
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
        Logger.getLogger(InsertTask.class).addAppender(this.appender);
    }

    @After
    public void teardown() {
        Logger.getLogger(InsertTask.class).removeAppender(this.appender);
        this.appender.close();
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

    @Test(timeout = 10000)
    public void testSumTimeoutSkipsSingleFallbackWithZeroRetries() throws Exception {
        this.batchHandlers.add(e -> e.getRequestBody().readAllBytes());
        this.assertUnknownSumStopsLoading(0, 1);
    }

    @Test
    public void testSumServerFailureSkipsRetriesAndFallback() throws Exception {
        this.batchHandlers.add(e -> reply(e, 503, serverError("ServiceUnavailable", "backend busy")));
        this.assertUnknownSumStopsLoading(3, 1);
    }

    @Test
    public void testSumBackendTimeoutReportedAsBadRequestStopsLoading() throws Exception {
        this.batchHandlers.add(e -> reply(e, 400, serverError(
                               "class org.apache.hugegraph.exception.BackendException",
                               "Failed to wait store command")));
        this.assertUnknownSumStopsLoading(3, 1);
    }

    @Test
    public void testSumFailureDuringSingleFallbackStopsLoading() throws Exception {
        this.batchHandlers.add(e -> reply(e, 400, serverError("class java.lang.IllegalArgumentException",
                                                              "invalid edge")));
        this.batchHandlers.add(e -> reply(e, 408, serverError("Timeout", "unknown outcome")));
        this.assertUnknownSumStopsLoading(3, 2);
        Assert.assertContains("EDGE batch #1, size 1, row #1", this.diagnostics.toString());
    }

    @Test
    public void testSumApiVersionFailureBeforePut() throws Exception {
        this.apiVersion = "0.44.0.0";
        LoadContext context = this.context(3);
        InputStruct struct = vertexStruct(context, "source");
        VertexMapping mapping = struct.vertices().get(0);
        TaskManager manager = new TaskManager(context);
        try {
            manager.submitBatch(struct, mapping, List.of(vertex("first", 1), vertex("second", 2)));
            Assert.assertThrows(LoadException.class, manager::waitFinished, e -> {
                Assert.assertContains("API version must be >= 0.45 to support batch property update", e.getMessage());
                Assert.assertContains("0.44", e.getMessage());
                Assert.assertFalse(e.getMessage().contains("unknown"));
            });
            Assert.assertEquals(0, this.puts.get());
            Assert.assertTrue(this.diagnostics.toString().isEmpty());
            Assert.assertEquals(0L, context.summary().metrics(struct).insertFailure(mapping));
        } finally {
            manager.shutdown();
        }
        assertNoReplayArtifacts(context, struct);
    }

    @Test
    public void testRejectedSumVertexBatchWritesOnlyRejectedRow() throws Exception {
        Handler reject = e -> reply(e, 400, serverError("class java.lang.IllegalArgumentException",
                                                       "invalid score"));
        this.batchHandlers.add(reject);
        this.batchHandlers.add(e -> reply(e, 200, "{\"vertices\":[{\"label\":\"person\"}]}"));
        this.batchHandlers.add(reject);
        LoadContext context = this.context(3);
        InputStruct struct = vertexStruct(context, "source");
        VertexMapping mapping = struct.vertices().get(0);
        TaskManager manager = new TaskManager(context);
        try {
            manager.submitBatch(struct, mapping, List.of(vertex("good-row", 1), vertex("bad-row", -1)));
            manager.waitFinished();
        } finally {
            manager.shutdown();
            context.close();
        }
        Assert.assertEquals(3, this.puts.get());
        Assert.assertTrue(this.diagnostics.toString().isEmpty());
        Assert.assertEquals(1L, context.summary().metrics(struct).insertSuccess(mapping));
        Assert.assertEquals(1L, context.summary().metrics(struct).insertFailure(mapping));
        List<String> saved = Files.readAllLines(failureFile(context, struct).toPath());
        Assert.assertEquals(2, saved.size());
        Assert.assertContains("invalid score", saved.get(0));
        Assert.assertEquals("bad-row", saved.get(1));
    }

    @Test
    public void testUnknownSumIdentifiesFallbackRowWithoutData() throws Exception {
        Handler success = e -> reply(e, 200, "{\"vertices\":[{\"label\":\"person\"}]}");
        this.batchHandlers.add(success);
        this.batchHandlers.add(e -> reply(e, 400, serverError("class java.lang.IllegalArgumentException",
                                                              "invalid score")));
        this.batchHandlers.add(success);
        this.batchHandlers.add(e -> reply(e, 503, serverError("ServiceUnavailable", "private-response")));
        LoadContext context = this.context(3);
        vertexStruct(context, "first");
        InputStruct struct = vertexStruct(context, "private-input");
        VertexMapping mapping = struct.vertices().get(0);
        TaskManager manager = new TaskManager(context);
        try {
            manager.submitBatch(struct, mapping, List.of(vertex("first", 1)));
            manager.waitFinished();
            manager.submitBatch(struct, mapping, List.of(vertex("second", 2), vertex("private-row", 3)));
            Assert.assertThrows(LoadException.class, manager::waitFinished, e -> {
                Assert.assertContains("input #2", e.getMessage());
                Assert.assertContains("VERTEX batch #2, size 2, row #2", e.getMessage());
                Assert.assertFalse(e.getMessage().contains("private"));
            });
            Assert.assertEquals(4, this.puts.get());
            Assert.assertEquals(2L, context.summary().metrics(struct).insertSuccess(mapping));
            Assert.assertContains("input #2, VERTEX batch #2, size 2, row #2", this.diagnostics.toString());
            Assert.assertFalse(this.diagnostics.toString().contains("private"));
        } finally {
            manager.shutdown();
        }
        assertNoReplayArtifacts(context, struct);
    }

    @Test(timeout = 15000)
    public void testConcurrentUnknownSumBatchesAreBothReported() throws Exception {
        CountDownLatch inFlight = new CountDownLatch(2);
        List<HttpExchange> requests = Collections.synchronizedList(new ArrayList<>());
        Handler hold = e -> {
            e.getRequestBody().readAllBytes();
            requests.add(e);
            inFlight.countDown();
        };
        this.batchHandlers.add(hold);
        this.batchHandlers.add(hold);
        LoadContext context = this.context(3, 10);
        context.options().batchInsertThreads = 2;
        InputStruct struct = vertexStruct(context, "private-input");
        VertexMapping mapping = struct.vertices().get(0);
        TaskManager manager = new TaskManager(context);
        try {
            manager.submitBatch(struct, mapping, List.of(vertex("private-first", 1)));
            manager.submitBatch(struct, mapping, List.of(vertex("private-second", 2), vertex("private-third", 3)));
            Assert.assertTrue(inFlight.await(5, TimeUnit.SECONDS));
            reply(requests.get(0), 503, serverError("ServiceUnavailable", "private-response"));
            long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5);
            while (!context.stopped() && System.nanoTime() < deadline) {
                Thread.sleep(5);
            }
            Assert.assertTrue(context.stopped());
            Throwable first;
            // failLoading() sets the stop flag before storing the failure under this monitor.
            synchronized (context) {
                first = Assert.assertThrows(LoadException.class, context::throwIfFailed);
            }
            reply(requests.get(1), 500, serverError("ServerError", "private-response"));
            Assert.assertSame(first, Assert.assertThrows(LoadException.class, manager::waitFinished));
            Assert.assertEquals(2, this.puts.get());
            List<String> expected = List.of(
                    "SUM update outcome is unknown (input #1, VERTEX batch #1, size 1, mapping #1).",
                    "SUM update outcome is unknown (input #1, VERTEX batch #2, size 2, mapping #1).");
            Assert.assertEquals(expected, this.diagnostics.toString().lines().sorted().toList());
        } finally {
            manager.shutdown();
        }
        assertNoReplayArtifacts(context, struct);
    }

    @Test
    public void testZeroRetriesTracksSumPutAndBlocksOrdinaryReplay() throws Exception {
        this.batchHandlers.add(e -> reply(e, 200, "{\"edges\":[{\"label\":\"knows\"}]}"));
        this.batchHandlers.add(e -> {
            e.getResponseHeaders().set("Retry-After", "0");
            reply(e, 503, serverError("ServiceUnavailable", "backend busy"));
        });
        LoadContext context = this.context(0);
        Edge edge = (Edge) weightedBatch().get(0).element();
        BatchEdgeRequest request = BatchEdgeRequest.createBuilder()
                                                   .edges(List.of(edge))
                                                   .updatingStrategy("weight", UpdateStrategy.SUM)
                                                   .build();
        HugeClientHolder.SumRequest sum = new HugeClientHolder.SumRequest();
        sum.send(() -> context.client().graph().updateEdges(request));
        Assert.assertTrue(sum.putStarted());
        Assert.assertEquals(1, this.puts.get());

        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);
        mapping.updateStrategies(Map.of("weight", UpdateStrategy.OVERRIDE));
        Assert.assertThrows(ProtocolException.class, () -> {
            new BatchInsertTask(context, struct, mapping, weightedBatch()).execute();
        });
        Assert.assertEquals(2, this.puts.get());
        Assert.assertEquals(0L, context.summary().metrics(struct).insertSuccess(mapping));
    }

    @Test
    public void testOnlySumDisablesHttpRetriesOnTheSameThread() throws Exception {
        Handler retryImmediately = e -> {
            e.getResponseHeaders().set("Retry-After", "0");
            reply(e, 503, serverError("ServiceUnavailable", "backend busy"));
        };
        this.batchHandlers.add(retryImmediately);
        this.batchHandlers.add(retryImmediately);
        this.batchHandlers.add(e -> reply(e, 200, "{\"edges\":[{\"label\":\"knows\"}]}"));
        LoadContext context = this.context(1);
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);
        mapping.updateStrategies(Map.of("weight", UpdateStrategy.SUM));

        Assert.assertThrows(LoadException.class, () -> {
            new BatchInsertTask(context, struct, mapping, weightedBatch()).execute();
        });
        Assert.assertEquals(1, this.batchRequests.get());

        mapping.updateStrategies(Map.of("weight", UpdateStrategy.OVERRIDE));
        new BatchInsertTask(context, struct, mapping, weightedBatch()).execute();

        Assert.assertEquals(3, this.batchRequests.get());
        Assert.assertEquals(1L, context.summary().metrics(struct).insertSuccess(mapping));
    }

    private void assertUnknownSumStopsLoading(int retryTimes, int expectedRequests) throws Exception {
        LoadContext context = this.context(retryTimes);
        InputStruct struct = edgeStruct(context);
        EdgeMapping mapping = struct.edges().get(0);
        mapping.updateStrategies(Map.of("weight", UpdateStrategy.SUM));
        TaskManager manager = new TaskManager(context);
        try {
            manager.submitBatch(struct, mapping, weightedBatch());
            Assert.assertThrows(LoadException.class, manager::waitFinished, e -> {
                Assert.assertContains("SUM", e.getMessage());
                Assert.assertContains("input #1", e.getMessage());
                Assert.assertContains("EDGE batch #1, size 1", e.getMessage());
            });
            Assert.assertEquals(expectedRequests, this.batchRequests.get());
            Assert.assertTrue(context.stopped());
            Assert.assertFalse(context.noError());
            Assert.assertEquals(0L, context.summary().metrics(struct).insertSuccess(mapping));
            Assert.assertEquals(0L, context.summary().metrics(struct).insertFailure(mapping));
        } finally {
            manager.shutdown();
        }
        assertNoReplayArtifacts(context, struct);
    }

    private static void assertNoReplayArtifacts(LoadContext context, InputStruct struct) {
        Assert.assertThrows(LoadException.class, context::close);
        Assert.assertFalse(new File(LoadProgress.format(context.options(), context.timestamp())).exists());
        Assert.assertFalse(failureFile(context, struct).exists());
    }

    private static File failureFile(LoadContext context, InputStruct struct) {
        return new File(LoadUtil.getStructDirPrefix(context.options()),
                        "failure-data/" + struct.id() + ".error");
    }

    private static InputStruct vertexStruct(LoadContext context, String id) {
        VertexMapping mapping = new VertexMapping(null, false);
        mapping.label("person");
        mapping.updateStrategies(Map.of("score", UpdateStrategy.SUM));
        InputStruct struct = new InputStruct(new ArrayList<>(), new ArrayList<>());
        struct.id(id);
        FileSource input = new FileSource();
        input.path("private-path.csv");
        struct.input(input);
        struct.add(mapping);
        context.summary().inputMetricsMap().put(struct.id(), new LoadMetrics(struct));
        return struct;
    }

    private static Record vertex(String line, int score) {
        Vertex vertex = new Vertex("person");
        vertex.property("score", score);
        return new Record(line, vertex);
    }

    private static List<Record> weightedBatch() {
        List<Record> records = batch();
        ((Edge) records.get(0).element()).property("weight", 2);
        return records;
    }

    private LoadContext context(int retryTimes) throws Exception {
        return this.context(retryTimes, 1);
    }

    private LoadContext context(int retryTimes, int timeout) throws Exception {
        LoadOptions options = new LoadOptions();
        options.retryTimes = retryTimes;
        options.retryInterval = 0;
        options.file = this.folder.newFile("mapping.json").getAbsolutePath();
        options.host = "127.0.0.1";
        options.port = this.server.getAddress().getPort();
        options.timeout = timeout;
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
