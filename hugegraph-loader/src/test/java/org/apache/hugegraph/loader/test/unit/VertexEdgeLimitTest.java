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
import java.util.Arrays;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CyclicBarrier;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;

import org.apache.hugegraph.loader.builder.Record;
import org.apache.hugegraph.loader.builder.SchemaCache;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.filter.ElementParseGroup;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.LoadMapping;
import org.apache.hugegraph.loader.reader.line.Line;
import org.apache.hugegraph.loader.task.ParseTaskBuilder;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class VertexEdgeLimitTest {

    @Rule
    public final TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testCountsSharedAcrossParseTasksAndEndpointRoles() throws IOException {
        Path file = this.createMapping();
        LoadContext context = openContext(file, "2");
        try {
            List<InputStruct> inputs = LoadMapping.of(file.toString()).structs();
            Assert.assertEquals(List.of("a,b", "c,a"),
                                parse(context, inputs.get(0), "a,b", "c,a"));
            Assert.assertEquals(List.of("b,c"),
                                parse(context, inputs.get(1), "a,d", "d,a", "b,c"));
        } finally {
            context.close();
        }
    }

    @Test
    public void testRejectedEdgesDoNotCountAndSelfLoopCountsOnce() throws IOException {
        Path file = this.createMapping();
        LoadContext context = openContext(file, "2");
        try {
            InputStruct input = LoadMapping.of(file.toString()).structs().get(0);
            Assert.assertEquals(List.of("a,a", "a,b", "c,e", "f,d", "c,d"),
                                parse(context, input, "a,a", "a,b", "a,c", "d,a", "c,e",
                                      "f,d", "c,d", "d,c"));
        } finally {
            context.close();
        }
    }

    @Test
    public void testCountIsLocalToOneLoadAndDefaultLeavesEdgesUnfiltered() throws IOException {
        Path file = this.createMapping();
        InputStruct input = LoadMapping.of(file.toString()).structs().get(0);
        for (int i = 0; i < 2; i++) {
            LoadContext context = openContext(file, "1");
            try {
                Assert.assertEquals(List.of("a,b"), parse(context, input, "a,b", "a,c"));
                Assert.assertTrue(context.filterGroup().filter(new Vertex("person")));
            } finally {
                context.close();
            }
        }

        LoadContext unrestricted = openContext(file);
        try {
            Assert.assertEquals(List.of("a,b", "a,c"), parse(unrestricted, input, "a,b", "a,c"));
        } finally {
            unrestricted.close();
        }
    }

    @Test
    public void testConcurrentParseTasksAdmitExactlyTheLimit() throws Exception {
        Path file = this.createMapping();
        LoadContext context = openContext(file, "7");
        int workers = 8;
        ExecutorService executor = Executors.newFixedThreadPool(workers);
        try {
            InputStruct input = LoadMapping.of(file.toString()).structs().get(0);
            CyclicBarrier start = new CyclicBarrier(workers);
            List<Future<Integer>> futures = new ArrayList<>();
            for (int worker = 0; worker < workers; worker++) {
                String[] edges = new String[16];
                for (int i = 0; i < edges.length; i++) {
                    String other = worker + "-" + i;
                    edges[i] = worker % 2 == 0 ? "hub," + other : other + ",hub";
                }
                futures.add(executor.submit(() -> {
                    start.await(10, TimeUnit.SECONDS);
                    return parse(context, input, edges).size();
                }));
            }
            int admitted = 0;
            for (Future<Integer> result : futures) {
                admitted += result.get(10, TimeUnit.SECONDS);
            }
            Assert.assertEquals(7, admitted);
            Assert.assertEquals(7, context.summary().metrics(input).parseSuccess(input.edges().get(0)));
        } finally {
            executor.shutdownNow();
            context.close();
        }
    }

    @Test
    public void testEvictionResetsOnlyTheLeastRecentlyUsedCount() {
        LoadOptions options = new LoadOptions();
        options.vertexEdgeLimit = 1;
        ElementParseGroup filter = ElementParseGroup.create(options);
        Assert.assertTrue(filter.filter(loop(-1)));
        Assert.assertTrue(filter.filter(loop(-2)));
        for (int i = 0; i < 99_998; i++) {
            Assert.assertTrue(filter.filter(loop(i)));
        }
        Assert.assertFalse(filter.filter(loop(-1)));
        Assert.assertTrue(filter.filter(loop(99_998)));
        Assert.assertFalse(filter.filter(loop(-1)));
        Assert.assertTrue(filter.filter(loop(-2)));
    }

    @Test
    public void testRemappedLabelsHaveIndependentAllowances() throws IOException {
        Path file = this.createMapping("knows", "back", "links", "plain");
        LoadContext context = openContext(file, IdStrategy.CUSTOMIZE_STRING,
                                          "--vertex-edge-limit", "2", "--short-id",
                                          "person:original:text,device:original:text");
        try {
            List<InputStruct> inputs = LoadMapping.of(file.toString()).structs();
            Assert.assertEquals(List.of("shared,shared", "shared,aux"),
                                parse(context, inputs.get(0), "shared,shared", "shared,aux", "other,shared"));
            Assert.assertEquals(List.of("shared,fresh"),
                                parse(context, inputs.get(1), "shared,fresh"));
            Assert.assertEquals(List.of("fresh,shared"),
                                parse(context, inputs.get(2), "fresh,shared", "new,shared"));
            Assert.assertEquals(List.of("shared,third"),
                                parse(context, inputs.get(3), "shared,third"));

            Edge rejected = new Edge("links");
            rejected.sourceLabel("person");
            rejected.targetLabel("device");
            rejected.sourceId("shared");
            rejected.targetId("unused");
            Assert.assertFalse(context.filterGroup().filter(rejected));
            Assert.assertEquals("shared", rejected.sourceId());
            Assert.assertEquals("unused", rejected.targetId());
        } finally {
            context.close();
        }
    }

    @Test
    public void testNumericIdsShareAllowanceAcrossGraphAndCsvInputs() throws IOException {
        Path file = this.createMapping();
        LoadContext context = openContext(file, IdStrategy.CUSTOMIZE_NUMBER, "--vertex-edge-limit", "2");
        try {
            Edge fromGraph = JsonUtil.fromJson("{\"label\":\"knows\",\"outV\":7,\"inV\":8}", Edge.class);
            Assert.assertEquals(Integer.valueOf(7), fromGraph.sourceId());
            Assert.assertTrue(context.filterGroup().filter(fromGraph));
            InputStruct input = LoadMapping.of(file.toString()).structs().get(0);
            Assert.assertEquals(List.of("7,9"), parse(context, input, "7,9", "7,10", "11,7"));

            Edge mixedLoop = loop(12);
            mixedLoop.targetId(12L);
            Assert.assertTrue(context.filterGroup().filter(mixedLoop));
            Assert.assertEquals(List.of("12,13"), parse(context, input, "12,13", "14,12"));

            Edge textId = new Edge("knows");
            textId.sourceId("7");
            textId.targetId("8");
            Assert.assertTrue(context.filterGroup().filter(textId));
        } finally {
            context.close();
        }
    }

    @Test
    public void testGraphUuidAndTextWithSameSpellingHaveSeparateAllowances() throws IOException {
        Path file = this.folder.newFile("graph-mapping.json").toPath();
        Files.writeString(file, """
                                {"version":"2.0","structs":[
                                  {"id":"graph-input","input":{"type":"graph","graphspace":"space","graph":"graph"},
                                   "vertices":[{"label":"graph-vertex"}],
                                   "edges":[{"label":"graph-edge","source":["src"],"target":["dst"]}]}
                                ]}
                                """);
        LoadOptions options = LoadOptions.parseOptions(
                new String[]{"--file", file.toString(), "--test-mode", "true", "--vertex-edge-limit", "1"});
        VertexLabel uuid = new VertexLabel("uuid");
        uuid.idStrategy(IdStrategy.CUSTOMIZE_UUID);
        VertexLabel text = new VertexLabel("text");
        text.idStrategy(IdStrategy.CUSTOMIZE_STRING);
        LoadContext context = LoadContext.forOffline(options, new SchemaCache(List.of(), List.of(uuid, text), List.of()));
        try {
            LoadMapping mapping = LoadMapping.of(file.toString());
            context.summary().initMetrics(mapping);
            String commonId = "d5294f8f-7bde-4df1-bcce-a349695024ee";
            List<Line> lines = List.of(graphEdge("uuid-first", commonId, "uuid", "first", "text"),
                                       graphEdge("text-first", commonId, "text", "second", "text"),
                                       graphEdge("uuid-full", "third", "text", commonId, "uuid"),
                                       graphEdge("text-full", "fourth", "text", commonId, "text"));
            Assert.assertEquals(List.of("uuid-first", "text-first"),
                                parseLines(context, mapping.structs().get(0), lines));
        } finally {
            context.close();
        }
    }

    private static Line graphEdge(String row, String source, String sourceLabel, String target, String targetLabel) {
        Edge edge = JsonUtil.fromJson("""
                                     {"label":"knows","outV":"%s","outVLabel":"%s","inV":"%s","inVLabel":"%s"}
                                     """.formatted(source, sourceLabel, target, targetLabel), Edge.class);
        return new Line(row, new String[]{"fake"}, new Object[]{edge});
    }

    private Path createMapping(String... edgeLabels) throws IOException {
        Path file = this.folder.newFile("mapping.json").toPath();
        if (edgeLabels.length == 0) {
            edgeLabels = new String[]{"knows", "knows"};
        }
        List<String> inputs = new ArrayList<>();
        for (int i = 0; i < edgeLabels.length; i++) {
            inputs.add("""
                       {"id":"input-%d","input":{"type":"file","path":"data-%d.csv","format":"CSV",
                                                 "header":["src","dst"]},
                        "edges":[{"label":"%s","source":["src"],"target":["dst"]}]}
                       """.formatted(i, i, edgeLabels[i]));
        }
        Files.writeString(file, "{\"version\":\"2.0\",\"structs\":[" + String.join(",", inputs) + "]}");
        return file;
    }

    private static LoadContext openContext(Path file, String... limit) {
        String[] options = limit.length == 0 ? new String[0] : new String[]{"--vertex-edge-limit", limit[0]};
        return openContext(file, IdStrategy.CUSTOMIZE_STRING, options);
    }

    private static LoadContext openContext(Path file, IdStrategy strategy, String... options) {
        List<String> args = new ArrayList<>(List.of("--file", file.toString(), "--test-mode", "true"));
        args.addAll(List.of(options));
        LoadOptions loadOptions = LoadOptions.parseOptions(args.toArray(String[]::new));
        List<VertexLabel> vertices = List.of(new VertexLabel("person"), new VertexLabel("device"),
                                             new VertexLabel("ordinary"));
        vertices.forEach(vertex -> vertex.idStrategy(strategy));
        List<EdgeLabel> edges = List.of(edgeLabel("knows", "person", "person"),
                                       edgeLabel("back", "device", "person"),
                                       edgeLabel("links", "person", "device"),
                                       edgeLabel("plain", "ordinary", "ordinary"));
        LoadContext context = LoadContext.forOffline(loadOptions, new SchemaCache(List.of(), vertices, edges));
        context.summary().initMetrics(LoadMapping.of(file.toString()));
        return context;
    }

    private static EdgeLabel edgeLabel(String name, String source, String target) {
        EdgeLabel label = new EdgeLabel(name);
        label.links().add(Map.of(source, target));
        return label;
    }

    private static List<String> parse(LoadContext context, InputStruct input, String... edges) {
        List<Line> lines = Arrays.stream(edges)
                                .map(edge -> new Line(edge, new String[]{"src", "dst"},
                                                      edge.split(",")))
                                .toList();
        return parseLines(context, input, lines);
    }

    private static List<String> parseLines(LoadContext context, InputStruct input, List<Line> lines) {
        return new ParseTaskBuilder(context, input).build(lines).stream()
                                                  .flatMap(task -> task.get().stream())
                                                  .flatMap(List::stream)
                                                  .map(Record::rawLine).toList();
    }

    private static Edge loop(int id) {
        Edge edge = new Edge("knows");
        edge.sourceId(id);
        edge.targetId(id);
        return edge;
    }
}
