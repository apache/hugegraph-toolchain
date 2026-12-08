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
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ConcurrentLinkedQueue;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.zip.GZIPInputStream;

import org.apache.hugegraph.loader.HugeGraphLoader;
import org.apache.hugegraph.loader.builder.SchemaCache;
import org.apache.hugegraph.loader.builder.VertexBuilder;
import org.apache.hugegraph.loader.constant.LoaderStruct;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.filter.util.ShortIdConfig;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.LoadMapping;
import org.apache.hugegraph.loader.util.MappingUtil;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.schema.PropertyKey;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class VertexPrefilterTest {

    @Rule
    public final TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testSequentialAndParallelImportsKeepSameIdsInSeparateGraphs() throws Exception {
        try (GraphEndpoint endpoint = new GraphEndpoint()) {
            Path input = this.folder.newFile("vertices.csv").toPath();
            Files.writeString(input, "101,first\n101,duplicate\n102,second\n");
            this.load(endpoint, "seq-a", input);
            this.load(endpoint, "seq-b", input);

            ExecutorService imports = Executors.newFixedThreadPool(2);
            CountDownLatch start = new CountDownLatch(1);
            try {
                Future<?> left = imports.submit(() -> {
                    Assert.assertTrue(start.await(5, TimeUnit.SECONDS));
                    this.load(endpoint, "parallel-a", input);
                    return null;
                });
                Future<?> right = imports.submit(() -> {
                    Assert.assertTrue(start.await(5, TimeUnit.SECONDS));
                    this.load(endpoint, "parallel-b", input);
                    return null;
                });
                start.countDown();
                left.get(10, TimeUnit.SECONDS);
                right.get(10, TimeUnit.SECONDS);
            } finally {
                imports.shutdownNow();
            }

            for (String graph : List.of("seq-a", "seq-b", "parallel-a", "parallel-b")) {
                Assert.assertEquals(graph, List.of(101L, 102L), endpoint.ids(graph));
            }
        }
    }

    @Test
    public void testConcurrentReadersForOneImportAdmitEqualTextOnce() throws Exception {
        LoadContext context = this.context(true, label("person", IdStrategy.CUSTOMIZE_STRING));
        ExecutorService readers = Executors.newFixedThreadPool(4);
        CountDownLatch start = new CountDownLatch(1);
        try {
            List<Future<Integer>> writes = new ArrayList<>();
            for (int i = 0; i < 4; i++) {
                VertexBuilder builder = builder(context, "person", "id", false);
                writes.add(readers.submit(() -> {
                    Assert.assertTrue(start.await(5, TimeUnit.SECONDS));
                    return build(builder, new String(new char[]{'s', 'a', 'm', 'e'}), "same").size();
                }));
            }
            start.countDown();
            int accepted = 0;
            for (Future<Integer> write : writes) {
                accepted += write.get(5, TimeUnit.SECONDS);
            }
            Assert.assertEquals(1, accepted);
        } finally {
            readers.shutdownNow();
            context.close(false);
        }
    }

    @Test
    public void testClosingContextReleasesIdsAndExistingBuildersStillShareThem() throws IOException {
        VertexLabel label = label("person", IdStrategy.CUSTOMIZE_STRING);
        LoadContext context = this.context(true, label);
        LoadContext nextImport = this.context(true, label);
        try {
            VertexBuilder first = builder(context, "person", "id", false);
            VertexBuilder second = builder(context, "person", "id", false);
            Set<Object> tracked = context.prefilteredVertexIds("person");
            Assert.assertEquals(1, build(first, "before-close", "first").size());

            context.close(false);

            Assert.assertTrue(context.closed());
            Assert.assertNotSame(tracked, context.prefilteredVertexIds("person"));
            Assert.assertTrue(context.prefilteredVertexIds("person").isEmpty());
            Assert.assertTrue(build(second, "before-close", "duplicate").isEmpty());
            Assert.assertEquals(1, build(first, "direct-row", "first").size());
            Assert.assertTrue(build(second, "direct-row", "duplicate").isEmpty());
            Assert.assertEquals(1, build(builder(nextImport, "person", "id", false),
                                         "direct-row", "another import").size());
        } finally {
            context.close(false);
            nextImport.close(false);
        }
    }

    @Test
    public void testInvalidUnfoldedRowDoesNotReserveEarlierVertex() throws IOException {
        LoadContext context = this.context(true, label("person", IdStrategy.CUSTOMIZE_NUMBER));
        try {
            VertexBuilder builder = builder(context, "person", "id", true);
            Assert.assertThrows(IllegalArgumentException.class,
                                () -> build(builder, List.of("731", "not-a-number"), "invalid"));
            Assert.assertEquals(List.of(731L, 732L), ids(build(builder, List.of("731", "732"), "corrected")));
            Assert.assertTrue(build(builder, List.of("731", "732"), "duplicate").isEmpty());
        } finally {
            context.close(false);
        }
    }

    @Test
    public void testFailedFilterDoesNotReserveAnyVertexAndUsesOriginalId() throws IOException {
        LoadContext context = this.context(true, label("person", IdStrategy.CUSTOMIZE_NUMBER));
        try {
            VertexBuilder builder = builder(context, "person", "id", true);
            String[] names = {"id", "name"};
            Object[] values = {List.of("741", "742"), "same row"};
            Assert.assertThrows(IllegalArgumentException.class,
                                () -> builder.buildPrefiltered(names, values, size -> {}, vertex -> {
                                    if (vertex.id().equals(742L)) {
                                        throw new IllegalArgumentException("late filter failure");
                                    }
                                    vertex.id(1L);
                                    return true;
                                }));
            Assert.assertEquals(List.of(741L, 742L), ids(builder.build(names, values)));
            Assert.assertTrue(builder.build(names, values).isEmpty());

            List<Vertex> remapped = builder.buildPrefiltered(names, new Object[]{List.of("743"), "remapped"},
                                                             size -> {}, vertex -> {
                                                                 vertex.id(2L);
                                                                 return true;
                                                             });
            Assert.assertEquals(List.of(2L), ids(remapped));
            Assert.assertTrue(build(builder, List.of("743"), "duplicate").isEmpty());
        } finally {
            context.close(false);
        }
    }

    @Test
    public void testShortIdUsesOriginalTypedValueFromIdOrProperty() throws IOException {
        LoadOptions options = new LoadOptions();
        options.file = this.folder.newFile().getAbsolutePath();
        options.usePrefilter = true;
        ShortIdConfig config = new ShortIdConfig.ShortIdConfigConverter().convert("person:original:text");
        config.setPrimaryKeyField("name");
        options.shorterIDConfigs.add(config);
        LoadContext context = LoadContext.forOffline(options, new SchemaCache(List.of(new PropertyKey("name")),
                List.of(label("person", IdStrategy.CUSTOMIZE_NUMBER)), List.of()));
        try {
            VertexBuilder explicitId = builder(context, "person", "id", false);
            List<Vertex> converted = explicitId.buildPrefiltered(new String[]{"id", "name"},
                                                                 new Object[]{"source-id", "record"},
                                                                 size -> { }, context.filterGroup()::filter);
            Assert.assertEquals(1, converted.size());
            Assert.assertTrue(converted.get(0).id() instanceof Number);
            Assert.assertEquals("source-id", converted.get(0).property("original"));

            VertexBuilder propertyId = builder(context, "person", null, false);
            Assert.assertTrue(propertyId.buildPrefiltered(new String[]{"name"}, new Object[]{"source-id"},
                                                           size -> { }, context.filterGroup()::filter).isEmpty());
        } finally {
            context.close(false);
        }
    }

    @Test
    public void testPrimaryKeysAndIdentityPathsKeepTheirWireIds() throws IOException {
        VertexLabel primary = label("person", IdStrategy.PRIMARY_KEY);
        primary.primaryKeys(List.of("name"));
        LoadContext context = this.context(true, primary);
        try {
            VertexBuilder builder = builder(context, "person", null, false);
            String[] names = {"name"};
            Object[] values = {"marko"};
            Assert.assertNotNull(builder.buildIdentity(names, values).get(0).id());
            Assert.assertEquals(1, builder.build(names, values).size());
            Assert.assertTrue(builder.build(names, new Object[]{new String(new char[]{'m', 'a', 'r', 'k', 'o'})})
                                     .isEmpty());
            Assert.assertNull(builder.build(names, new Object[]{"vadas"}).get(0).id());
        } finally {
            context.close(false);
        }
    }

    @Test
    public void testDifferentLabelsAndDisabledPrefilterDoNotDropVertices() throws IOException {
        VertexLabel person = label("person", IdStrategy.CUSTOMIZE_STRING);
        VertexLabel item = label("item", IdStrategy.CUSTOMIZE_STRING);
        LoadContext enabled = this.context(true, person, item);
        LoadContext disabled = this.context(false, person);
        try {
            Assert.assertEquals(1, build(builder(enabled, "person", "id", false), "key", "a").size());
            Assert.assertEquals(1, build(builder(enabled, "item", "id", false), "key", "b").size());
            VertexBuilder plain = builder(disabled, "person", "id", false);
            Assert.assertEquals(1, build(plain, "key", "first").size());
            Assert.assertEquals(1, build(plain, "key", "second").size());

            VertexBuilder olap = builder(enabled, "person", LoaderStruct.OLAP_VERTEX_ID, false);
            String[] fields = {LoaderStruct.OLAP_VERTEX_ID, "name"};
            Assert.assertEquals(1, olap.build(fields, new Object[]{"key", "first"}).size());
            Assert.assertEquals(1, olap.build(fields, new Object[]{"key", "second"}).size());
        } finally {
            enabled.close(false);
            disabled.close(false);
        }
    }

    private void load(GraphEndpoint endpoint, String graph, Path input) throws IOException {
        LoadOptions options = new LoadOptions();
        options.file = this.folder.newFile(graph + ".json").getAbsolutePath();
        options.host = "127.0.0.1";
        options.port = endpoint.server.getAddress().getPort();
        options.graph = graph;
        options.usePrefilter = true;
        options.printProgress = false;
        LoadMapping mapping = MappingUtil.parse(JsonUtil.toJson(Map.of("vertices",
                List.of(Map.of("label", "person", "id", "id",
                               "input", Map.of("type", "file", "format", "CSV", "path", input.toString(),
                                               "header", List.of("id", "name"), "has_header", false))))));
        HugeGraphLoader loader = new HugeGraphLoader(options, mapping, false);
        try {
            Assert.assertTrue(graph, loader.load());
        } finally {
            loader.shutdown();
        }
    }

    private LoadContext context(boolean prefilter, VertexLabel... labels) throws IOException {
        LoadOptions options = new LoadOptions();
        options.file = this.folder.newFile().getAbsolutePath();
        options.usePrefilter = prefilter;
        return LoadContext.forOffline(options, new SchemaCache(List.of(new PropertyKey("name")),
                                                               List.of(labels), List.of()));
    }

    private static VertexBuilder builder(LoadContext context, String label, String field, boolean unfold) {
        Map<String, Object> input = Map.of("type", "file", "format", "JSON", "path", "fixture.json");
        Map<String, Object> mapping = new HashMap<>(Map.of("label", label, "unfold", unfold, "input", input));
        if (field != null) {
            mapping.put("id", field);
        }
        InputStruct struct = MappingUtil.parse(JsonUtil.toJson(Map.of("vertices", List.of(mapping)))).structs().get(0);
        return new VertexBuilder(context, struct, struct.vertices().get(0));
    }

    private static VertexLabel label(String name, IdStrategy strategy) {
        VertexLabel vertexLabel = new VertexLabel(name);
        vertexLabel.idStrategy(strategy);
        vertexLabel.properties().add("name");
        return vertexLabel;
    }

    private static List<Vertex> build(VertexBuilder builder, Object id, String name) {
        return builder.build(new String[]{"id", "name"}, new Object[]{id, name});
    }

    private static List<Object> ids(List<Vertex> vertices) {
        return vertices.stream().map(Vertex::id).toList();
    }

    private static class GraphEndpoint implements AutoCloseable {

        final HttpServer server;
        private final Map<String, ConcurrentLinkedQueue<Long>> byGraph = new ConcurrentHashMap<>();

        GraphEndpoint() throws IOException {
            this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            this.server.createContext("/", this::respond);
            this.server.start();
        }

        List<Long> ids(String graph) {
            ConcurrentLinkedQueue<Long> ids = this.byGraph.get(graph);
            return ids == null ? List.of() : List.copyOf(ids);
        }

        private void respond(HttpExchange exchange) throws IOException {
            String path = exchange.getRequestURI().getPath();
            String method = exchange.getRequestMethod();
            int status = 200;
            String response;
            if (path.equals("/versions")) {
                response = "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.74\"}}";
            } else if (path.endsWith("/mode/owners")) {
                status = 404;
                response = "{\"exception\":\"class jakarta.ws.rs.NotFoundException\"," +
                           "\"message\":\"HTTP 404 Not Found\"}";
            } else if (path.endsWith("/mode")) {
                response = method.equals("GET") ? "{\"mode\":\"LOADING\"}" : "{}";
            } else if (path.endsWith("/schema/propertykeys")) {
                response = "{\"propertykeys\":[{\"name\":\"name\"}]}";
            } else if (path.endsWith("/schema/vertexlabels")) {
                response = "{\"vertexlabels\":[{\"name\":\"person\",\"id_strategy\":\"CUSTOMIZE_NUMBER\"," +
                           "\"properties\":[\"name\"]}]}";
            } else if (path.endsWith("/schema/edgelabels")) {
                response = "{\"edgelabels\":[]}";
            } else if (path.endsWith("/graph/vertices/batch") && method.equals("POST")) {
                String graph = path.split("/")[4];
                boolean gzip = "gzip".equalsIgnoreCase(exchange.getRequestHeaders().getFirst("Content-Encoding"));
                try (InputStream in = gzip ? new GZIPInputStream(exchange.getRequestBody()) : exchange.getRequestBody()) {
                    Map[] vertices = JsonUtil.fromJson(new String(in.readAllBytes(), StandardCharsets.UTF_8),
                                                      Map[].class);
                    List<Long> ids = Arrays.stream(vertices).map(v -> ((Number) v.get("id")).longValue()).toList();
                    this.byGraph.computeIfAbsent(graph, key -> new ConcurrentLinkedQueue<>()).addAll(ids);
                    status = 201;
                    response = JsonUtil.toJson(ids);
                }
            } else {
                status = 404;
                response = "{}";
            }
            byte[] bytes = response.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().add("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, bytes.length);
            try (var out = exchange.getResponseBody()) {
                out.write(bytes);
            }
        }

        @Override
        public void close() {
            this.server.stop(0);
        }
    }
}
