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

import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.Iterator;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.zip.GZIPInputStream;

import org.apache.hugegraph.base.ToolClient;
import org.apache.hugegraph.cmd.HugeGraphCommand;
import org.apache.hugegraph.cmd.SubCommands;
import org.apache.hugegraph.manager.RestoreManager;
import org.apache.hugegraph.structure.constant.GraphMode;
import org.apache.hugegraph.structure.constant.HugeType;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class RestoreOrderTest {

    private static final ObjectMapper JSON = new ObjectMapper();
    private static final String PHONE_KEY = "手机号";
    private static final String PROPERTY_KEYS_JSON =
            "{\"propertykeys\":[{\"id\":1,\"name\":\"" + PHONE_KEY + "\"," +
            "\"data_type\":\"TEXT\",\"cardinality\":\"SINGLE\"," +
            "\"aggregate_type\":\"NONE\",\"write_type\":\"OLTP\"}]}";
    private static final String VERTEX_LABELS_JSON =
            "{\"vertexlabels\":[{\"id\":1,\"name\":\"person\"," +
            "\"id_strategy\":\"PRIMARY_KEY\",\"primary_keys\":[\"" + PHONE_KEY + "\"]," +
            "\"properties\":[\"" + PHONE_KEY + "\"],\"nullable_keys\":[]," +
            "\"enable_label_index\":true,\"ttl\":0}]}";
    private static final String EDGE_LABELS_JSON =
            "{\"edgelabels\":[{\"id\":1,\"name\":\"knows\"," +
            "\"edgelabel_type\":\"NORMAL\",\"frequency\":\"SINGLE\"," +
            "\"links\":[{\"person\":\"person\"}]," +
            "\"properties\":[\"" + PHONE_KEY + "\"],\"sort_keys\":[]," +
            "\"nullable_keys\":[],\"enable_label_index\":true,\"ttl\":0}]}";
    private static final String INDEX_LABELS_JSON =
            "{\"indexlabels\":[{\"id\":1,\"name\":\"knowsByPhone\"," +
            "\"base_type\":\"EDGE_LABEL\",\"base_value\":\"knows\"," +
            "\"index_type\":\"SECONDARY\",\"fields\":[\"" + PHONE_KEY + "\"]}]}";
    private static final String VERTICES_JSON =
            "{\"vertices\":[{\"id\":\"1:13800138000\",\"label\":\"person\"," +
            "\"type\":\"vertex\",\"properties\":{\"" + PHONE_KEY + "\":\"13800138000\"}}," +
            "{\"id\":\"1:13900139000\",\"label\":\"person\"," +
            "\"type\":\"vertex\",\"properties\":{\"" + PHONE_KEY + "\":\"13900139000\"}}]}";
    private static final String EDGES_JSON =
            "{\"edges\":[{\"id\":\"S1:13800138000>1>>S1:13900139000\",\"label\":\"knows\"," +
            "\"type\":\"edge\",\"outV\":\"1:13800138000\",\"outVLabel\":\"person\"," +
            "\"inV\":\"1:13900139000\",\"inVLabel\":\"person\"," +
            "\"properties\":{\"" + PHONE_KEY + "\":\"13800138000\"}}]}";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private HttpServer server;
    private final List<HugeType> restoreOrder = new CopyOnWriteArrayList<>();
    private final Set<String> createdPropertyKeys = ConcurrentHashMap.newKeySet();
    private final Map<String, Long> createdVertexLabels = new ConcurrentHashMap<>();
    private final Set<String> createdEdgeLabels = ConcurrentHashMap.newKeySet();
    private final Set<String> createdIndexLabels = ConcurrentHashMap.newKeySet();
    private final List<JsonNode> createdEdges = new CopyOnWriteArrayList<>();
    private volatile String targetMode = "RESTORING";

    @Before
    public void setup() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", this::handle);
        this.server.start();
    }

    @After
    public void teardown() {
        this.server.stop(0);
    }

    @Test
    public void testRestoreAllTypesReversedOrder() throws IOException {
        File backup = this.writeFullBackup();
        File logs = this.temporary.newFolder("logs");

        HugeGraphCommand.main(new String[]{
                "--throw-mode", "true", "--url", this.url(), "--graph", "target",
                "restore", "--huge-types", "edge,vertex,index_label,edge_label,vertex_label,property_key",
                "--directory", backup.getAbsolutePath(), "--log", logs.getAbsolutePath(),
                "--thread-num", "2", "--retry", "1"});

        Assert.assertEquals(List.of(HugeType.PROPERTY_KEY, HugeType.VERTEX_LABEL,
                                    HugeType.EDGE_LABEL, HugeType.INDEX_LABEL,
                                    HugeType.VERTEX, HugeType.EDGE),
                            this.restoreOrder);
        Assert.assertEquals(1, this.createdEdges.size());
        JsonNode edge = this.createdEdges.get(0);
        Assert.assertEquals("10:13800138000", edge.get("outV").asText());
        Assert.assertEquals("10:13900139000", edge.get("inV").asText());
    }

    @Test
    public void testRestoreDeduplicatesTypesAndPreservesCallerList() throws IOException {
        File backup = this.temporary.newFolder("subset-backup");
        Files.writeString(new File(backup, "propertykeys").toPath(), PROPERTY_KEYS_JSON);
        Files.writeString(new File(backup, "vertexlabels").toPath(), VERTEX_LABELS_JSON);

        List<HugeType> types = List.of(HugeType.VERTEX_LABEL, HugeType.PROPERTY_KEY, HugeType.VERTEX_LABEL);
        RestoreManager manager = this.restoreManager(backup);
        try {
            manager.restore(types);
        } finally {
            manager.close();
        }

        Assert.assertEquals(List.of(HugeType.PROPERTY_KEY, HugeType.VERTEX_LABEL), this.restoreOrder);
        Assert.assertEquals(List.of(HugeType.VERTEX_LABEL, HugeType.PROPERTY_KEY, HugeType.VERTEX_LABEL), types);
    }

    @Test
    public void testRestoreRejectsUnsupportedTypeBeforeWriting() throws IOException {
        File backup = this.writeSchemaBackup();
        RestoreManager nullTypesManager = this.restoreManager(backup);
        try {
            Assert.assertThrows(NullPointerException.class, () -> nullTypesManager.restore(null),
                                e -> Assert.assertContains("The 'types' can't be null", e.getMessage()));
            Assert.assertFalse(nullTypesManager.writeAttempted());
        } finally {
            nullTypesManager.close();
        }
        for (List<HugeType> invalid : List.of(List.of(HugeType.PROPERTY_KEY, HugeType.USER),
                                              Collections.singletonList((HugeType) null))) {
            RestoreManager manager = this.restoreManager(backup);
            try {
                Assert.assertThrows(AssertionError.class, () -> manager.restore(invalid),
                                    e -> Assert.assertContains("Bad restore type", e.getMessage()));
                Assert.assertFalse(manager.writeAttempted());
            } finally {
                manager.close();
            }
        }
        Assert.assertTrue(this.restoreOrder.isEmpty());
    }

    @Test
    public void testMigrateWithReorderedSchemaTypesRestoresInDependencyOrder() throws IOException {
        this.targetMode = "NONE";
        File backup = new File(this.temporary.getRoot(), "migrate-backup");
        File logs = this.temporary.newFolder("migrate-logs");

        HugeGraphCommand.main(new String[]{
                "--throw-mode", "true", "--url", this.url(), "--graph", "source",
                "migrate", "--target-url", this.url(), "--target-graph", "target",
                "--huge-types", "vertex_label,edge_label,property_key,index_label",
                "--directory", backup.getAbsolutePath(), "--log", logs.getAbsolutePath(),
                "--thread-num", "2", "--retry", "1"});

        Assert.assertEquals(List.of(HugeType.PROPERTY_KEY, HugeType.VERTEX_LABEL,
                                    HugeType.EDGE_LABEL, HugeType.INDEX_LABEL),
                            this.restoreOrder);
        Assert.assertEquals("NONE", this.targetMode);
    }

    private File writeSchemaBackup() throws IOException {
        File backup = this.temporary.newFolder();
        Files.writeString(new File(backup, "propertykeys").toPath(), PROPERTY_KEYS_JSON);
        Files.writeString(new File(backup, "vertexlabels").toPath(), VERTEX_LABELS_JSON);
        Files.writeString(new File(backup, "edgelabels").toPath(), EDGE_LABELS_JSON);
        Files.writeString(new File(backup, "indexlabels").toPath(), INDEX_LABELS_JSON);
        return backup;
    }

    private File writeFullBackup() throws IOException {
        File backup = this.writeSchemaBackup();
        Files.writeString(new File(backup, "vertices0").toPath(), VERTICES_JSON);
        Files.writeString(new File(backup, "edges0").toPath(), EDGES_JSON);
        return backup;
    }

    private RestoreManager restoreManager(File backup) throws IOException {
        ToolClient.ConnectionInfo info = new ToolClient.ConnectionInfo(
                this.url(), "target", null, null, 1000, null, null);
        RestoreManager manager = new RestoreManager(info);
        SubCommands.Restore command = new SubCommands.Restore();
        command.directory(backup.getAbsolutePath());
        command.logDir(this.temporary.newFolder().getAbsolutePath());
        command.threadsNum = 2;
        command.retry(1);
        manager.init(command);
        manager.mode(GraphMode.RESTORING);
        return manager;
    }

    private String url() {
        return "http://127.0.0.1:" + this.server.getAddress().getPort();
    }

    private void handle(HttpExchange exchange) throws IOException {
        String path = exchange.getRequestURI().getPath();
        String method = exchange.getRequestMethod();
        if (path.endsWith("/versions")) {
            respond(exchange, 200, "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.71\"}}");
        } else if (path.endsWith("/graphs/source") && "GET".equals(method)) {
            respond(exchange, 200, "{\"name\":\"source\",\"backend\":\"rocksdb\"}");
        } else if (path.endsWith("/graphs/source/schema/propertykeys") && "GET".equals(method)) {
            respond(exchange, 200, PROPERTY_KEYS_JSON);
        } else if (path.endsWith("/graphs/source/schema/vertexlabels") && "GET".equals(method)) {
            respond(exchange, 200, VERTEX_LABELS_JSON);
        } else if (path.endsWith("/graphs/source/schema/edgelabels") && "GET".equals(method)) {
            respond(exchange, 200, EDGE_LABELS_JSON);
        } else if (path.endsWith("/graphs/source/schema/indexlabels") && "GET".equals(method)) {
            respond(exchange, 200, INDEX_LABELS_JSON);
        } else if (path.endsWith("/graphs/target/mode") && "GET".equals(method)) {
            respond(exchange, 200, "{\"mode\":\"" + this.targetMode + "\"}");
        } else if (path.endsWith("/graphs/target/mode") && "PUT".equals(method)) {
            this.targetMode = readBody(exchange).replace("\"", "");
            respond(exchange, 200, "{\"mode\":\"" + this.targetMode + "\"}");
        } else if (path.endsWith("/graphs/target/schema/propertykeys") && "POST".equals(method)) {
            this.handlePropertyKeyCreate(exchange);
        } else if (path.endsWith("/graphs/target/schema/vertexlabels") && "POST".equals(method)) {
            this.handleVertexLabelCreate(exchange);
        } else if (path.endsWith("/graphs/target/schema/vertexlabels") && "GET".equals(method)) {
            this.handleVertexLabelList(exchange);
        } else if (path.endsWith("/graphs/target/schema/edgelabels") && "POST".equals(method)) {
            this.handleEdgeLabelCreate(exchange);
        } else if (path.endsWith("/graphs/target/schema/indexlabels") && "POST".equals(method)) {
            this.handleIndexLabelCreate(exchange);
        } else if (path.endsWith("/graphs/target/graph/vertices/batch") && "POST".equals(method)) {
            this.handleVerticesBatch(exchange);
        } else if (path.endsWith("/graphs/target/graph/edges/batch") && "POST".equals(method)) {
            this.handleEdgesBatch(exchange);
        } else {
            error(exchange, 404, "Unexpected request: " + method + " " + path);
        }
    }

    private void handlePropertyKeyCreate(HttpExchange exchange) throws IOException {
        JsonNode body = JSON.readTree(readBody(exchange));
        String name = body.get("name").asText();
        this.createdPropertyKeys.add(name);
        this.restoreOrder.add(HugeType.PROPERTY_KEY);
        respond(exchange, 202, "{\"property_key\":{\"id\":1,\"name\":\"" + name +
                "\",\"data_type\":\"TEXT\",\"cardinality\":\"SINGLE\"," +
                "\"aggregate_type\":\"NONE\",\"write_type\":\"OLTP\"},\"task_id\":0}");
    }

    private void handleVertexLabelCreate(HttpExchange exchange) throws IOException {
        JsonNode body = JSON.readTree(readBody(exchange));
        for (JsonNode prop : body.path("properties")) {
            if (!this.createdPropertyKeys.contains(prop.asText())) {
                error(exchange, 400, "Undefined property key: '" + prop.asText() + "'");
                return;
            }
        }
        String name = body.get("name").asText();
        this.createdVertexLabels.put(name, 10L);
        this.restoreOrder.add(HugeType.VERTEX_LABEL);
        respond(exchange, 201, "{\"id\":10,\"name\":\"" + name +
                "\",\"id_strategy\":\"PRIMARY_KEY\",\"primary_keys\":[\"" + PHONE_KEY + "\"]," +
                "\"properties\":[\"" + PHONE_KEY + "\"],\"nullable_keys\":[]," +
                "\"enable_label_index\":true,\"ttl\":0}");
    }

    private void handleVertexLabelList(HttpExchange exchange) throws IOException {
        List<Map<String, Object>> labels = new ArrayList<>();
        for (Map.Entry<String, Long> entry : this.createdVertexLabels.entrySet()) {
            Map<String, Object> label = new HashMap<>();
            label.put("id", entry.getValue());
            label.put("name", entry.getKey());
            label.put("id_strategy", "PRIMARY_KEY");
            label.put("primary_keys", List.of(PHONE_KEY));
            label.put("properties", List.of(PHONE_KEY));
            labels.add(label);
        }
        respond(exchange, 200, JSON.writeValueAsString(Map.of("vertexlabels", labels)));
    }

    private void handleEdgeLabelCreate(HttpExchange exchange) throws IOException {
        JsonNode body = JSON.readTree(readBody(exchange));
        for (JsonNode prop : body.path("properties")) {
            if (!this.createdPropertyKeys.contains(prop.asText())) {
                error(exchange, 400, "Undefined property key: '" + prop.asText() + "'");
                return;
            }
        }
        for (JsonNode link : body.path("links")) {
            Iterator<Map.Entry<String, JsonNode>> fields = link.fields();
            while (fields.hasNext()) {
                Map.Entry<String, JsonNode> entry = fields.next();
                if (!this.createdVertexLabels.containsKey(entry.getKey()) ||
                    !this.createdVertexLabels.containsKey(entry.getValue().asText())) {
                    error(exchange, 400, "Undefined vertex label in edge label links");
                    return;
                }
            }
        }
        String name = body.get("name").asText();
        this.createdEdgeLabels.add(name);
        this.restoreOrder.add(HugeType.EDGE_LABEL);
        respond(exchange, 201, "{\"id\":20,\"name\":\"" + name +
                "\",\"edgelabel_type\":\"NORMAL\",\"frequency\":\"SINGLE\"," +
                "\"links\":[{\"person\":\"person\"}],\"properties\":[\"" + PHONE_KEY + "\"]," +
                "\"sort_keys\":[],\"nullable_keys\":[],\"enable_label_index\":true,\"ttl\":0}");
    }

    private void handleIndexLabelCreate(HttpExchange exchange) throws IOException {
        JsonNode body = JSON.readTree(readBody(exchange));
        String baseType = body.get("base_type").asText();
        String baseValue = body.get("base_value").asText();
        if ("EDGE_LABEL".equals(baseType) && !this.createdEdgeLabels.contains(baseValue)) {
            error(exchange, 400, "Undefined edge label: '" + baseValue + "'");
            return;
        }
        for (JsonNode field : body.path("fields")) {
            if (!this.createdPropertyKeys.contains(field.asText())) {
                error(exchange, 400, "Undefined property key: '" + field.asText() + "'");
                return;
            }
        }
        String name = body.get("name").asText();
        this.createdIndexLabels.add(name);
        this.restoreOrder.add(HugeType.INDEX_LABEL);
        respond(exchange, 202, "{\"index_label\":{\"id\":30,\"name\":\"" + name +
                "\",\"base_type\":\"" + baseType + "\",\"base_value\":\"" + baseValue +
                "\",\"index_type\":\"SECONDARY\",\"fields\":[\"" + PHONE_KEY + "\"]},\"task_id\":0}");
    }

    private void handleVerticesBatch(HttpExchange exchange) throws IOException {
        JsonNode vertices = JSON.readTree(readBody(exchange));
        if (this.createdIndexLabels.isEmpty()) {
            error(exchange, 400, "Index label must be restored before vertices");
            return;
        }
        List<String> ids = new ArrayList<>();
        for (JsonNode vertex : vertices) {
            String label = vertex.get("label").asText();
            if (!this.createdVertexLabels.containsKey(label)) {
                error(exchange, 400, "Undefined vertex label: '" + label + "'");
                return;
            }
            String phone = vertex.path("properties").path(PHONE_KEY).asText();
            ids.add(this.createdVertexLabels.get(label) + ":" + phone);
        }
        this.restoreOrder.add(HugeType.VERTEX);
        respond(exchange, 201, JSON.writeValueAsString(ids));
    }

    private void handleEdgesBatch(HttpExchange exchange) throws IOException {
        JsonNode edges = JSON.readTree(readBody(exchange));
        if (!this.restoreOrder.contains(HugeType.VERTEX)) {
            error(exchange, 400, "Vertices must be restored before edges");
            return;
        }
        List<String> ids = new ArrayList<>();
        for (JsonNode edge : edges) {
            String label = edge.get("label").asText();
            if (!this.createdEdgeLabels.contains(label)) {
                error(exchange, 400, "Undefined edge label: '" + label + "'");
                return;
            }
            this.createdEdges.add(edge);
            ids.add("S" + edge.get("outV").asText() + ">20>>S" + edge.get("inV").asText());
        }
        this.restoreOrder.add(HugeType.EDGE);
        respond(exchange, 201, JSON.writeValueAsString(ids));
    }

    private static String readBody(HttpExchange exchange) throws IOException {
        try (InputStream body = exchange.getRequestBody();
             InputStream decoded = "gzip".equals(exchange.getRequestHeaders().getFirst("Content-Encoding")) ?
                                   new GZIPInputStream(body) : body) {
            return new String(decoded.readAllBytes(), StandardCharsets.UTF_8);
        }
    }

    private static void error(HttpExchange exchange, int status, String message) throws IOException {
        respond(exchange, status,
                "{\"exception\":\"java.lang.IllegalArgumentException\",\"message\":\"" + message + "\"}");
    }

    private static void respond(HttpExchange exchange, int status, String response) throws IOException {
        byte[] body = response.getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.sendResponseHeaders(status, body.length);
        try (OutputStream output = exchange.getResponseBody()) {
            output.write(body);
        }
    }
}
