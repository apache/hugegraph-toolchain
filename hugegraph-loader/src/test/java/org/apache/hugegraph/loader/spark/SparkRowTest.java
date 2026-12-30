/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.loader.spark;

import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;

import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.loader.builder.EdgeBuilder;
import org.apache.hugegraph.loader.builder.ElementBuilder;
import org.apache.hugegraph.loader.builder.SchemaCache;
import org.apache.hugegraph.loader.builder.VertexBuilder;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.EdgeMapping;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.VertexMapping;
import org.apache.hugegraph.loader.metrics.LoadDistributeMetrics;
import org.apache.hugegraph.loader.util.JsonUtil;
import org.apache.hugegraph.loader.util.MappingUtil;
import org.apache.hugegraph.structure.GraphElement;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.graph.BatchEdgeRequest;
import org.apache.hugegraph.structure.graph.BatchVertexRequest;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.PropertyKey;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.apache.spark.SparkConf;
import org.apache.spark.sql.Row;
import org.apache.spark.sql.RowFactory;
import org.apache.spark.util.LongAccumulator;
import org.junit.Assert;
import org.junit.Test;

public class SparkRowTest {

    @Test
    public void testCsvColumnsReachVertexBuilderWithoutResplitting() throws Exception {
        RecordingGraph graph = load("CSV", false, RowFactory.create("Alice, Inc", "Paris", ""));
        Assert.assertEquals(1, graph.writes);
        Assert.assertEquals(1, graph.vertexAdds);
        Assert.assertEquals(1L, graph.vertexInsertSuccess);
        Assert.assertEquals(0L, graph.edgeInsertSuccess);
        Vertex vertex = graph.vertices.get(0);
        Assert.assertEquals("Alice, Inc", vertex.id());
        Assert.assertEquals("Paris", vertex.properties().get("city"));
        Assert.assertFalse(vertex.properties().containsKey("note"));
    }

    @Test
    public void testCsvNullColumnPreservesOtherFields() throws Exception {
        RecordingGraph graph = load("CSV", false, RowFactory.create("Alice", null, "tail"));
        Assert.assertEquals(1L, graph.vertexInsertSuccess);
        Vertex vertex = graph.vertices.get(0);
        Assert.assertEquals("Alice", vertex.id());
        Assert.assertFalse(vertex.properties().containsKey("city"));
        Assert.assertEquals("tail", vertex.properties().get("note"));
    }

    @Test
    public void testDuplicatePrefilteredRowDoesNotSendEmptyBatch() throws Exception {
        Row row = RowFactory.create("Alice", "Paris", "");
        RecordingGraph graph = load("CSV", false, true, row, row);
        Assert.assertEquals(1, graph.writes);
        Assert.assertEquals(1L, graph.vertexInsertSuccess);
        Assert.assertEquals("Alice", graph.vertices.get(0).id());
    }

    @Test
    public void testDryRunParsesRowsWithoutGraphWrites() throws Exception {
        RecordingGraph graph = load("CSV", true, RowFactory.create("Alice, Inc", "Paris", ""));
        Assert.assertEquals(0, graph.writes);
        Assert.assertEquals(0L, graph.vertexInsertSuccess);
        Assert.assertEquals(0L, graph.edgeInsertSuccess);
    }

    @Test(expected = LoadException.class)
    public void testDryRunStillRejectsMismatchedColumns() throws Exception {
        load("CSV", true, RowFactory.create("Alice"));
    }

    @Test
    public void testTextUsesExistingLineParser() throws Exception {
        RecordingGraph graph = load("TEXT", false, RowFactory.create("Alice,Paris,"));
        Assert.assertEquals(1L, graph.vertexInsertSuccess);
        Assert.assertEquals("Alice", graph.vertices.get(0).id());
        Assert.assertEquals("Paris", graph.vertices.get(0).properties().get("city"));
    }

