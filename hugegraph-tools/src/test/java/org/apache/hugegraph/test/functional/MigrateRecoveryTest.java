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

package org.apache.hugegraph.test.functional;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.io.PrintStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.stream.Collectors;
import java.util.stream.IntStream;
import java.util.zip.GZIPInputStream;

import org.apache.hugegraph.cmd.HugeGraphCommand;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.structure.LoadingModeOwner;
import org.apache.hugegraph.structure.constant.GraphMode;
import org.junit.After;
import org.junit.Assert;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class MigrateRecoveryTest {

    private static final ObjectMapper JSON = new ObjectMapper();
    private static final String ORIGINAL_MODE = "MERGING";
    private static final String MIGRATION_MODE = "RESTORING";
    private static final String BEFORE_WRITE_FAILURE = "target schema unavailable";
    private static final String WRITE_FAILURE = "target rejected second batch";
    private static final String ENTRY_FAILURE = "migration mode response failed after applying";
    private static final String LOST_RESPONSE = "target write response failed after commit";
    private static final String LOADING_CONFLICT =
            "Loading owners are active; release them before setting graph mode";
    private static final String FIXTURE_INSTANCE = "adfbe214-f9c6-4a8c-97c8-ab5ac61d2c17";
    private static final String RESET_FAILURE = "target mode reset unavailable";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private final List<String> modeRequests = new CopyOnWriteArrayList<>();
    private final AtomicInteger writeRequests = new AtomicInteger();
    private final AtomicInteger committedVertices = new AtomicInteger();

    private HttpServer server;
    private File backup;
    private File logs;
    private volatile String mode = ORIGINAL_MODE;
    private volatile String vertices;
    private String failureOutput;
    private volatile boolean failModeEntryAfterApplying;
    private volatile boolean rejectModeEntryAndReleaseLoader;
    private volatile boolean releaseLoaderAfterModeRead;
    private volatile int schemaFailureStatus;
    private volatile boolean failAfterFirstBatch;
    private volatile boolean failFirstWriteResponse;
    private volatile boolean failReset;
    private volatile boolean backupExistedAtReset;

    @Before
    public void setup() throws IOException {
        this.backup = new File(this.temporary.getRoot(), "backup");
        this.logs = this.temporary.newFolder("logs");
        this.vertices = sourceVertices(1);
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", this::handle);
        this.server.start();
    }

    @After
    public void teardown() {
        this.server.stop(0);
    }

    @Test
    public void testFailureBeforeFirstWriteRestoresOriginalMode() {
        this.schemaFailureStatus = 409;
        RuntimeException error = this.migrationFailure();
        Assert.assertEquals(BEFORE_WRITE_FAILURE, rootCause(error).getMessage());
        Assert.assertEquals(List.of(MIGRATION_MODE, ORIGINAL_MODE), this.modeRequests);
        Assert.assertEquals(ORIGINAL_MODE, this.mode);
        Assert.assertEquals(0, this.writeRequests.get());
        Assert.assertTrue(this.failureOutput.contains("Restored target graph 'target'"));
        this.assertBackupRetained();
    }

    @Test
    public void testInterruptedRestoreBeforeWriteRestoresModeAndPreservesInterrupt() {
        this.schemaFailureStatus = 409;
        boolean interrupted;
        try {
            this.migrationFailure(true);
        } finally {
            interrupted = Thread.interrupted();
        }

        Assert.assertTrue(interrupted);
        Assert.assertEquals(List.of(MIGRATION_MODE, ORIGINAL_MODE), this.modeRequests);
        Assert.assertEquals(ORIGINAL_MODE, this.mode);
        Assert.assertEquals(0, this.writeRequests.get());
        this.assertBackupRetained();
    }

    @Test
    public void testModeRequestFailureAfterApplyingStillRestoresOriginalMode() {
        this.failModeEntryAfterApplying = true;
        RuntimeException error = this.migrationFailure();
        Assert.assertEquals(ENTRY_FAILURE, rootCause(error).getMessage());
        Assert.assertEquals(List.of(MIGRATION_MODE, ORIGINAL_MODE), this.modeRequests);
        Assert.assertEquals(ORIGINAL_MODE, this.mode);
        Assert.assertEquals(0, this.writeRequests.get());
        this.assertBackupRetained();
    }

    @Test
    public void testObservedLoadingModeStopsMigrationEvenIfLoaderReleases() {
        this.mode = "LOADING";
        this.releaseLoaderAfterModeRead = true;

        RuntimeException error = this.migrationFailure();

        Assert.assertTrue(error.getMessage(), error.getMessage().contains("Wait for the Loader to finish"));
        Assert.assertTrue(this.modeRequests.toString(), this.modeRequests.isEmpty());
        Assert.assertEquals(0, this.writeRequests.get());
        this.assertBackupRetained();
        this.assertLoaderCanAcquire();
    }

    @Test
    public void testLoaderConflictAfterIdleModeReadDoesNotChangeMode() {
        this.mode = "NONE";
        this.rejectModeEntryAndReleaseLoader = true;

        RuntimeException error = this.migrationFailure();

        Assert.assertTrue(error instanceof ServerException);
        Assert.assertEquals(409, ((ServerException) error).status());
        Assert.assertEquals(LOADING_CONFLICT, error.getMessage());
        Assert.assertTrue(this.failureOutput.contains("rejected migration mode"));
        Assert.assertEquals(List.of(MIGRATION_MODE), this.modeRequests);
        Assert.assertEquals(0, this.writeRequests.get());
        this.assertBackupRetained();
        this.assertLoaderCanAcquire();
    }

    @Test
    public void testPartialRestoreRetainsMaintenanceModeAndBackup() {
        this.failAfterFirstBatch = true;
        this.vertices = sourceVertices(501);
        RuntimeException error = this.migrationFailure();
        Assert.assertEquals(WRITE_FAILURE, rootCause(error).getMessage());
        Assert.assertEquals(List.of(MIGRATION_MODE), this.modeRequests);
        Assert.assertEquals(MIGRATION_MODE, this.mode);
        Assert.assertEquals(500, this.committedVertices.get());
        Assert.assertTrue(this.writeRequests.get() > 1);
        this.assertRecoveryOutput("may contain partial data");
        this.assertBackupRetained();
    }

    @Test
    public void testFirstWriteCouldHaveCommittedDespiteFailure() {
        this.failFirstWriteResponse = true;
        RuntimeException error = this.migrationFailure();
        Assert.assertEquals(LOST_RESPONSE, rootCause(error).getMessage());
        Assert.assertEquals(List.of(MIGRATION_MODE), this.modeRequests);
        Assert.assertEquals(MIGRATION_MODE, this.mode);
        Assert.assertEquals(1, this.committedVertices.get());
        this.assertRecoveryOutput("may contain partial data");
        this.assertBackupRetained();
    }

    @Test
    public void testResetFailureDoesNotReplaceOriginalRestoreFailure() {
        this.schemaFailureStatus = 500;
        this.failReset = true;
        RuntimeException error = this.migrationFailure();
        Assert.assertEquals(BEFORE_WRITE_FAILURE, rootCause(error).getMessage());
        Assert.assertEquals(1, error.getSuppressed().length);
        Assert.assertEquals(RESET_FAILURE, rootCause(error.getSuppressed()[0]).getMessage());
        this.assertRecoveryOutput(RESET_FAILURE);
        Assert.assertEquals(List.of(MIGRATION_MODE, ORIGINAL_MODE), this.modeRequests);
        Assert.assertEquals(MIGRATION_MODE, this.mode);
        Assert.assertEquals(0, this.writeRequests.get());
        this.assertBackupRetained();
    }

    @Test
    public void testSuccessfulDataCopyWithFailedResetKeepsBackup() {
        this.failReset = true;
        RuntimeException error = this.migrationFailure();
        Assert.assertEquals(RESET_FAILURE, rootCause(error).getMessage());
        this.assertRecoveryOutput(RESET_FAILURE);
        Assert.assertEquals(List.of(MIGRATION_MODE, ORIGINAL_MODE), this.modeRequests);
        Assert.assertEquals(MIGRATION_MODE, this.mode);
        Assert.assertEquals(1, this.committedVertices.get());
        this.assertBackupRetained();
    }

    @Test
    public void testMigrationRejectsExistingBackupFiles() throws IOException {
        Files.createDirectory(this.backup.toPath());
        File existing = new File(this.backup, "previous-backup.txt");
        Files.writeString(existing.toPath(), "retained data");

        RuntimeException error = this.migrationFailure();

        Assert.assertTrue(error.getMessage(), error.getMessage().contains("must be empty"));
        Assert.assertEquals("retained data", Files.readString(existing.toPath()));
        Assert.assertTrue(this.modeRequests.isEmpty());
        Assert.assertEquals(0, this.writeRequests.get());
    }

    @Test
    public void testMigrationRejectsExistingBackupSubdirectories() throws IOException {
        Files.createDirectory(this.backup.toPath());
        File existing = new File(this.backup, "previous-backup");
        Files.createDirectory(existing.toPath());

        RuntimeException error = this.migrationFailure();

        Assert.assertTrue(error.getMessage(), error.getMessage().contains("must be empty"));
        Assert.assertTrue(existing.isDirectory());
        Assert.assertTrue(this.modeRequests.isEmpty());
        Assert.assertEquals(0, this.writeRequests.get());
    }

    @Test
    public void testConcurrentMigrationCannotReuseClaimedDirectory() throws Exception {
        this.assertContenderRejected(() -> this.migrate(false), () -> this.migrate(false));
        this.assertOnlyMigrationCompleted();
    }

    @Test
    public void testBackupCannotUseActiveMigrationDirectory() throws Exception {
        this.assertContenderRejected(() -> this.migrate(false), this::backup);
        this.assertOnlyMigrationCompleted();
    }

    @Test
    public void testDumpCannotUseActiveMigrationDirectory() throws Exception {
        this.assertContenderRejected(() -> this.migrate(false), this::dump);
        this.assertOnlyMigrationCompleted();
        this.dump();
        Assert.assertTrue(new File(this.backup, "person").isFile());
        Assert.assertFalse(new File(this.backup, ".hugegraph-backup").exists());
    }

    @Test
    public void testAuthBackupCannotUseActiveMigrationDirectory() throws Exception {
        this.assertContenderRejected(() -> this.migrate(false), this::authBackup);
        this.assertOnlyMigrationCompleted();
        this.authBackup();
        Assert.assertTrue(new File(this.backup, "users").isFile());
        Assert.assertFalse(new File(this.backup, ".hugegraph-backup").exists());
    }

    @Test
    public void testMigrationCannotUseActiveBackupDirectory() throws Exception {
        this.assertContenderRejected(this::backup, () -> this.migrate(false));
        this.assertBackupRetained();
        this.backup();
        this.assertBackupRetained();
        Assert.assertTrue(this.modeRequests.isEmpty());
    }

    private void assertContenderRejected(Runnable first, Runnable contender) throws Exception {
        CountDownLatch backupStarted = new CountDownLatch(1);
        CountDownLatch continueBackup = new CountDownLatch(1);
        ExecutorService worker = Executors.newSingleThreadExecutor();
        PrintStream stdout = System.out;
        try (PrintStream captured = new PrintStream(OutputStream.nullOutputStream()) {
            @Override
            public void println(String message) {
                if (message.equals("Vertices backup started")) {
                    backupStarted.countDown();
                    try {
                        Assert.assertTrue(continueBackup.await(10, TimeUnit.SECONDS));
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        throw new AssertionError(e);
                    }
                }
            }
        }) {
            System.setOut(captured);
            Future<?> winner = worker.submit(first);
            try {
                Assert.assertTrue(backupStarted.await(10, TimeUnit.SECONDS));
                RuntimeException rejected = this.commandFailure(contender, false);
                Assert.assertTrue(rejected.getMessage(), rejected.getMessage().contains("claim backup directory"));
                Assert.assertTrue(this.modeRequests.isEmpty());
                Assert.assertEquals(0, this.writeRequests.get());
                Assert.assertTrue(this.backup.isDirectory());
            } finally {
                continueBackup.countDown();
                winner.get(10, TimeUnit.SECONDS);
            }
        } finally {
            System.setOut(stdout);
            worker.shutdownNow();
        }
    }

    private void assertOnlyMigrationCompleted() {
        Assert.assertEquals(List.of(MIGRATION_MODE, ORIGINAL_MODE), this.modeRequests);
        Assert.assertEquals(1, this.committedVertices.get());
        Assert.assertFalse(this.backup.exists());
    }

    @Test
    public void testSuccessCleansBackupOnlyAfterModeReset() throws IOException {
        Files.createDirectory(this.backup.toPath());
        this.migrate(false);
        Assert.assertEquals(List.of(MIGRATION_MODE, ORIGINAL_MODE), this.modeRequests);
        Assert.assertEquals(ORIGINAL_MODE, this.mode);
        Assert.assertEquals(1, this.committedVertices.get());
        Assert.assertTrue(this.backupExistedAtReset);
        Assert.assertFalse(this.backup.exists());
    }

    @Test
    public void testKeepLocalDataOnSuccess() {
        this.migrate(true);
        Assert.assertEquals(ORIGINAL_MODE, this.mode);
        Assert.assertEquals(1, this.committedVertices.get());
        this.assertBackupRetained();
    }

    private void migrate(boolean keep) {
        String url = this.url();
        List<String> args = new ArrayList<>(List.of(
                "--url", url, "--graph", "source", "--throw-mode", "true", "migrate",
                "--target-url", url, "--target-graph", "target",
                "--directory", this.backup.getAbsolutePath(), "--log", this.logs.getAbsolutePath(),
                "--huge-types", "vertex", "--retry", "1"));
        if (keep) {
            args.add("--keep-local-data");
        }
        HugeGraphCommand.main(args.toArray(new String[0]));
    }

    private void backup() {
        HugeGraphCommand.main(new String[]{
                "--url", this.url(), "--graph", "source", "--throw-mode", "true", "backup",
                "--directory", this.backup.getAbsolutePath(), "--log", this.logs.getAbsolutePath(),
                "--huge-types", "vertex", "--retry", "1"});
    }

    private void dump() {
        HugeGraphCommand.main(new String[]{
                "--url", this.url(), "--graph", "source", "--throw-mode", "true", "dump",
                "--directory", this.backup.getAbsolutePath(), "--log", this.logs.getAbsolutePath(),
                "--retry", "1"});
    }

    private void authBackup() {
        HugeGraphCommand.main(new String[]{
                "--url", this.url(), "--graph", "source", "--throw-mode", "true", "auth-backup",
                "--directory", this.backup.getAbsolutePath(), "--types", "user", "--retry", "1"});
    }

    private RuntimeException migrationFailure() {
        return this.migrationFailure(false);
    }

    private RuntimeException migrationFailure(boolean interruptBeforeRestore) {
        return this.commandFailure(() -> this.migrate(false), interruptBeforeRestore);
    }

    private RuntimeException commandFailure(Runnable command, boolean interruptBeforeRestore) {
        ByteArrayOutputStream output = new ByteArrayOutputStream();
        PrintStream stdout = System.out;
        try (PrintStream captured = new PrintStream(output, true, StandardCharsets.UTF_8) {
            @Override
            public void println(String message) {
                super.println(message);
                if (interruptBeforeRestore && message.startsWith("Graph 'target' start restore")) {
                    Thread.currentThread().interrupt();
                }
            }
        }) {
            System.setOut(captured);
            command.run();
        } catch (RuntimeException error) {
            this.failureOutput = output.toString(StandardCharsets.UTF_8);
            return error;
        } finally {
            System.setOut(stdout);
        }
        throw new AssertionError("command unexpectedly succeeded with mode requests " + this.modeRequests);
    }

    private void assertRecoveryOutput(String message) {
        Assert.assertTrue(this.failureOutput, this.failureOutput.contains(message));
        Assert.assertTrue(this.failureOutput, this.failureOutput.contains("graph-mode-get"));
        Assert.assertTrue(this.failureOutput, this.failureOutput.contains("graph-mode-set"));
        Assert.assertTrue(this.failureOutput, this.failureOutput.contains(ORIGINAL_MODE));
        Assert.assertTrue(this.failureOutput, this.failureOutput.contains(this.backup.getAbsolutePath()));
    }

    private String url() {
        return "http://127.0.0.1:" + this.server.getAddress().getPort();
    }

    private void assertLoaderCanAcquire() {
        try (HugeClient client = HugeClient.builder(this.url(), "target").build()) {
            Assert.assertEquals(GraphMode.NONE, client.graphs().mode("target"));
            LoadingModeOwner owner = client.graphs().newLoadingOwner("target");
            client.graphs().acquireLoadingOwner("target", owner);
            Assert.assertEquals(GraphMode.LOADING, client.graphs().mode("target"));
            client.graphs().releaseLoadingOwner("target", owner);
            Assert.assertEquals(GraphMode.NONE, client.graphs().mode("target"));
        }
    }

    private void assertBackupRetained() {
        File[] files = this.backup.listFiles();
        Assert.assertNotNull(files);
        Assert.assertTrue(files.length > 0);
    }

    private void handle(HttpExchange exchange) throws IOException {
        String path = exchange.getRequestURI().getPath();
        String method = exchange.getRequestMethod();
        if (path.endsWith("/versions")) {
            respond(exchange, 200, "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.71\"}}");
        } else if (path.endsWith("/graphs/source")) {
            respond(exchange, 200, "{\"name\":\"source\",\"backend\":\"rocksdb\"}");
        } else if (path.endsWith("/vertices/shards") && path.contains("/source/")) {
            respond(exchange, 200, "{\"shards\":[{\"start\":\"\",\"end\":\"\",\"length\":1}]}");
        } else if (path.endsWith("/vertices/scan") && path.contains("/source/")) {
            respond(exchange, 200, this.vertices);
        } else if (path.endsWith("/edges/shards") && path.contains("/source/")) {
            respond(exchange, 200, "{\"shards\":[]}");
        } else if (path.endsWith("/auth/users")) {
            respond(exchange, 200, "{\"users\":[]}");
        } else if (path.endsWith("/graphs/target/mode") && "GET".equals(method)) {
            String observedMode = this.mode;
            if (this.releaseLoaderAfterModeRead) {
                this.releaseLoaderAfterModeRead = false;
                this.mode = "NONE";
            }
            respond(exchange, 200, "{\"mode\":\"" + observedMode + "\"}");
        } else if (path.endsWith("/graphs/target/mode") && "PUT".equals(method)) {
            this.changeMode(exchange);
        } else if (path.endsWith("/graphs/target/schema/vertexlabels") && "GET".equals(method)) {
            if (this.schemaFailureStatus != 0) {
                error(exchange, this.schemaFailureStatus, BEFORE_WRITE_FAILURE);
            } else {
                respond(exchange, 200, "{\"vertexlabels\":[]}");
            }
        } else if (path.endsWith("/graphs/target/mode/owners")) {
            this.loadingOwner(exchange);
        } else if (path.endsWith("/graphs/target/graph/vertices/batch") && "POST".equals(method)) {
            this.writeBatch(exchange);
        } else {
            respond(exchange, 404, "{\"exception\":\"NotFoundException\",\"message\":\"" + path + "\"}");
        }
    }

    private void changeMode(HttpExchange exchange) throws IOException {
        String body = new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
        String requested = body.replace("\"", "");
        this.modeRequests.add(requested);
        if (MIGRATION_MODE.equals(requested) && this.rejectModeEntryAndReleaseLoader) {
            // A Loader acquires after the idle read and releases after the Server rejects the update.
            this.mode = "NONE";
            error(exchange, 409, LOADING_CONFLICT);
            return;
        }
        if (ORIGINAL_MODE.equals(requested)) {
            this.backupExistedAtReset = this.backup.isDirectory();
            if (this.failReset) {
                error(exchange, RESET_FAILURE);
                return;
            }
        }
        this.mode = requested;
        if (MIGRATION_MODE.equals(requested) && this.failModeEntryAfterApplying) {
            error(exchange, ENTRY_FAILURE);
            return;
        }
        respond(exchange, 200, "{\"mode\":\"" + this.mode + "\"}");
    }

    private void loadingOwner(HttpExchange exchange) throws IOException {
        ObjectNode receipt = JSON.createObjectNode()
                                 .put("protocol", 1).put("instance", FIXTURE_INSTANCE).put("epoch", 0);
        if ("PUT".equals(exchange.getRequestMethod())) {
            JsonNode request = JSON.readTree(exchange.getRequestBody());
            boolean acquire = "acquire".equals(request.get("action").asText());
            if (acquire && !"NONE".equals(this.mode)) {
                error(exchange, 409, "Cannot acquire loading ownership");
                return;
            }
            this.mode = acquire ? "LOADING" : "NONE";
            receipt.put("token", request.get("token").asText()).put("mode", this.mode)
                   .put("state", acquire ? "active" : "released");
        }
        respond(exchange, 200, JSON.writeValueAsString(receipt));
    }

    private void writeBatch(HttpExchange exchange) throws IOException {
        int count;
        try (InputStream body = exchange.getRequestBody();
             InputStream decoded = "gzip".equals(exchange.getRequestHeaders().getFirst("Content-Encoding")) ?
                                   new GZIPInputStream(body) : body) {
            count = JSON.readTree(decoded).size();
        }
        int request = this.writeRequests.incrementAndGet();
        if (this.failFirstWriteResponse) {
            if (request == 1) {
                this.committedVertices.addAndGet(count);
            }
            error(exchange, LOST_RESPONSE);
            return;
        }
        if (this.failAfterFirstBatch && request > 1) {
            error(exchange, WRITE_FAILURE);
            return;
        }
        this.committedVertices.addAndGet(count);
        String ids = IntStream.rangeClosed(1, count).mapToObj(Integer::toString)
                              .collect(Collectors.joining(",", "[", "]"));
        respond(exchange, 201, ids);
    }

    private static void error(HttpExchange exchange, String message) throws IOException {
        error(exchange, 500, message);
    }

    private static void error(HttpExchange exchange, int status, String message) throws IOException {
        respond(exchange, status, "{\"exception\":\"java.lang.IllegalStateException\",\"message\":\"" + message + "\"}");
    }

    private static void respond(HttpExchange exchange, int status, String response) throws IOException {
        byte[] body = response.getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.sendResponseHeaders(status, body.length);
        try (OutputStream output = exchange.getResponseBody()) {
            output.write(body);
        }
    }

    private static String sourceVertices(int count) {
        return IntStream.rangeClosed(1, count)
                        .mapToObj(id -> "{\"id\":" + id + ",\"label\":\"person\",\"properties\":{}}")
                        .collect(Collectors.joining(",", "{\"vertices\":[", "],\"page\":null}"));
    }

    private static Throwable rootCause(Throwable error) {
        while (error.getCause() != null) {
            error = error.getCause();
        }
        return error;
    }
}
