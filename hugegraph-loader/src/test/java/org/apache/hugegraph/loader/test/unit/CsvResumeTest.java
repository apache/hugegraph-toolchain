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
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import java.util.stream.IntStream;

import org.apache.hugegraph.loader.HugeGraphLoader;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.LoadMapping;
import org.apache.hugegraph.loader.progress.InputProgress;
import org.apache.hugegraph.loader.progress.LoadProgress;
import org.apache.hugegraph.loader.test.unit.DryRunTest.GraphFixture;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.fasterxml.jackson.databind.ObjectMapper;

public class CsvResumeTest {

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    @Test(timeout = 15000)
    public void testFirstImportCanResumeAnUnfinishedFile() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = mapping(work, csv(work, "a", 7));
        try (GraphFixture server = new GraphFixture(true)) {
            LoadProgress partial = run(server, mapping, false, 3, 1);
            Assert.assertEquals(3L, partial.vertexLoaded());
            Assert.assertTrue(partial.get("people").loadedItems().isEmpty());
            // The physical offset includes the header. The read budget does not.
            Assert.assertEquals(4L, partial.get("people").loadingItem("a.csv").offset());

            LoadProgress resumed = run(server, mapping, true, -1, 1);
            Assert.assertEquals(4L, resumed.vertexLoaded());
            Assert.assertEquals(8L, resumed.get("people").loadedItem("a.csv").offset());
            assertInsertedOnce(server, "a", 7);
        }
    }

    @Test(timeout = 15000)
    public void testConsecutiveLimitsAndExactEndOfFile() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = mapping(work, csv(work, "a", 9));
        try (GraphFixture server = new GraphFixture(true)) {
            for (int i = 0; i < 3; i++) {
                Assert.assertEquals(3L, run(server, mapping, true, 3, 1).vertexLoaded());
            }
            LoadProgress eof = run(server, mapping, true, -1, 1);
            Assert.assertEquals(0L, eof.vertexLoaded());
            Assert.assertTrue(eof.get("people").loadingItems().isEmpty());
            Assert.assertEquals(10L, eof.get("people").loadedItem("a.csv").offset());
            assertInsertedOnce(server, "a", 9);
        }
    }

    @Test(timeout = 20000)
    public void testDirectoryReadersShareBudgetAndFlushPartialBatches() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path files = Files.createDirectory(work.resolve("input"));
        List<String> expected = new ArrayList<>();
        for (String prefix : List.of("a", "b", "c", "d")) {
            csv(files, prefix, 13);
            expected.addAll(names(prefix, 13));
        }
        Path mapping = mapping(work, files);
        try (GraphFixture server = new GraphFixture(true)) {
            for (int i = 0; i < 3; i++) {
                LoadProgress partial = run(server, mapping, i != 0, 11, 2);
                Assert.assertEquals(11L, partial.vertexLoaded());
                Assert.assertEquals((i + 1) * 11, server.inserted.size());
            }
            Assert.assertEquals(19L, run(server, mapping, true, -1, 2).vertexLoaded());
            Assert.assertEquals(expected.stream().sorted().toList(),
                                server.inserted.stream().sorted().toList());
        }
    }

    @Test(timeout = 15000)
    public void testNewEarlierFileDoesNotEraseUnvisitedProgress() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path files = Files.createDirectory(work.resolve("input"));
        csv(files, "b", 5);
        Path mapping = mapping(work, files);
        try (GraphFixture server = new GraphFixture(true)) {
            Assert.assertEquals(2L, run(server, mapping, true, 2, 1).vertexLoaded());
            csv(files, "a", 3);
            InputProgress saved = run(server, mapping, true, 1, 1).get("people");
            Assert.assertEquals(2L, saved.loadingItem("a.csv").offset());
            Assert.assertEquals(3L, saved.loadingItem("b.csv").offset());
            Assert.assertEquals(5L, run(server, mapping, true, -1, 1).vertexLoaded());
            Assert.assertEquals(List.of("a0", "a1", "a2", "b0", "b1", "b2", "b3", "b4"),
                                server.inserted.stream().sorted().toList());
        }
    }

    @Test(timeout = 20000)
    public void testLoggedRowAndReplayKeepTheSourceCheckpoint() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path input = csv(work, "a", 7);
        Files.writeString(input, Files.readString(input).replace("a1,5", "a1,invalid"));
        Path mapping = mapping(work, input);
        try (GraphFixture server = new GraphFixture(true)) {
            HugeGraphLoader first = loader(server, mapping, false, 3, 1);
            first.context().options().maxParseErrors = 2;
            try {
                Assert.assertFalse(first.load());
            } finally {
                first.shutdown();
            }
            Assert.assertEquals(1L, first.context().summary().totalParseFailures());
            Assert.assertEquals(4L, checkpoint(first).get("people").loadingItem("a.csv").offset());
            Assert.assertEquals(4L, run(server, mapping, true, -1, 1).vertexLoaded());

            Path errors = work.resolve("mapping/failure-data/people.error");
            String rows = Files.readString(errors);
            Assert.assertTrue(rows.contains("a1,invalid"));
            Files.writeString(errors, rows.replace("a1,invalid", "a1,5"));
            HugeGraphLoader replay = loader(server, mapping, false, -1, 1, true);
            try {
                Assert.assertTrue(replay.load());
            } finally {
                replay.shutdown();
            }
            Assert.assertEquals(0L, run(server, mapping, true, -1, 1).vertexLoaded());
            assertInsertedOnce(server, "a", 7);
        }
    }

    @Test(timeout = 15000)
    public void testErrorThresholdPreservesDeliveredRows() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path input = csv(work, "a", 7);
        Files.writeString(input, Files.readString(input).replace("a2,5", "a2,invalid"));
        Path mapping = mapping(work, input);
        try (GraphFixture server = new GraphFixture(true)) {
            HugeGraphLoader first = loader(server, mapping, false, 6, 1);
            try {
                Assert.assertFalse(first.load());
            } finally {
                first.shutdown();
            }
            Assert.assertEquals(5L, checkpoint(first).get("people").loadingItem("a.csv").offset());
            Assert.assertEquals(3L, run(server, mapping, true, -1, 1).vertexLoaded());
            Assert.assertEquals(List.of("a0", "a1", "a3", "a4", "a5", "a6"),
                                server.inserted.stream().sorted().toList());
        }
    }

    @Test(timeout = 20000)
    public void testReadErrorDrainsValidRowsAndKeepsOtherFilesResumable() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path files = Files.createDirectory(work.resolve("input"));
        Files.writeString(files.resolve("a.csv"), "name,score\na,5\na,5\nb,1,extra\nc,7\n");
        csv(files, "d", 8);
        Path mapping = mapping(work, files);
        try (GraphFixture server = new GraphFixture(true)) {
            HugeGraphLoader first = loader(server, mapping, false, 20, 2);
            try {
                Assert.assertFalse(first.load());
            } finally {
                first.shutdown();
            }
            Assert.assertEquals(1L, first.context().summary().totalReadFailures());
            Assert.assertEquals(4L, checkpoint(first).get("people").loadingItem("a.csv").offset());
            // The failure log deduplicates raw rows. Both valid inputs must go to the graph.
            Assert.assertEquals(2L, server.inserted.stream().filter("a"::equals).count());
            String errors = Files.readString(work.resolve("mapping/failure-data/people.error"));
            Assert.assertTrue(errors.contains("b,1,extra"));
            Assert.assertFalse(errors.contains("a,5"));

            run(server, mapping, true, -1, 2);
            List<String> expected = new ArrayList<>(List.of("a", "a", "c"));
            expected.addAll(names("d", 8));
            Assert.assertEquals(expected, server.inserted.stream().sorted().toList());
        }
    }

    @Test(timeout = 20000)
    public void testShutdownDrainsSubmittedRowsBeforeSavingProgress() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = mapping(work, csv(work, "a", 32));
        CountDownLatch writing = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        ExecutorService workers = Executors.newFixedThreadPool(2);
        try (GraphFixture server = new GraphFixture(true)) {
            server.beforeBatch = () -> {
                writing.countDown();
                try {
                    Assert.assertTrue(release.await(5, TimeUnit.SECONDS));
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    throw new AssertionError(e);
                }
            };
            HugeGraphLoader first = loader(server, mapping, false, -1, 1);
            try {
                Future<Boolean> loading = workers.submit(first::load);
                Assert.assertTrue(writing.await(5, TimeUnit.SECONDS));
                CountDownLatch closing = new CountDownLatch(1);
                Future<?> shutdown = workers.submit(() -> {
                    closing.countDown();
                    first.shutdown();
                });
                Assert.assertTrue(closing.await(5, TimeUnit.SECONDS));
                try {
                    shutdown.get(100, TimeUnit.MILLISECONDS);
                    Assert.fail("Shutdown closed the client before the first batch completed");
                } catch (TimeoutException expected) {
                    // The first insert is still in flight.
                } finally {
                    release.countDown();
                }
                shutdown.get(6, TimeUnit.SECONDS);
                Assert.assertTrue(loading.get(5, TimeUnit.SECONDS));
            } finally {
                release.countDown();
                first.shutdown();
            }
            int written = server.inserted.size();
            Assert.assertTrue(written > 0 && written < 32);
            Assert.assertEquals(written + 1L, checkpoint(first).get("people").loadingItem("a.csv").offset());
            Assert.assertEquals(32L - written, run(server, mapping, true, -1, 1).vertexLoaded());
            assertInsertedOnce(server, "a", 32);
        } finally {
            workers.shutdownNow();
        }
    }

    private static LoadProgress run(GraphFixture server, Path mapping, boolean incremental,
                                    int limit, int readers) throws IOException {
        HugeGraphLoader loader = loader(server, mapping, incremental, limit, readers);
        try {
            Assert.assertTrue(loader.load());
        } finally {
            loader.shutdown();
        }
        Assert.assertEquals(0L, loader.context().summary().totalInsertFailures());
        return checkpoint(loader);
    }

    private static LoadProgress checkpoint(HugeGraphLoader loader) throws IOException {
        String file = LoadProgress.format(loader.context().options(), loader.context().timestamp());
        return LoadProgress.read(Path.of(file).toFile());
    }

    private static HugeGraphLoader loader(GraphFixture server, Path mapping, boolean incremental,
                                          int limit, int readers) {
        return loader(server, mapping, incremental, limit, readers, false);
    }

    private static HugeGraphLoader loader(GraphFixture server, Path mapping, boolean incremental,
                                          int limit, int readers, boolean replay) {
        LoadOptions options = LoadOptions.parseOptions(new String[]{
                "-f", mapping.toString(), "-g", "sample", "-h", "127.0.0.1", "-p", String.valueOf(server.port()),
                "--timeout", "8", "--parser-threads", String.valueOf(readers), "--batch-size", "4",
                "--batch-insert-threads", "1", "--single-insert-threads", "1", "--print-progress", "false",
                "--failure-mode", String.valueOf(replay)
        });
        options.incrementalMode = incremental;
        options.maxReadLines = limit;
        return new HugeGraphLoader(options, LoadMapping.of(options.file));
    }

    private static Path csv(Path directory, String prefix, int count) throws IOException {
        StringBuilder rows = new StringBuilder("name,score\n");
        names(prefix, count).forEach(name -> rows.append(name).append(",5\n"));
        return Files.writeString(directory.resolve(prefix + ".csv"), rows);
    }

    private static List<String> names(String prefix, int count) {
        return IntStream.range(0, count).mapToObj(i -> prefix + i).toList();
    }

    private static void assertInsertedOnce(GraphFixture server, String prefix, int count) {
        // Compare requests, since an upsert can hide duplicate writes in a set of keys.
        Assert.assertEquals(names(prefix, count).stream().sorted().toList(),
                            server.inserted.stream().sorted().toList());
    }

    private static Path mapping(Path directory, Path input) throws IOException {
        String path = new ObjectMapper().writeValueAsString(input.toString());
        return Files.writeString(directory.resolve("mapping.json"), """
                {"version":"2.0","structs":[
                  {"id":"people","input":{"type":"file","format":"CSV","path":%s},
                   "vertices":[{"label":"person"}]}
                ]}
                """.formatted(path));
    }
}