    @Test
    public void testInsertSuccessTracksAllFlushWritePathsAndElementCounts() throws Exception {
        String vertexAddMapping = "{\"vertices\":[{\"label\":\"person\",\"id\":\"name\","
                                  + "\"unfold\":true,\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                                  + "\"delimiter\":\",\",\"path\":\"persons.csv\","
                                  + "\"list_format\":{\"start_symbol\":\"\",\"end_symbol\":\"\","
                                  + "\"elem_delimiter\":\"|\"},"
                                  + "\"header\":[\"name\",\"city\",\"note\"]}}]}";
        RecordingGraph vertexAdd = loadMapping(vertexAddMapping, false, false, null,
                                               RowFactory.create("Alice|Bob", "Paris", ""));
        Assert.assertEquals(1, vertexAdd.vertexAdds);
        Assert.assertEquals(2L, vertexAdd.vertexInsertSuccess);
        Assert.assertEquals(0L, vertexAdd.edgeInsertSuccess);

        String vertexUpdateMapping = "{\"vertices\":[{\"label\":\"person\",\"id\":\"name\","
                                     + "\"update_strategies\":{\"city\":\"OVERRIDE\"},"
                                     + "\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                                     + "\"delimiter\":\",\",\"path\":\"persons.csv\","
                                     + "\"header\":[\"name\",\"city\",\"note\"]}}]}";
        RecordingGraph vertexUpdate = loadMapping(vertexUpdateMapping, false, false, null,
                                                  RowFactory.create("Alice", "Lyon", ""));
        Assert.assertEquals(1, vertexUpdate.vertexUpdates);
        Assert.assertEquals(0, vertexUpdate.vertexAdds);
        Assert.assertEquals(1L, vertexUpdate.vertexInsertSuccess);
        Assert.assertEquals(0L, vertexUpdate.edgeInsertSuccess);

        String edgeAddMapping = "{\"edges\":[{\"label\":\"knows\",\"source\":[\"source\"],"
                                + "\"target\":[\"target\"],\"unfold_target\":true,"
                                + "\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                                + "\"delimiter\":\",\",\"path\":\"edges.csv\","
                                + "\"list_format\":{\"start_symbol\":\"\",\"end_symbol\":\"\","
                                + "\"elem_delimiter\":\"|\"},"
                                + "\"header\":[\"source\",\"target\",\"note\"]}}]}";
        RecordingGraph edgeAdd = loadMapping(edgeAddMapping, false, false, null,
                                             RowFactory.create("Alice", "Bob|Carol", "friend"));
        Assert.assertEquals(1, edgeAdd.edgeAdds);
        Assert.assertEquals(0L, edgeAdd.vertexInsertSuccess);
        Assert.assertEquals(2L, edgeAdd.edgeInsertSuccess);

        String edgeUpdateMapping = "{\"edges\":[{\"label\":\"knows\",\"source\":[\"source\"],"
                                   + "\"target\":[\"target\"],"
                                   + "\"update_strategies\":{\"note\":\"OVERRIDE\"},"
                                   + "\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                                   + "\"delimiter\":\",\",\"path\":\"edges.csv\","
                                   + "\"header\":[\"source\",\"target\",\"note\"]}}]}";
        RecordingGraph edgeUpdate = loadMapping(edgeUpdateMapping, false, false, null,
                                                RowFactory.create("Alice", "Bob", "close"));
        Assert.assertEquals(1, edgeUpdate.edgeUpdates);
        Assert.assertEquals(0, edgeUpdate.edgeAdds);
        Assert.assertEquals(0L, edgeUpdate.vertexInsertSuccess);
        Assert.assertEquals(1L, edgeUpdate.edgeInsertSuccess);
    }

    @Test
    public void testEdgeInsertUsesCheckVertexOption() throws Exception {
        String mapping = "{\"edges\":[{\"label\":\"knows\",\"source\":[\"source\"],"
                         + "\"target\":[\"target\"],\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                         + "\"path\":\"edges.csv\",\"header\":[\"source\",\"target\",\"note\"]}}]}";
        Assert.assertFalse(new LoadOptions().checkVertex);
        for (boolean checkVertex : new boolean[]{false, true}) {
            LoadOptions options = new LoadOptions();
            options.checkVertex = checkVertex;
            RecordingGraph graph = loadMapping(mapping, options, null,
                                               RowFactory.create("Alice", "Bob", "friend"));
            Assert.assertEquals(1, graph.edgeAdds);
            Assert.assertEquals(checkVertex, graph.checkVertex);
        }
    }

