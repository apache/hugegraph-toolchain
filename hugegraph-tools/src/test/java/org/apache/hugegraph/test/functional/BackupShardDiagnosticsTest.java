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
import java.io.OutputStream;
import java.io.PrintStream;
import java.io.UncheckedIOException;
import java.net.InetSocketAddress;
import java.net.SocketTimeoutException;
import java.nio.charset.StandardCharsets;
import java.nio.file.FileSystems;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.function.Supplier;
import java.util.stream.Stream;

import org.apache.hugegraph.base.ToolClient;
import org.apache.hugegraph.cmd.HugeGraphCommand;
import org.apache.hugegraph.cmd.SubCommands;
import org.apache.hugegraph.exception.ToolsException;
import org.apache.hugegraph.manager.BackupManager;
import org.apache.hugegraph.structure.constant.HugeType;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Assume;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;

public class BackupShardDiagnosticsTest {

    private static final String LIMIT_ERROR =
            "{\"exception\":\"java.lang.IllegalStateException\",\"message\":\"Too many records\"}";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private HttpServer server;
    private final AtomicInteger pageRequests = new AtomicInteger();
    private volatile String shardBody = "{\"shards\":[]}";

    @Before
    public void setup() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", exchange -> {
            String path = exchange.getRequestURI().getPath();
            int status = 200;
            String response;
            if (path.endsWith("/versions")) {
                response = "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.71\"}}";
            } else if (path.endsWith("/graphs/hugegraph")) {
                response = "{\"name\":\"hugegraph\",\"backend\":\"memory\"}";
            } else if (path.endsWith("/vertices/shards")) {
                response = this.shardBody;
            } else if (path.endsWith("/vertices/scan")) {
                this.pageRequests.incrementAndGet();
                status = 500;
                response = LIMIT_ERROR;
            } else {
                status = 404;
                response = "{}";
            }
            byte[] body = response.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, body.length);
            try (OutputStream output = exchange.getResponseBody()) {
                output.write(body);
            }
        });
        this.server.start();
    }

    @After
    public void teardown() {
        this.server.stop(0);
    }

    @Test
    public void testRetainsAllLimitAndTimeoutDiagnosticsAfterRetries() throws Exception {
        this.shardBody = "{\"shards\":[{\"start\":\"timeout1\",\"end\":\"\",\"length\":1}," +
                         "{\"start\":\"limit1\",\"end\":\"\",\"length\":1}," +
                         "{\"start\":\"timeout2\",\"end\":\"\",\"length\":1}," +
                         "{\"start\":\"limit2\",\"end\":\"\",\"length\":1}]}";
        AtomicInteger timeoutAttempts = new AtomicInteger();
        SubCommands.Backup command = this.command(1);
        BackupManager manager = new BackupManager(this.connection()) {
            @Override
            public <R> R retry(Supplier<R> supplier, String description) {
                // Simulate a timed-out request without making the test wait for a socket timeout.
                if (description.contains("start=timeout")) {
                    return super.retry(() -> {
                        timeoutAttempts.incrementAndGet();
                        throw new RuntimeException(new SocketTimeoutException("Read timed out"));
                    }, description);
                }
                return super.retry(supplier, description);
            }
        };
        manager.init(command);
        try {
            Assert.assertThrows(ToolsException.class, () -> manager.backup(command.types()));
            Assert.assertEquals(4, timeoutAttempts.get());
            Assert.assertEquals(4, this.pageRequests.get());
            assertShardStarts(command, "_timeout_shards", Set.of("timeout1", "timeout2"));
            assertShardStarts(command, "_limit_exceed_shards", Set.of("limit1", "limit2"));
            assertJournalStarts(command, "_timeout_shards", Set.of("timeout1", "timeout2"));
            assertJournalStarts(command, "_limit_exceed_shards", Set.of("limit1", "limit2"));
        } finally {
            manager.close();
        }
    }

    @Test
    public void testShardReportWriteFailureDoesNotReplaceBackupFailure() throws Exception {
        this.shardBody = "{\"shards\":[{\"start\":\"\",\"end\":\"\",\"length\":1}]}";
        SubCommands.Backup command = this.command(1);
        BackupManager manager = this.manager(command);
        ByteArrayOutputStream output = new ByteArrayOutputStream();
        PrintStream previous = System.out;
        try (PrintStream capture = new PrintStream(output, false, StandardCharsets.UTF_8)) {
            String suffix = "_limit_exceed_shards";
            String filename = HugeType.VERTEX.string() + suffix;
            Path logDir = Paths.get(command.logDir());
            Files.createDirectory(logDir.resolve(filename));
            Files.createDirectory(logDir.resolve(filename + ".jsonl"));
            System.setOut(capture);
            Throwable failure = Assert.assertThrows(
                    ToolsException.class, () -> manager.backup(command.types()));
            Assert.assertEquals("Too many records", failure.getCause().getCause().getMessage());
            String printed = output.toString(StandardCharsets.UTF_8);
            Assert.assertTrue(printed, printed.contains("Failed to write shard report '" + filename + "'"));
            Assert.assertTrue(printed, printed.contains("Failed to publish shard journal '"));
            Assert.assertTrue(printed, printed.contains("-" + filename + ".jsonl'"));
            assertJournalStarts(activeJournal(command, suffix), Set.of(""));
            Assert.assertFalse(printed, printed.lines().filter(line -> line.contains("Failed to write shard"))
                                               .anyMatch(line -> line.contains(command.logDir())));
            try (Stream<Path> entries = Files.list(logDir)) {
                Assert.assertFalse(entries.anyMatch(path -> path.getFileName().toString().endsWith(".tmp")));
            }
        } finally {
            System.setOut(previous);
            manager.close();
        }
    }

    @Test
    public void testPublishesFailuresDuringBackupWithoutSharingActiveJournals() throws Exception {
        this.shardBody = "{\"shards\":[{\"start\":\"immediate1\",\"end\":\"\",\"length\":1}," +
                         "{\"start\":\"delayed\",\"end\":\"\",\"length\":1}," +
                         "{\"start\":\"immediate2\",\"end\":\"\",\"length\":1}]}";
        CountDownLatch delayedStarted = new CountDownLatch(1);
        CountDownLatch releaseDelayed = new CountDownLatch(1);
        SubCommands.Backup command = this.command(1);
        BackupManager manager = new BackupManager(this.connection()) {
            @Override
            public <R> R retry(Supplier<R> supplier, String description) {
                if (description.contains("start=delayed")) {
                    delayedStarted.countDown();
                    try {
                        Assert.assertTrue(releaseDelayed.await(20, TimeUnit.SECONDS));
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        throw new AssertionError(e);
                    }
                }
                return super.retry(supplier, description);
            }
        };
        manager.init(command);
        ExecutorService executor = Executors.newSingleThreadExecutor();
        try {
            Future<?> backup = executor.submit(() -> manager.backup(command.types()));
            Assert.assertTrue(delayedStarted.await(10, TimeUnit.SECONDS));
            String suffix = "_limit_exceed_shards";
            Path report = Paths.get(command.logDir(), HugeType.VERTEX.string() + suffix);
            Path journal = activeJournal(command, suffix);
            long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(10);
            while ((journal == null || Files.readAllLines(journal).size() < 2)
                   && System.nanoTime() < deadline) {
                Thread.sleep(10);
                journal = activeJournal(command, suffix);
            }
            Assert.assertTrue("Published shard diagnostics must not depend on the delayed shard",
                              Files.isRegularFile(report));
            Assert.assertFalse(backup.isDone());
            assertJournalStarts(journal, Set.of("immediate1", "immediate2"));
            JsonNode live = new ObjectMapper().readTree(report.toFile()).get("shards");
            Assert.assertEquals(1, live.size());
            Assert.assertTrue(Set.of("immediate1", "immediate2").contains(live.get(0).get("start").asText()));
            SubCommands.Backup competing = this.command(1);
            competing.logDir(command.logDir());
            this.shardBody = "{\"shards\":[{\"start\":\"contender\",\"end\":\"\",\"length\":1}]}";
            BackupManager contender = new BackupManager(this.connection());
            try {
                contender.init(competing);
                Assert.assertThrows(ToolsException.class, () -> contender.backup(competing.types()));
                assertJournalStarts(competing, suffix, Set.of("contender"));
                assertJournalStarts(journal, Set.of("immediate1", "immediate2"));
            } finally {
                contender.shutdown("backup");
                contender.close();
            }
            releaseDelayed.countDown();
            Assert.assertThrows(ExecutionException.class, () -> backup.get(10, TimeUnit.SECONDS));
            assertShardStarts(command, suffix, Set.of("immediate1", "immediate2", "delayed"));
            assertJournalStarts(command, suffix, Set.of("immediate1", "immediate2", "delayed"));
            Assert.assertNull(activeJournal(command, suffix));
        } finally {
            releaseDelayed.countDown();
            executor.shutdown();
            try {
                Assert.assertTrue(executor.awaitTermination(10, TimeUnit.SECONDS));
            } finally {
                manager.close();
            }
        }
    }

    @Test
    public void testConcurrentReportsAndJournalsIdentifyTheirRuns() throws Exception {
        this.shardBody = "{\"shards\":[{\"start\":\"first\",\"end\":\"first-end\",\"length\":31}]}";
        CountDownLatch beforeJournal = new CountDownLatch(1);
        CountDownLatch publishJournal = new CountDownLatch(1);
        SubCommands.Backup firstCommand = this.command(1);
        BackupManager first = new BackupManager(this.connection()) {
            @Override
            public void doBackup(List<HugeType> types) {
                try {
                    super.doBackup(types);
                } finally {
                    beforeJournal.countDown();
                    try {
                        Assert.assertTrue(publishJournal.await(10, TimeUnit.SECONDS));
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        throw new AssertionError(e);
                    }
                }
            }
        };
        first.init(firstCommand);
        ExecutorService executor = Executors.newSingleThreadExecutor();
        try {
            Future<?> firstBackup = executor.submit(() -> first.backup(firstCommand.types()));
            Assert.assertTrue(beforeJournal.await(10, TimeUnit.SECONDS));
            String suffix = "_limit_exceed_shards";
            assertShardStarts(firstCommand, suffix, Set.of("first"));
            String firstRun = reportRunId(firstCommand, suffix);
            Assert.assertEquals(firstRun, assertJournalStarts(activeJournal(firstCommand, suffix), Set.of("first")));

            this.shardBody = "{\"shards\":[{\"start\":\"second\",\"end\":\"second-end\",\"length\":47}]}";
            SubCommands.Backup secondCommand = this.command(1);
            secondCommand.logDir(firstCommand.logDir());
            BackupManager second = this.manager(secondCommand);
            try {
                Assert.assertThrows(ToolsException.class, () -> second.backup(secondCommand.types()));
            } finally {
                second.close();
            }
            String secondRun = reportRunId(secondCommand, suffix);
            Assert.assertNotEquals(firstRun, secondRun);
            Assert.assertEquals(secondRun, assertJournalStarts(secondCommand, suffix, Set.of("second")));

            publishJournal.countDown();
            Assert.assertThrows(ExecutionException.class, () -> firstBackup.get(10, TimeUnit.SECONDS));
            assertShardStarts(firstCommand, suffix, Set.of("second"));
            Assert.assertEquals(secondRun, reportRunId(firstCommand, suffix));
            Assert.assertEquals(firstRun, assertJournalStarts(firstCommand, suffix, Set.of("first")));
            Path report = Paths.get(firstCommand.logDir(), HugeType.VERTEX.string() + suffix);
            Path journal = report.resolveSibling(report.getFileName() + ".jsonl");
            ObjectMapper mapper = new ObjectMapper();
            JsonNode reportShard = mapper.readTree(report.toFile()).get("shards").get(0);
            JsonNode journalShard = mapper.readTree(Files.readString(journal));
            Assert.assertEquals("second-end", reportShard.get("end").asText());
            Assert.assertEquals(47L, reportShard.get("length").asLong());
            Assert.assertEquals("first-end", journalShard.get("end").asText());
            Assert.assertEquals(31L, journalShard.get("length").asLong());
        } finally {
            publishJournal.countDown();
            executor.shutdown();
            try {
                Assert.assertTrue(executor.awaitTermination(10, TimeUnit.SECONDS));
            } finally {
                first.close();
            }
        }
    }

    @Test
    public void testEmptyActiveJournalDoesNotReplaceSharedJournal() throws Exception {
        this.shardBody = "{\"shards\":[{\"start\":\"current\",\"end\":\"\",\"length\":1}]}";
        SubCommands.Backup command = this.command(1);
        String suffix = "_limit_exceed_shards";
        Path shared = Paths.get(command.logDir(), HugeType.VERTEX.string() + suffix + ".jsonl");
        String previous = "{\"start\":\"previous\",\"end\":\"\",\"length\":1,\"run_id\":\"other-run\"}\n";
        BackupManager manager = new BackupManager(this.connection()) {
            @Override
            protected void publishShardJournals() {
                try {
                    Path active = activeJournal(command, suffix);
                    Assert.assertNotNull(active);
                    // Model the file left after a failed first append rolled back to zero.
                    Files.writeString(active, "");
                    Files.writeString(shared, previous);
                } catch (IOException e) {
                    throw new UncheckedIOException(e);
                }
                super.publishShardJournals();
            }
        };
        manager.init(command);
        try {
            Assert.assertThrows(ToolsException.class, () -> manager.backup(command.types()));
            Assert.assertEquals(previous, Files.readString(shared));
            Assert.assertEquals(0L, Files.size(activeJournal(command, suffix)));
        } finally {
            manager.close();
        }
    }

    @Test
    public void testConcurrentStartsCanClearTheSameCompletedDiagnostics() throws Exception {
        SubCommands.Backup first = this.command(1);
        SubCommands.Backup second = this.command(1);
        second.logDir(first.logDir());
        Path report = Paths.get(first.logDir(), HugeType.VERTEX.string() + "_timeout_shards");
        Path journal = report.resolveSibling(report.getFileName() + ".jsonl");
        Files.writeString(report, "{\"shards\":[]}\n");
        Files.writeString(journal, "{\"start\":\"previous\",\"end\":\"\",\"length\":1}\n");
        BackupManager firstManager = new BackupManager(this.connection());
        BackupManager secondManager = new BackupManager(this.connection());
        CountDownLatch waiting = new CountDownLatch(2);
        ExecutorService executor = Executors.newFixedThreadPool(2);
        try {
            Future<?> firstInit = executor.submit(() -> {
                waiting.countDown();
                Assert.assertTrue(waiting.await(10, TimeUnit.SECONDS));
                firstManager.init(first);
                return null;
            });
            Future<?> secondInit = executor.submit(() -> {
                waiting.countDown();
                Assert.assertTrue(waiting.await(10, TimeUnit.SECONDS));
                secondManager.init(second);
                return null;
            });
            firstInit.get(10, TimeUnit.SECONDS);
            secondInit.get(10, TimeUnit.SECONDS);
            Assert.assertFalse(Files.exists(report));
            Assert.assertFalse(Files.exists(journal));
        } finally {
            executor.shutdownNow();
            try {
                Assert.assertTrue(executor.awaitTermination(10, TimeUnit.SECONDS));
            } finally {
                firstManager.shutdown("backup");
                firstManager.close();
                secondManager.shutdown("backup");
                secondManager.close();
            }
        }
    }

    @Test
    public void testDumpCommandPublishesItsOwnFailureJournal() throws Exception {
        SubCommands.Backup diagnostics = this.command(1);
        String suffix = "_limit_exceed_shards";
        String previousRun = "";
        for (String start : List.of("dump-first", "dump-second")) {
            this.shardBody = "{\"shards\":[{\"start\":\"" + start + "\",\"end\":\"\",\"length\":1}]}";
            String url = "http://127.0.0.1:" + this.server.getAddress().getPort();
            String output = this.temporary.newFolder().getAbsolutePath();
            Throwable failure = Assert.assertThrows(ToolsException.class, () -> HugeGraphCommand.main(new String[]{
                    "--throw-mode", "true", "--url", url, "dump", "-d", output, "-l", diagnostics.logDir(),
                    "-T", "2", "--retry", "1"
            }));
            Assert.assertEquals("Too many records", failure.getCause().getCause().getMessage());
            assertShardStarts(diagnostics, suffix, Set.of(start));
            String run = reportRunId(diagnostics, suffix);
            Assert.assertNotEquals(previousRun, run);
            Assert.assertEquals(run, assertJournalStarts(diagnostics, suffix, Set.of(start)));
            Assert.assertNull(activeJournal(diagnostics, suffix));
            previousRun = run;
        }
    }

    @Test
    public void testJournalCleanupPreservesSameNameDirectory() throws Exception {
        SubCommands.Backup command = this.command(1);
        Map<Path, String> previous = previousShardDiagnostics(command);
        Path journal = Paths.get(command.logDir(), HugeType.VERTEX.string() + "_timeout_shards.jsonl");
        Path retained = Files.createDirectory(journal).resolve("keep.txt");
        Files.writeString(retained, "keep this file");
        this.assertJournalCleanupRefuses(command, journal, previous);
        Assert.assertEquals("keep this file", Files.readString(retained));
    }

    @Test
    public void testJournalCleanupDoesNotFollowLink() throws Exception {
        Assume.assumeTrue(FileSystems.getDefault().supportedFileAttributeViews().contains("posix"));
        SubCommands.Backup command = this.command(1);
        Map<Path, String> previous = previousShardDiagnostics(command);
        Path retained = this.temporary.newFile().toPath();
        Files.writeString(retained, "keep the target");
        Path journal = Paths.get(command.logDir(), HugeType.VERTEX.string() + "_timeout_shards.jsonl");
        Files.createSymbolicLink(journal, retained);
        this.assertJournalCleanupRefuses(command, journal, previous);
        Assert.assertEquals(retained, Files.readSymbolicLink(journal));
        Assert.assertEquals("keep the target", Files.readString(retained));
    }

    @Test
    public void testJournalCleanupRemovesPreviousRegularFile() throws Exception {
        SubCommands.Backup command = this.command(1);
        Path journal = Paths.get(command.logDir(), HugeType.VERTEX.string() + "_timeout_shards.jsonl");
        Files.writeString(journal, "{\"start\":\"previous\",\"end\":\"\",\"length\":1}\n");
        BackupManager manager = this.manager(command);
        try {
            Assert.assertFalse(Files.exists(journal));
        } finally {
            manager.shutdown("backup");
            manager.close();
        }
    }

    @Test
    public void testStartupRetainsUnownedTemporaryReportFiles() throws Exception {
        SubCommands.Backup command = this.command(1);
        Path logDir = Paths.get(command.logDir());
        Path staged = Files.createTempFile(logDir, HugeType.VERTEX.string() + "_timeout_shards", ".tmp");
        Files.writeString(staged, "another backup's pending report");
        BackupManager manager = this.manager(command);
        try {
            Assert.assertEquals("another backup's pending report", Files.readString(staged));
        } finally {
            manager.shutdown("backup");
            manager.close();
        }
    }

    private static Map<Path, String> previousShardDiagnostics(SubCommands.Backup command) throws IOException {
        Path logDir = Paths.get(command.logDir());
        Map<Path, String> previous = Map.of(
                logDir.resolve("preserved_shards"), "{\"shards\":[]}",
                logDir.resolve(HugeType.EDGE.string() + "_timeout_shards.jsonl"),
                "{\"start\":\"previous\",\"end\":\"\",\"length\":1}\n");
        for (Map.Entry<Path, String> entry : previous.entrySet()) {
            Files.writeString(entry.getKey(), entry.getValue());
        }
        return previous;
    }

    private void assertJournalCleanupRefuses(SubCommands.Backup command, Path journal,
                                             Map<Path, String> previous) throws IOException {
        BackupManager manager = new BackupManager(this.connection());
        try {
            Throwable failure = Assert.assertThrows(ToolsException.class, () -> manager.init(command));
            Assert.assertTrue(failure.getMessage(), failure.getMessage().contains(journal.getFileName().toString()));
            Assert.assertTrue(failure.getMessage(), failure.getMessage().contains("not a regular file"));
            for (Map.Entry<Path, String> entry : previous.entrySet()) {
                Assert.assertEquals(entry.getValue(), Files.readString(entry.getKey()));
            }
        } finally {
            manager.shutdown("backup");
            manager.close();
        }
    }

    private BackupManager manager(SubCommands.Backup command) {
        BackupManager manager = new BackupManager(this.connection());
        manager.init(command);
        return manager;
    }

    private static void assertShardStarts(SubCommands.Backup command, String suffix, Set<String> expected)
                                          throws IOException {
        File report = Paths.get(command.logDir(), HugeType.VERTEX.string() + suffix).toFile();
        JsonNode shards = new ObjectMapper().readTree(report).get("shards");
        Assert.assertTrue(shards.isArray());
        Assert.assertEquals(expected.size(), shards.size());
        Set<String> starts = new HashSet<>();
        shards.forEach(shard -> starts.add(shard.get("start").asText()));
        Assert.assertEquals(expected, starts);
    }

    private static String reportRunId(SubCommands.Backup command, String suffix) throws IOException {
        File report = Paths.get(command.logDir(), HugeType.VERTEX.string() + suffix).toFile();
        JsonNode id = new ObjectMapper().readTree(report).path("run_id");
        Assert.assertTrue("Expected a report run_id", id.isTextual() && !id.asText().isEmpty());
        return id.asText();
    }

    private static String assertJournalStarts(SubCommands.Backup command, String suffix, Set<String> expected)
                                              throws IOException {
        Path journal = Paths.get(command.logDir(), HugeType.VERTEX.string() + suffix + ".jsonl");
        return assertJournalStarts(journal, expected);
    }

    private static String assertJournalStarts(Path journal, Set<String> expected) throws IOException {
        Assert.assertNotNull("Expected a shard journal", journal);
        List<String> events = Files.readAllLines(journal);
        ObjectMapper mapper = new ObjectMapper();
        Set<String> starts = new HashSet<>();
        Set<String> runs = new HashSet<>();
        for (String event : events) {
            JsonNode shard = mapper.readTree(event);
            starts.add(shard.get("start").asText());
            runs.add(shard.path("run_id").asText());
        }
        Assert.assertEquals(expected.size(), events.size());
        Assert.assertEquals(expected, starts);
        Assert.assertEquals(1, runs.size());
        String run = runs.iterator().next();
        Assert.assertFalse("Expected a journal run_id", run.isEmpty());
        return run;
    }

    private static Path activeJournal(SubCommands.Backup command, String suffix) throws IOException {
        String tail = "-" + HugeType.VERTEX.string() + suffix + ".jsonl";
        try (Stream<Path> entries = Files.list(Paths.get(command.logDir()))) {
            return entries.filter(path -> path.getFileName().toString().endsWith(tail))
                          .findFirst().orElse(null);
        }
    }

    private SubCommands.Backup command(int retry) throws Exception {
        File backup = this.temporary.newFolder();
        SubCommands.Backup command = new SubCommands.Backup();
        command.directory(backup.getAbsolutePath());
        command.logDir(this.temporary.newFolder().getAbsolutePath());
        command.threadsNum = 2;
        command.retry(retry);
        command.types(Collections.singletonList(HugeType.VERTEX));
        return command;
    }

    private ToolClient.ConnectionInfo connection() {
        String url = "http://127.0.0.1:" + this.server.getAddress().getPort();
        return new ToolClient.ConnectionInfo(url, "hugegraph", null, null, 1000,
                                             null, null);
    }
}
