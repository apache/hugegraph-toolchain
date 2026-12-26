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
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.zip.GZIPInputStream;

import org.apache.hugegraph.loader.HugeGraphLoader;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.LoadMapping;
import org.apache.hugegraph.loader.metrics.LoadMetrics;
import org.apache.hugegraph.loader.progress.LoadProgress;
import org.apache.hugegraph.loader.reader.InputReader;
import org.apache.hugegraph.loader.util.LoadUtil;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class DryRunTest {

    private static final String KAFKA_SOURCE = """
            {"type":"KAFKA","bootstrap_server":"fixture-without-port","topic":"preview",
             "group":"existing-test-group","format":"CSV","early_stop":true}
            """;

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    @Test(timeout = 15000)
    public void testPreviewLeavesGraphAndCheckpointForRealIncrementalRun() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = this.fileMapping(work, "sample,5");
        Path schema = Files.writeString(work.resolve("schema.groovy"),
                                        "throw new AssertionError('preview ran the schema script')");
        try (GraphFixture server = new GraphFixture(true)) {
            HugeGraphLoader preview = this.loader(server, mapping, "--dry-run", "true",
                                                  "--create-graph", "true", "--clear-all-data", "true",
                                                  "--schema", schema.toString(), "--incremental-mode", "true");
            Assert.assertTrue(loadAndClose(preview));
            Assert.assertEquals(1L, metrics(preview).vertexMetrics().get("person").parseSuccess());
            Assert.assertTrue(server.writes.isEmpty());
            Assert.assertEquals(Set.of("sentinel"), server.names);
            Assert.assertFalse(Files.exists(checkpoint(preview)));

            HugeGraphLoader real = this.loader(server, mapping, "--incremental-mode", "true");
            Assert.assertTrue(loadAndClose(real));
            Assert.assertTrue(server.writes.contains("/graph/vertices/batch"));
            Assert.assertEquals(Set.of("sentinel", "sample"), server.names);
            Assert.assertTrue(Files.exists(checkpoint(real)));
        }
    }

    @Test(timeout = 15000)
    public void testIncrementalPreviewPreservesExistingProgressAndReplay() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = this.fileMapping(work, "already,5\nsecond,6\nthird,7");
        try (GraphFixture server = new GraphFixture(true)) {
            server.names.add("already");
            Path saved = this.seedPartialCheckpoint(server, mapping);
            HugeGraphLoader preview = this.loader(server, mapping, "--dry-run", "true",
                                                  "--incremental-mode", "true");
            Path replay = replayFile(preview, "#### INSERT ERROR: prior error\nprior,10\n");
            byte[] priorProgress = Files.readAllBytes(saved);
            byte[] priorReplay = Files.readAllBytes(replay);
            List<Path> priorFiles;
            try (var paths = Files.walk(work)) {
                priorFiles = paths.sorted().toList();
            }

            Assert.assertTrue(loadAndClose(preview));
            Assert.assertEquals(2L, metrics(preview).readSuccess());
            Assert.assertEquals(2L, metrics(preview).vertexMetrics().get("person").parseSuccess());
            Assert.assertTrue(server.writes.isEmpty());
            Assert.assertArrayEquals(priorProgress, Files.readAllBytes(saved));
            Assert.assertArrayEquals(priorReplay, Files.readAllBytes(replay));
            try (var paths = Files.walk(work)) {
                Assert.assertEquals(priorFiles, paths.sorted().toList());
            }

            HugeGraphLoader real = this.loader(server, mapping, "--incremental-mode", "true");
            Assert.assertTrue(loadAndClose(real));
            Assert.assertEquals(List.of("second", "third"), server.inserted.stream().sorted().toList());
            Assert.assertEquals(Set.of("sentinel", "already", "second", "third"), server.names);
        }
    }

    @Test(timeout = 15000)
    public void testShortIdPreviewRequiresExplicitMappingWhenKeyExistsOnlyInScript() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = this.fileMapping(work, "sample,5");
        Path schema = Files.writeString(work.resolve("schema.groovy"),
                                        "throw new AssertionError('preview ran the schema script')");
        try (GraphFixture server = new GraphFixture(true, true)) {
            HugeGraphLoader implicit = this.loader(server, mapping, "--dry-run", "true",
                                                   "--short-id", "person:original_id:text",
                                                   "--schema", schema.toString());
            assertRejected(implicit, "Dry run with --short-id requires an explicit 'id' field");
            Assert.assertEquals(0L, metrics(implicit).readSuccess());

            ObjectMapper json = new ObjectMapper();
            JsonNode tree = json.readTree(mapping.toFile());
            ((ObjectNode) tree.at("/structs/0/vertices/0")).put("id", "name");
            Files.writeString(mapping, tree.toString());
            HugeGraphLoader explicit = this.loader(server, mapping, "--dry-run", "true",
                                                   "--short-id", "person:original_id:text",
                                                   "--schema", schema.toString());
            Assert.assertTrue(loadAndClose(explicit));
            Assert.assertEquals(1L, metrics(explicit).vertexMetrics().get("person").parseSuccess());
            Assert.assertTrue(server.writes.isEmpty());
            Assert.assertFalse(Files.exists(checkpoint(explicit)));

            HugeGraphLoader real = this.loader(server, mapping, "--short-id", "person:original_id:text");
            Assert.assertTrue(loadAndClose(real));
            Assert.assertEquals(List.of("sample"), server.inserted);
        }
    }

    @Test(timeout = 15000)
    public void testPreviewReportsReadAndParseErrorsWithoutChangingReplay() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = this.fileMapping(work, "extra,5,invalid\nbad,not-a-number");
        try (GraphFixture server = new GraphFixture(true)) {
            HugeGraphLoader preview = this.loader(server, mapping, "--dry-run", "true",
                                                  "--incremental-mode", "true",
                                                  "--max-read-errors", "5", "--max-parse-errors", "5");
            Path replay = replayFile(preview, "#### INSERT ERROR: prior error\nprior,10\n");
            String priorReplay = Files.readString(replay);

            Assert.assertFalse(loadAndClose(preview));
            Assert.assertEquals(1L, metrics(preview).readFailure());
            Assert.assertEquals(1L, metrics(preview).totalParseFailures());
            Assert.assertEquals(priorReplay, Files.readString(replay));
            Assert.assertFalse(Files.exists(checkpoint(preview)));
            Assert.assertTrue(server.writes.isEmpty());
        }
    }

    @Test(timeout = 15000)
    public void testMissingTargetInPreviewReportsExistingSchemaRequirement() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = this.fileMapping(work, "sample,5");
        try (GraphFixture server = new GraphFixture(false)) {
            HugeGraphLoader preview = this.loader(server, mapping, "--dry-run", "true", "--create-graph", "true");
            assertRejected(preview, "Dry run requires a readable target graph schema");
            Assert.assertTrue(server.writes.isEmpty());
            Assert.assertFalse(Files.exists(checkpoint(preview)));
        }
    }

    @Test(timeout = 15000)
    public void testPreviewRejectsLiveKafkaAndAllowsLocalKafkaReplay() throws Exception {
        Path work = this.temporary.newFolder().toPath();
        Path mapping = mapping(work, KAFKA_SOURCE);
        try (GraphFixture server = new GraphFixture(true)) {
            HugeGraphLoader live = this.loader(server, mapping, "--dry-run", "true");
            assertRejected(live, "Dry run does not support live Kafka input");

            HugeGraphLoader replay = this.loader(server, mapping, "--dry-run", "true", "--failure-mode", "true");
            Path failure = replayFile(replay, "#### INSERT ERROR: previous failure\nsample,5\n");
            String priorReplay = Files.readString(failure);
            Files.writeString(failure.resolveSibling("people.header"), "[\"name\",\"score\"]");
            Assert.assertTrue(loadAndClose(replay));
            Assert.assertEquals(1L, metrics(replay).vertexMetrics().get("person").parseSuccess());
            Assert.assertEquals(priorReplay, Files.readString(failure));
            Assert.assertTrue(server.writes.isEmpty());
            Assert.assertFalse(Files.exists(checkpoint(replay)));
        }
    }

    private HugeGraphLoader loader(GraphFixture server, Path mapping, String... extra) {
        List<String> args = new ArrayList<>(List.of("-f", mapping.toString(), "-g", "preview",
                                                   "-h", "127.0.0.1", "-p", String.valueOf(server.port()),
                                                   "--timeout", "2", "--batch-size", "1",
                                                   "--parser-threads", "1", "--batch-insert-threads", "1",
                                                   "--single-insert-threads", "1"));
        args.addAll(List.of(extra));
        LoadOptions options = LoadOptions.parseOptions(args.toArray(String[]::new));
        return new HugeGraphLoader(options, LoadMapping.of(options.file));
    }

    private static boolean loadAndClose(HugeGraphLoader loader) {
        try {
            return loader.load();
        } finally {
            loader.shutdown();
        }
    }

    private static void assertRejected(HugeGraphLoader loader, String message) {
        try {
            Assert.assertThrows(LoadException.class, loader::load,
                                failure -> Assert.assertTrue(failure.getMessage().contains(message)));
        } finally {
            Assert.assertThrows(LoadException.class, loader::shutdown);
        }
    }

    private Path fileMapping(Path directory, String rows) throws IOException {
        Path data = Files.writeString(directory.resolve("people.csv"), "name,score\n" + rows + "\n");
        String source = new ObjectMapper().createObjectNode()
                                          .put("type", "file").put("format", "CSV")
                                          .put("path", data.toString()).toString();
        return mapping(directory, source);
    }

    private static Path mapping(Path directory, String source) throws IOException {
        String configuration = """
                {"version":"2.0","structs":[
                  {"id":"people","input":%s,"vertices":[{"label":"person"}]}
                ]}
                """.formatted(source);
        return Files.writeString(directory.resolve("fixture.json"), configuration);
    }

    private static Path replayFile(HugeGraphLoader loader, String content) throws IOException {
        Path directory = Path.of(LoadUtil.getStructDirPrefix(loader.context().options()), "failure-data");
        Files.createDirectories(directory);
        return Files.writeString(directory.resolve("people.error"), content);
    }

    private static Path checkpoint(HugeGraphLoader loader) {
        return Path.of(LoadProgress.format(loader.context().options(), loader.context().timestamp()));
    }

    private Path seedPartialCheckpoint(GraphFixture server, Path mapping) throws IOException {
        HugeGraphLoader seed = this.loader(server, mapping, "--incremental-mode", "true");
        InputStruct struct = LoadMapping.of(seed.context().options().file).structs().get(0);
        try (InputReader scanner = InputReader.create(struct.input())) {
            List<InputReader> readers = scanner.split();
            Assert.assertEquals(1, readers.size());
            try (InputReader reader = readers.get(0)) {
                reader.init(seed.context(), struct);
                Assert.assertEquals("already", reader.next().values()[0]);
                reader.confirmOffset();
                seed.context().newProgress().write(seed.context());
                Path saved = Path.of(LoadProgress.format(seed.context().options(), "20000101-000000"));
                return Files.move(checkpoint(seed), saved);
            }
        } finally {
            seed.shutdown();
        }
    }

    private static LoadMetrics metrics(HugeGraphLoader loader) {
        return loader.context().summary().inputMetricsMap().get("people");
    }

    static final class GraphFixture implements AutoCloseable {

        private final HttpServer server;
        private final ObjectMapper json = new ObjectMapper();
        private final List<String> writes = Collections.synchronizedList(new ArrayList<>());
        final List<String> inserted = Collections.synchronizedList(new ArrayList<>());
        volatile Runnable beforeBatch = () -> { };
        private final Set<String> names = ConcurrentHashMap.newKeySet();
        private final boolean exists;
        private final boolean customizedId;
        private String mode = "\"NONE\"";

        GraphFixture(boolean exists) throws IOException {
            this(exists, false);
        }

        GraphFixture(boolean exists, boolean customizedId) throws IOException {
            this.exists = exists;
            this.customizedId = customizedId;
            this.names.add("sentinel");
            this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            this.server.createContext("/", this::handle);
            this.server.start();
        }

        int port() {
            return this.server.getAddress().getPort();
        }

        private void handle(HttpExchange exchange) throws IOException {
            String path = exchange.getRequestURI().getPath();
            String method = exchange.getRequestMethod();
            if (method.equals("GET")) {
                this.read(exchange, path);
                return;
            }
            if (path.endsWith("/mode") && method.equals("PUT")) {
                this.writes.add("/mode");
                this.mode = new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
                respond(exchange, 200, "{}");
            } else if (path.endsWith("/graph/vertices/batch") && method.equals("POST")) {
                this.writes.add("/graph/vertices/batch");
                this.beforeBatch.run();
                InputStream body = exchange.getRequestBody();
                boolean compressed = "gzip".equalsIgnoreCase(exchange.getRequestHeaders().getFirst("Content-Encoding"));
                try (InputStream input = compressed ? new GZIPInputStream(body) : body) {
                    List<String> ids = new ArrayList<>();
                    for (JsonNode vertex : this.json.readTree(input)) {
                        String name = vertex.get("properties").get("name").asText();
                        this.names.add(name);
                        this.inserted.add(name);
                        ids.add("1:" + name);
                    }
                    respond(exchange, 201, this.json.writeValueAsString(ids));
                }
            } else {
                this.writes.add(method + " " + path);
                respond(exchange, 404, "{}");
            }
        }

        private void read(HttpExchange exchange, String path) throws IOException {
            if (path.endsWith("/versions")) {
                respond(exchange, 200, """
                        {"versions":{"version":"v1","core":"1.8.0","gremlin":"3.8.1","api":"0.72.0.0"}}
                        """);
            } else if (path.endsWith("/mode/owners")) {
                respond(exchange, 404, """
                        {"exception":"jakarta.ws.rs.NotFoundException","message":"HTTP 404 Not Found"}
                        """);
            } else if (path.endsWith("/mode")) {
                respond(exchange, 200, "{\"mode\":" + this.mode + "}");
            } else if (!this.exists) {
                respond(exchange, 404, "{\"message\":\"fixture graph missing\"}");
            } else if (path.endsWith("/propertykeys")) {
                respond(exchange, 200, """
                        {"propertykeys":[{"id":2,"name":"name","data_type":"TEXT","cardinality":"SINGLE"},
                                         {"id":3,"name":"score","data_type":"INT","cardinality":"SINGLE"},
                                         {"id":4,"name":"original_id","data_type":"TEXT","cardinality":"SINGLE"}]}
                        """);
            } else if (this.customizedId && path.endsWith("/vertexlabels")) {
                respond(exchange, 200, """
                        {"vertexlabels":[{"id":1,"name":"person","id_strategy":"CUSTOMIZE_NUMBER",
                                          "properties":["name","score","original_id"],"primary_keys":[],
                                          "nullable_keys":["original_id"]}]}
                        """);
            } else if (path.endsWith("/vertexlabels")) {
                respond(exchange, 200, """
                        {"vertexlabels":[{"id":1,"name":"person","id_strategy":"PRIMARY_KEY",
                                          "properties":["name","score"],"primary_keys":["name"]}]}
                        """);
            } else if (path.endsWith("/edgelabels")) {
                respond(exchange, 200, "{\"edgelabels\":[]}");
            } else {
                respond(exchange, 404, "{}");
            }
        }

        private static void respond(HttpExchange exchange, int status, String body) throws IOException {
            byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, bytes.length);
            try (OutputStream output = exchange.getResponseBody()) {
                output.write(bytes);
            }
        }

        @Override
        public void close() {
            this.server.stop(0);
        }
    }
}