    @Test
    public void testDryRunAndSkippedMappingsLeaveInsertSuccessAtZero() throws Exception {
        String edgeUpdateMapping = "{\"edges\":[{\"label\":\"knows\",\"source\":[\"source\"],"
                                   + "\"target\":[\"target\"],"
                                   + "\"update_strategies\":{\"note\":\"OVERRIDE\"},"
                                   + "\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                                   + "\"delimiter\":\",\",\"path\":\"edges.csv\","
                                   + "\"header\":[\"source\",\"target\",\"note\"]}}]}";
        RecordingGraph dryRunEdge = loadMapping(edgeUpdateMapping, true, false, null,
                                                RowFactory.create("Alice", "Bob", "close"));
        Assert.assertEquals(0, dryRunEdge.writes);
        Assert.assertEquals(0L, dryRunEdge.edgeInsertSuccess);

        String skippedMapping = "{\"vertices\":[{\"label\":\"person\",\"id\":\"name\","
                                + "\"skip\":true,\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                                + "\"delimiter\":\",\",\"path\":\"persons.csv\","
                                + "\"header\":[\"name\",\"city\",\"note\"]}}]}";
        RecordingGraph skipped = loadMapping(skippedMapping, false, false, null,
                                             RowFactory.create("Alice", "Paris", ""));
        Assert.assertEquals(0, skipped.writes);
        Assert.assertEquals(0L, skipped.vertexInsertSuccess);
    }

    @Test
    public void testFailedFlushDoesNotIncrementInsertSuccess() throws Exception {
        String[] mappings = new String[]{
            "{\"vertices\":[{\"label\":\"person\",\"id\":\"name\","
            + "\"input\":{\"type\":\"file\",\"format\":\"CSV\",\"delimiter\":\",\","
            + "\"path\":\"persons.csv\",\"header\":[\"name\",\"city\",\"note\"]}}]}",
            "{\"vertices\":[{\"label\":\"person\",\"id\":\"name\","
            + "\"update_strategies\":{\"city\":\"OVERRIDE\"},"
            + "\"input\":{\"type\":\"file\",\"format\":\"CSV\",\"delimiter\":\",\","
            + "\"path\":\"persons.csv\",\"header\":[\"name\",\"city\",\"note\"]}}]}",
            "{\"edges\":[{\"label\":\"knows\",\"source\":[\"source\"],\"target\":[\"target\"],"
            + "\"input\":{\"type\":\"file\",\"format\":\"CSV\",\"delimiter\":\",\","
            + "\"path\":\"edges.csv\",\"header\":[\"source\",\"target\",\"note\"]}}]}",
            "{\"edges\":[{\"label\":\"knows\",\"source\":[\"source\"],\"target\":[\"target\"],"
            + "\"update_strategies\":{\"note\":\"OVERRIDE\"},"
            + "\"input\":{\"type\":\"file\",\"format\":\"CSV\",\"delimiter\":\",\","
            + "\"path\":\"edges.csv\",\"header\":[\"source\",\"target\",\"note\"]}}]}"
        };
        Row[] rows = new Row[]{
            RowFactory.create("Alice", "Paris", ""),
            RowFactory.create("Alice", "Paris", ""),
            RowFactory.create("Alice", "Bob", "friend"),
            RowFactory.create("Alice", "Bob", "friend")
        };
        for (int i = 0; i < mappings.length; i++) {
            RecordingGraph graph = allocate(RecordingGraph.class);
            graph.failure = new IllegalStateException("simulated write failure");
            try {
                loadMapping(mappings[i], false, false, graph, rows[i]);
                Assert.fail("Expected simulated write failure");
            } catch (IllegalStateException expected) {
                Assert.assertEquals("simulated write failure", expected.getMessage());
            }
            Assert.assertEquals(0L, graph.vertexInsertSuccess);
            Assert.assertEquals(0L, graph.edgeInsertSuccess);
        }
    }

