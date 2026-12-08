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
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;

import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.loader.builder.SchemaCache;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.reader.InputReader;
import org.apache.hugegraph.loader.source.graph.GraphSource;
import org.apache.hugegraph.loader.source.graph.GraphSource.SelectedLabelDes;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.After;
import org.junit.Assert;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class GraphReaderTest {

    private static final String GRAPH_PATH = "/graphspaces/DEFAULT/graphs/source/graph/";

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    private HttpServer server;
    private final Map<String, List<?>> pages = new HashMap<>();
    private final Map<String, Integer> requests = new ConcurrentHashMap<>();

    @Before
    public void setup() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/versions", exchange ->
                reply(exchange, 200, "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.74\"}}"));
        this.server.createContext(GRAPH_PATH, this::servePage);
    }

    @After
    public void teardown() {
        if (this.server != null) {
            this.server.stop(0);
        }
    }

    @Test
    public void testReadEdgesAfterConsecutiveEmptyVertexLabels() throws Exception {
        this.pages.put("vertices/empty_one/0", List.of());
        this.pages.put("vertices/empty_two/0", List.of());
        this.pages.put("edges/knows/0", List.of(edge()));

        Assert.assertEquals(List.of("e1"),
                            this.readIds(List.of("empty_one", "empty_two"), List.of("knows")));
        this.assertReadEveryPageOnce();
    }

    @Test
    public void testReadFullAndShortPagesAcrossEmptyLabels() throws Exception {
        this.pages.put("vertices/person/0", List.of(vertex("v1"), vertex("v2")));
        this.pages.put("vertices/person/2", List.of(vertex("v3")));
        this.pages.put("vertices/empty_vertex/0", List.of());
        this.pages.put("edges/empty_first/0", List.of());
        this.pages.put("edges/empty_second/0", List.of());
        this.pages.put("edges/knows/0", List.of(edge()));

        Assert.assertEquals(List.of("v1", "v2", "v3", "e1"),
                            this.readIds(List.of("empty_vertex", "person"),
                                         List.of("empty_first", "empty_second", "knows")));
        this.assertReadEveryPageOnce();
    }

    private List<String> readIds(List<String> vertexLabels, List<String> edgeLabels) throws Exception {
        this.server.start();
        String url = "http://127.0.0.1:" + this.server.getAddress().getPort();
        GraphSource source = new GraphSource() {
            @Override
            public HugeClient createHugeClient() {
                return HugeClient.builder(url, "source").configTimeout(5).build();
            }
        };
        source.setGraphSpace("DEFAULT");
        source.setGraph("source");
        source.setBatchSize(2);
        source.setSelectedVertices(selectedLabels(vertexLabels));
        source.setSelectedEdges(selectedLabels(edgeLabels));

        LoadOptions options = new LoadOptions();
        options.file = this.folder.newFile("mapping.json").getAbsolutePath();
        LoadContext context = LoadContext.forOffline(options, new SchemaCache(List.of(), List.of(), List.of()));
        InputStruct struct = new InputStruct(null, null);
        struct.id("graph-source");
        struct.input(source);

        List<String> ids = new ArrayList<>();
        try (InputReader reader = InputReader.create(source)) {
            reader.init(context, struct);
            while (reader.hasNext()) {
                Assert.assertTrue(reader.hasNext());
                Object element = reader.next().values()[0];
                ids.add(element instanceof Vertex ? ((Vertex) element).id().toString() :
                        ((Edge) element).id());
            }
            Assert.assertFalse("Reader returned data after EOF", reader.hasNext());
        } finally {
            context.close(false);
        }
        return ids;
    }

    private void assertReadEveryPageOnce() {
        Assert.assertEquals(this.pages.keySet(), this.requests.keySet());
        Assert.assertTrue(this.requests.values().stream().allMatch(count -> count == 1));
    }

    private void servePage(HttpExchange exchange) throws IOException {
        String kind = exchange.getRequestURI().getPath().substring(GRAPH_PATH.length());
        Map<String, String> query = new HashMap<>();
        for (String parameter : exchange.getRequestURI().getQuery().split("&")) {
            String[] pair = parameter.split("=", 2);
            query.put(pair[0], pair[1]);
        }
        String page = kind + "/" + query.get("label") + "/" + query.get("offset");
        this.requests.merge(page, 1, Integer::sum);
        List<?> elements = this.pages.get(page);
        if (elements == null || !"2".equals(query.get("limit"))) {
            reply(exchange, 400, "{\"message\":\"Unexpected graph page\"}");
            return;
        }
        reply(exchange, 200, JsonUtil.toJson(Map.of(kind, elements)));
    }

    private static void reply(HttpExchange exchange, int status, String body) throws IOException {
        byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.sendResponseHeaders(status, bytes.length);
        try (OutputStream output = exchange.getResponseBody()) {
            output.write(bytes);
        }
    }

    private static List<SelectedLabelDes> selectedLabels(List<String> labelNames) {
        return labelNames.stream().map(name -> {
            SelectedLabelDes label = new SelectedLabelDes();
            label.setLabel(name);
            return label;
        }).toList();
    }

    private static Vertex vertex(String id) {
        Vertex vertex = new Vertex("person");
        vertex.id(id);
        return vertex;
    }

    private static Edge edge() {
        Edge edge = new Edge("knows");
        edge.id("e1");
        edge.sourceId("v1");
        edge.sourceLabel("person");
        edge.targetId("v2");
        edge.targetLabel("person");
        return edge;
    }
}