    @Test
    public void testCollectLoadMetricsAggregatesConcurrently() throws Exception {
        String mapping = "{\"version\":\"2.0\",\"structs\":[{\"id\":\"1\","
                         + "\"input\":{\"type\":\"file\",\"format\":\"CSV\","
                         + "\"path\":\"data.csv\",\"header\":[\"name\",\"friend\"]},"
                         + "\"vertices\":[{\"label\":\"person\",\"id\":\"name\"}],"
                         + "\"edges\":[{\"label\":\"knows\",\"source\":[\"name\"],"
                         + "\"target\":[\"friend\"]}]}]}";
        InputStruct struct = MappingUtil.parse(mapping).structs().get(0);
        int workers = 8;
        int roundsPerWorker = 200;
        ExecutorService pool = Executors.newFixedThreadPool(workers);
        try (SparkPartitionWriterTest.AccumulatorSparkContext sc =
                     SparkPartitionWriterTest.newAccumulatorContext()) {
            LongAccumulator total = sc.longAccumulator("totalInsertSuccess");
            CountDownLatch ready = new CountDownLatch(workers);
            CountDownLatch start = new CountDownLatch(1);
            List<Future<?>> futures = new ArrayList<>(workers);
            for (int w = 0; w < workers; w++) {
                LoadDistributeMetrics metrics = new LoadDistributeMetrics(struct);
                metrics.init(sc);
                metrics.plusDisVertexInsertSuccess(struct.vertices().get(0), 2L);
                metrics.plusDisEdgeInsertSuccess(struct.edges().get(0), 3L);
                futures.add(pool.submit(() -> {
                    ready.countDown();
                    try {
                        start.await();
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        throw new AssertionError(e);
                    }
                    for (int r = 0; r < roundsPerWorker; r++) {
                        HugeGraphSparkLoader.collectLoadMetrics(metrics, total);
                    }
                }));
            }
            ready.await();
            start.countDown();
            for (Future<?> future : futures) {
                future.get();
            }
            Assert.assertEquals(Long.valueOf((long) workers * roundsPerWorker * 5L),
                                total.value());
        } finally {
            pool.shutdownNow();
        }
    }

    @Test
    public void testStandaloneClusterRejectedWithoutStartingSpark() {
        SparkConf conf = new SparkConf(false).setMaster("spark://example:7077");
        conf.set("spark.submit.deployMode", "client");
        HugeGraphSparkLoader.checkDeployment(conf);
        conf.set("spark.submit.deployMode", "cluster");
        try {
            HugeGraphSparkLoader.checkDeployment(conf);
            Assert.fail("Expected unsupported standalone cluster deployment");
        } catch (LoadException expected) {
            Assert.assertTrue(expected.getMessage().contains("Standalone cluster"));
        }
    }

    @Test
    public void testInvalidHeadersRejectedBeforeSparkOrPartitionsStart() throws Exception {
        String oldMaster = System.getProperty("spark.master");
        String oldDeployMode = System.getProperty("spark.submit.deployMode");
        System.setProperty("spark.master", "invalid-header-preflight-master");
        System.setProperty("spark.submit.deployMode", "client");
        try {
            for (String type : Arrays.asList("file", "hdfs")) {
                for (String format : Arrays.asList("CSV", "TEXT")) {
                    assertHeaderRejectedBeforeInitialization(type, format, "\"header\":null");
                    assertHeaderRejectedBeforeInitialization(type, format, "\"has_header\":false");
                    assertHeaderRejectedBeforeInitialization(type, format,
                                                             "\"header\":[\"name\"],\"has_header\":true");
                }
            }
        } finally {
            restoreProperty("spark.master", oldMaster);
            restoreProperty("spark.submit.deployMode", oldDeployMode);
        }
    }

    @Test
    public void testHeaderlessMappingsAndJsonRemainSupported() {
        for (String type : Arrays.asList("file", "hdfs")) {
            for (String format : Arrays.asList("CSV", "TEXT")) {
                for (String header : Arrays.asList("\"header\":[\"name\"]",
                                                   "\"header\":[\"name\"],\"has_header\":false")) {
                    HugeGraphSparkLoader.checkHeaders(MappingUtil.parse(
                            "{\"vertices\":[" + headerMapping(type, format, header) + "]}").structs());
                }
            }
            HugeGraphSparkLoader.checkHeaders(MappingUtil.parse(
                    "{\"vertices\":[" + headerMapping(type, "JSON", "\"header\":null") + "]}").structs());
        }
    }

    @Test
    public void testHdfsPreflightDoesNotExposeConfiguredUri() {
        String secret = "fixture-uri-marker";
        String mapping = "{\"version\":\"2.0\",\"structs\":[{\"id\":\"spark-input\",\"input\":{" +
                         "\"type\":\"hdfs\",\"format\":\"CSV\",\"charset\":\"GBK\"," +
                         "\"path\":\"hdfs://fixture-user:" + secret + "@spark-source.invalid:9000/people.csv\"}}]}";
        try {
            HugeGraphSparkLoader.checkHeaders(MappingUtil.parse(mapping).structs());
            Assert.fail("Expected the unsupported charset to fail preflight");
        } catch (LoadException e) {
            Assert.assertTrue(e.getMessage().contains("requires UTF-8 charset"));
            Assert.assertTrue(e.getMessage().contains("spark-input"));
            Assert.assertTrue(e.getMessage().contains("spark-source.invalid:9000"));
            Assert.assertFalse(e.getMessage().contains(secret));
        }
    }

    @Test
    public void testFileCharsetPreflightBeforeSparkStarts() throws Exception {
        String oldMaster = System.getProperty("spark.master");
        String oldDeployMode = System.getProperty("spark.submit.deployMode");
        System.setProperty("spark.master", "invalid-charset-preflight-master");
        System.setProperty("spark.submit.deployMode", "client");
        try {
            for (String type : Arrays.asList("file", "hdfs")) {
                for (String format : Arrays.asList("CSV", "JSON", "TEXT")) {
                    for (String charset : Arrays.asList("UTF-8", "utf8")) {
                        HugeGraphSparkLoader.checkHeaders(MappingUtil.parse(
                                "{\"vertices\":[" + headerMapping(type, format,
                                        "\"header\":[\"name\"],\"charset\":\"" + charset + "\"") +
                                "]}").structs());
                    }
                    for (String charset : Arrays.asList("GBK", "UTF-16")) {
                        String options = "\"header\":[\"name\"],\"charset\":\"" + charset + "\"";
                        assertHeaderRejectedBeforeInitialization(type, format, options);
                        try {
                            HugeGraphSparkLoader.checkHeaders(MappingUtil.parse(
                                    "{\"vertices\":[" + headerMapping(type, format, options) +
                                    "]}").structs());
                            Assert.fail("Expected non-UTF-8 input rejection");
                        } catch (LoadException expected) {
                            Assert.assertTrue(expected.getMessage().contains("requires UTF-8 charset"));
                            assertPreflightSource(expected, type, format, 1);
                        }
                    }
                }
            }
        } finally {
            restoreProperty("spark.master", oldMaster);
            restoreProperty("spark.submit.deployMode", oldDeployMode);
        }
    }

    @Test
    public void testUnsupportedResumeModesRejectedBeforeMappingOrSpark() throws Exception {
        HugeGraphSparkLoader.checkLoadOptions(new LoadOptions());
        for (String mode : Arrays.asList("incrementalMode", "failureMode")) {
            LoadOptions options = new LoadOptions();
            set(options, mode, true);
            HugeGraphSparkLoader loader = allocate(HugeGraphSparkLoader.class);
            set(loader, "loadOptions", options);
            // No mapping or executor is configured: load() must reject the option first.
            try {
                loader.load();
                Assert.fail("Expected unsupported Spark resume mode rejection");
            } catch (LoadException expected) {
                Assert.assertTrue(expected.getMessage().contains("--incremental-mode"));
                Assert.assertTrue(expected.getMessage().contains("--failure-mode"));
            }
        }
    }

    private static void assertHeaderRejectedBeforeInitialization(String type, String format,
                                                                 String header) throws Exception {
        // The valid first mapping must not submit any partition before the second is checked.
        String first = headerMapping("file", "CSV", "\"header\":[\"name\"]")
                       .replace("\"path\":\"", "\"path\":\"first-");
        String mapping = "{\"vertices\":[" + first +
                         "," + headerMapping(type, format, header) + "]}";
        Path file = Files.createTempFile("spark-header-preflight-", ".json");
        try {
            // HDFS mapping validation only needs an existing core-site file here.
            mapping = mapping.replace("\"core-site-fixture\"", JsonUtil.toJson(file.toString()));
            Files.write(file, mapping.getBytes(StandardCharsets.UTF_8));
            LoadOptions options = new LoadOptions();
            options.file = file.toString();
            // Real load() must reject headers before the invalid master can initialize Spark.
            // A null executor also prevents partition submission and executor-side client setup.
            HugeGraphSparkLoader loader = allocate(HugeGraphSparkLoader.class);
            set(loader, "loadOptions", options);
            try {
                loader.load();
                Assert.fail("Expected Spark header validation failure");
            } catch (LoadException expected) {
                Assert.assertTrue(expected.getMessage().contains("Spark " + format + " input"));
                assertPreflightSource(expected, type, format, 2);
                Assert.assertTrue(expected.getMessage().contains("docs/spark-java17.md"));
            }
        } finally {
            Files.deleteIfExists(file);
        }
    }

    private static String headerMapping(String type, String format, String header) {
        return "{\"label\":\"person\",\"id\":\"name\",\"input\":{\"type\":\"" + type + "\"," +
               ("hdfs".equals(type) ? "\"core_site_path\":\"core-site-fixture\"," : "") +
               "\"format\":\"" + format + "\",\"path\":\"" + type + "-" + format + "-" +
               header.contains("true") + "-" + header.contains("null") + ".data\"," + header + "}}";
    }

    private static void assertPreflightSource(LoadException failure, String type, String format, int inputId) {
        String message = failure.getMessage();
        String fixturePath = type + "-" + format;
        Assert.assertTrue(message.contains("id=" + inputId + ","));
        if ("hdfs".equals(type)) {
            Assert.assertTrue(message.contains("HDFS(endpoint=unavailable)"));
            Assert.assertFalse(message.contains(fixturePath));
        } else {
            Assert.assertTrue(message.contains(fixturePath));
        }
    }

    private static void restoreProperty(String name, String value) {
        if (value == null) {
            System.clearProperty(name);
        } else {
            System.setProperty(name, value);
        }
    }

    private static RecordingGraph load(String format, boolean dryRun, Row row) throws Exception {
        return load(format, dryRun, false, row);
    }

    private static RecordingGraph load(String format, boolean dryRun, boolean prefilter,
                                       Row... rows) throws Exception {
        String mapping = "{\"vertices\":[{\"label\":\"person\",\"id\":\"name\","
                         + "\"input\":{\"type\":\"file\",\"format\":\"" + format + "\","
                         + "\"delimiter\":\",\",\"path\":\"persons.csv\","
                         + "\"header\":[\"name\",\"city\",\"note\"]}}]}";
        return loadMapping(mapping, dryRun, prefilter, null, rows);
    }

    private static RecordingGraph loadMapping(String mapping, boolean dryRun, boolean prefilter,
                                              RecordingGraph providedGraph,
                                              Row... rows) throws Exception {
        LoadOptions options = new LoadOptions();
        options.dryRun = dryRun;
        options.usePrefilter = prefilter;
        return loadMapping(mapping, options, providedGraph, rows);
    }

    private static RecordingGraph loadMapping(String mapping, LoadOptions options,
                                              RecordingGraph providedGraph,
                                              Row... rows) throws Exception {
        InputStruct struct = MappingUtil.parse(mapping).structs().get(0);
        struct.check();
        try (SparkPartitionWriterTest.AccumulatorSparkContext sc =
                     SparkPartitionWriterTest.newAccumulatorContext()) {
            LoadDistributeMetrics metrics = new LoadDistributeMetrics(struct);
            metrics.init(sc);
            HugeGraphSparkLoader.PartitionWriter writer =
                    new HugeGraphSparkLoader.PartitionWriter(options, struct, metrics);
            options = JsonUtil.fromJson(writer.optionsJson, LoadOptions.class);
            struct = JsonUtil.fromJson(writer.structJson, InputStruct.class);

            VertexLabel label = new VertexLabel("person");
            label.idStrategy(IdStrategy.CUSTOMIZE_STRING);
            label.properties().addAll(Arrays.asList("name", "city", "note"));
            label.nullableKeys().addAll(Arrays.asList("city", "note"));
            EdgeLabel edgeLabel = new EdgeLabel("knows");
            edgeLabel.links().add(Collections.singletonMap("person", "person"));
            edgeLabel.properties().add("note");
            edgeLabel.nullableKeys().add("note");
            SchemaCache cache = new SchemaCache(Arrays.asList(new PropertyKey("name"),
                                                              new PropertyKey("city"),
                                                              new PropertyKey("note")),
                                                Collections.singletonList(label),
                                                Collections.singletonList(edgeLabel));
            // Use the existing allocation fixture pattern; no network client is constructed.
            RecordingGraph graph = providedGraph != null ?
                                   providedGraph : allocate(RecordingGraph.class);
            HugeClient client = allocate(HugeClient.class);
            set(client, "graph", graph);
            LoadContext context = allocate(LoadContext.class);
            set(context, "options", options);
            set(context, "schemaCache", cache);
            set(context, "client", client);
            if (options.usePrefilter) {
                set(context, "prefilteredVertexIds", new ConcurrentHashMap<>());
            }
            Map<ElementBuilder, List<GraphElement>> builders = new HashMap<>();
            for (VertexMapping vertexMapping : struct.vertices()) {
                builders.put(new VertexBuilder(context, struct, vertexMapping), new ArrayList<>());
            }
            for (EdgeMapping edgeMapping : struct.edges()) {
                builders.put(new EdgeBuilder(context, struct, edgeMapping), new ArrayList<>());
            }
            try {
                for (Row row : rows) {
                    HugeGraphSparkLoader.loadRow(struct, row, context, builders,
                                                 options.checkVertex, writer.loadMetrics);
                    for (List<GraphElement> elements : builders.values()) {
                        Assert.assertTrue(elements.isEmpty());
                    }
                }
            } finally {
                graph.vertexInsertSuccess = writer.loadMetrics.readVertexInsertSuccess();
                graph.edgeInsertSuccess = writer.loadMetrics.readEdgeInsertSuccess();
            }
            return graph;
        }
    }

    private static <T> T allocate(Class<T> type) throws Exception {
        Class<?> unsafeClass = Class.forName("sun.misc.Unsafe");
        Field field = unsafeClass.getDeclaredField("theUnsafe");
        field.setAccessible(true);
        return type.cast(unsafeClass.getMethod("allocateInstance", Class.class)
                                    .invoke(field.get(null), type));
    }

    private static void set(Object target, String name, Object value) throws Exception {
        Field field = target.getClass().getDeclaredField(name);
        field.setAccessible(true);
        field.set(target, value);
    }

    private static class RecordingGraph extends GraphManager {

        private int writes;
        private int vertexAdds;
        private int edgeAdds;
        private int vertexUpdates;
        private int edgeUpdates;
        private long vertexInsertSuccess;
        private long edgeInsertSuccess;
        private boolean checkVertex;
        private RuntimeException failure;
        private List<Vertex> vertices;

        private RecordingGraph() {
            super(null, null, "fixture");
        }

        @Override
        public List<Vertex> addVertices(List<Vertex> values) {
            if (this.failure != null) {
                throw this.failure;
            }
            this.writes++;
            this.vertexAdds++;
            this.vertices = new ArrayList<>(values);
            return values;
        }

        @Override
        public List<Edge> addEdges(List<Edge> values, boolean checkVertex) {
            if (this.failure != null) {
                throw this.failure;
            }
            this.writes++;
            this.edgeAdds++;
            this.checkVertex = checkVertex;
            return values;
        }

        @Override
        public List<Vertex> updateVertices(BatchVertexRequest request) {
            if (this.failure != null) {
                throw this.failure;
            }
            this.writes++;
            this.vertexUpdates++;
            return Collections.emptyList();
        }

        @Override
        public List<Edge> updateEdges(BatchEdgeRequest request) {
            if (this.failure != null) {
                throw this.failure;
            }
            this.writes++;
            this.edgeUpdates++;
            return Collections.emptyList();
        }
    }
}
