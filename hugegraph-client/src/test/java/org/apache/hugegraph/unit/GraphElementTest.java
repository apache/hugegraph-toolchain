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

package org.apache.hugegraph.unit;

import java.io.IOException;
import java.io.OutputStream;
import java.lang.reflect.Constructor;
import java.lang.reflect.Method;
import java.net.InetSocketAddress;
import java.net.URL;
import java.net.URLClassLoader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Base64;
import java.util.Comparator;
import java.util.Date;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.stream.Stream;

import javax.tools.JavaCompiler;
import javax.tools.ToolProvider;

import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.InvalidOperationException;
import org.apache.hugegraph.rest.SerializeException;
import org.apache.hugegraph.structure.GraphElement;
import org.apache.hugegraph.structure.constant.T;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.apache.hugegraph.util.JsonUtilCommon;
import org.junit.Test;
import org.mockito.ArgumentCaptor;
import org.mockito.Mockito;

import com.google.common.collect.ImmutableList;
import com.google.common.collect.ImmutableMap;
import com.google.common.collect.ImmutableSet;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class GraphElementTest extends BaseUnitTest {

    @Test
    public void testVertexPropertyAcceptsSupportedTypes() {
        Vertex vertex = new Vertex("person");
        UUID uuid = UUID.randomUUID();
        Date date = new Date();

        vertex.property("name", "marko")
              .property("age", 29)
              .property("score", 1.5D)
              .property("alive", true)
              .property("uuid", uuid)
              .property("birth", date)
              .property("blob", new byte[]{1, 2})
              .property("tags", ImmutableList.of("a", "b"))
              .property("cities", ImmutableSet.of("x"));

        Assert.assertEquals(9, vertex.sizeOfProperties());
        Assert.assertEquals("marko", vertex.property("name"));
        Assert.assertEquals(uuid, vertex.property("uuid"));
        Assert.assertEquals(date, vertex.property("birth"));
    }

    @Test
    public void testVertexPropertyRejectsInvalidValues() {
        Vertex vertex = new Vertex("person");

        Assert.assertThrows(NullPointerException.class, () -> {
            vertex.property(null, "marko");
        });
        Assert.assertThrows(NullPointerException.class, () -> {
            vertex.property("name", null);
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            vertex.property("map", ImmutableMap.of("k", "v"));
        }, e -> {
            Assert.assertContains("Invalid property value type", e.getMessage());
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            vertex.property("object", new Object());
        });
        Assert.assertEquals(0, vertex.sizeOfProperties());
    }

    @Test
    public void testEdgePropertyRejectsInvalidValues() {
        Edge edge = new Edge("knows");

        edge.property("weight", 0.5D);
        Assert.assertEquals(0.5D, edge.property("weight"));

        Assert.assertThrows(NullPointerException.class, () -> {
            edge.property("date", null);
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            edge.property("object", new Object());
        });
        Assert.assertEquals(1, edge.sizeOfProperties());
    }

    @Test
    public void testRemoveMissingProperty() {
        Vertex vertex = new Vertex("person");
        vertex.id("1:marko");
        Assert.assertThrows(InvalidOperationException.class, () -> {
            vertex.removeProperty("missing");
        }, e -> {
            Assert.assertContains("doesn't have the property 'missing'", e.getMessage());
        });

        Edge edge = new Edge("knows");
        Assert.assertThrows(InvalidOperationException.class, () -> {
            edge.removeProperty("missing");
        });
    }

    @Test
    public void testRemoveLocalVertexProperty() {
        Vertex vertex = new Vertex("person");
        vertex.property("name", "marko").property("age", 29);

        Assert.assertSame(vertex, vertex.removeProperty("age"));
        Assert.assertEquals(ImmutableMap.of("name", "marko"), vertex.properties());
    }

    @Test
    public void testRemoveLocalEdgePropertyWithoutEndpoints() {
        GraphElement edge = new Edge("knows");
        edge.property("weight", 0.5D).property("year", 2026);

        Assert.assertSame(edge, edge.removeProperty("weight"));
        Assert.assertEquals(ImmutableMap.of("year", 2026), edge.properties());
    }

    @Test
    public void testRemoveLocalNullValuedProperty() {
        String json = "{\"label\":\"local\",\"properties\":{\"nullable\":null,\"keep\":7}}";
        Vertex vertex = deserialize(json, Vertex.class);
        Edge edge = deserialize(json, Edge.class);

        for (GraphElement element : List.of(vertex, edge)) {
            Assert.assertTrue(element.properties().containsKey("nullable"));
            Assert.assertNull(element.property("nullable"));
            Assert.assertSame(element, element.removeProperty("nullable"));
            Assert.assertEquals(ImmutableMap.of("keep", 7), element.properties());
        }
    }

    @Test
    public void testRemoveAttachedVertexProperty() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        Vertex vertex = new Vertex("person");
        vertex.id("v1");
        vertex.property("name", "marko").property("age", 29);
        vertex.attachManager(manager);

        Assert.assertSame(vertex, vertex.removeProperty("age"));

        ArgumentCaptor<Vertex> payload = ArgumentCaptor.forClass(Vertex.class);
        Mockito.verify(manager).eliminateVertexProperty(payload.capture());
        Mockito.verifyNoMoreInteractions(manager);
        Assert.assertEquals("v1", payload.getValue().id());
        Assert.assertEquals("person", payload.getValue().label());
        Assert.assertEquals(ImmutableMap.of("age", 29), payload.getValue().properties());
        Assert.assertEquals(ImmutableMap.of("name", "marko"), vertex.properties());
    }

    @Test
    public void testRemoveAttachedEdgeProperty() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        Edge edge = identifiedEdge();
        edge.property("weight", 0.5D).property("year", 2026);
        edge.attachManager(manager);

        Assert.assertSame(edge, edge.removeProperty("weight"));

        ArgumentCaptor<Edge> payload = ArgumentCaptor.forClass(Edge.class);
        Mockito.verify(manager).eliminateEdgeProperty(payload.capture());
        Mockito.verifyNoMoreInteractions(manager);
        Assert.assertEquals("e1", payload.getValue().id());
        Assert.assertEquals("knows", payload.getValue().label());
        Assert.assertEquals("v1", payload.getValue().sourceId());
        Assert.assertEquals("v2", payload.getValue().targetId());
        Assert.assertEquals(ImmutableMap.of("weight", 0.5D), payload.getValue().properties());
        Assert.assertEquals(ImmutableMap.of("year", 2026), edge.properties());
    }

    @Test
    public void testRemoveAttachedPropertyKeepsLocalValueWhenManagerFails() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        InvalidOperationException rejection = new InvalidOperationException("synthetic removal rejection");
        Mockito.when(manager.eliminateVertexProperty(Mockito.any(Vertex.class))).thenThrow(rejection);
        Mockito.when(manager.eliminateEdgeProperty(Mockito.any(Edge.class))).thenThrow(rejection);

        Vertex vertex = new Vertex("person");
        vertex.id("v1");
        vertex.property("age", 29);
        vertex.attachManager(manager);
        Edge edge = identifiedEdge();
        edge.property("age", 7);
        edge.attachManager(manager);

        Assert.assertThrows(InvalidOperationException.class, () -> vertex.removeProperty("age"),
                            error -> Assert.assertSame(rejection, error));
        Assert.assertThrows(InvalidOperationException.class, () -> edge.removeProperty("age"),
                            error -> Assert.assertSame(rejection, error));
        Assert.assertEquals(29, vertex.property("age"));
        Assert.assertEquals(7, edge.property("age"));
        Mockito.verify(manager).eliminateVertexProperty(Mockito.any(Vertex.class));
        Mockito.verify(manager).eliminateEdgeProperty(Mockito.any(Edge.class));
        Mockito.verifyNoMoreInteractions(manager);
    }

    @Test
    public void testRemoveAttachedNullValuedPropertyRemainsUnsupported() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        String json = "{\"label\":\"attached\",\"properties\":{\"nullable\":null}}";
        Vertex vertex = deserialize(json, Vertex.class);
        Edge edge = deserialize(json, Edge.class);
        edge.sourceId("v1");
        edge.targetId("v2");

        for (GraphElement element : List.of(vertex, edge)) {
            element.attachManager(manager);
            Assert.assertThrows(NullPointerException.class, () -> element.removeProperty("nullable"));
            Assert.assertTrue(element.properties().containsKey("nullable"));
        }
        Mockito.verifyNoInteractions(manager);
    }

    @Test
    public void testPropertyAcceptsBlobAndSerializesAsBinary() throws Exception {
        byte[] payload = new byte[]{1, 2, -1, 127};
        byte[] empty = new byte[0];
        String expectedBase64 = Base64.getEncoder().encodeToString(payload);

        try (CompiledBlobClass blobClass = CompiledBlobClass.standard()) {
            Object blob = blobClass.wrap(payload);
            Object emptyBlob = blobClass.wrap(empty);

            // Mirror server Blob: without unwrapping, Jackson cannot serialize it directly.
            Assert.assertThrows(SerializeException.class, () -> JsonUtilCommon.toJson(blob));

            Vertex vertex = new Vertex("person");
            Edge edge = new Edge("knows");
            for (GraphElement element : List.of(vertex, edge)) {
                element.property("blob", blob).property("empty", emptyBlob);

                Assert.assertTrue(element.property("blob") instanceof byte[]);
                Assert.assertArrayEquals(payload, (byte[]) element.property("blob"));
                Assert.assertArrayEquals(empty, (byte[]) element.property("empty"));

                for (String json : List.of(JsonUtil.toJson(element),
                                           JsonUtilCommon.toJson(element))) {
                    Map<?, ?> decoded = JsonUtil.fromJson(json, Map.class);
                    Map<?, ?> props = (Map<?, ?>) decoded.get("properties");
                    Assert.assertEquals(expectedBase64, props.get("blob"));
                    Assert.assertEquals("", props.get("empty"));
                }
            }
        }
    }

    @Test
    public void testPropertyUnwrapsBlobElementsInListAndSet() throws Exception {
        byte[] first = new byte[]{1, 2, 3};
        byte[] second = new byte[]{4, 5, 6};
        String firstBase64 = Base64.getEncoder().encodeToString(first);
        String secondBase64 = Base64.getEncoder().encodeToString(second);

        try (CompiledBlobClass blobClass = CompiledBlobClass.standard()) {
            Object blob1 = blobClass.wrap(first);
            Object blob2 = blobClass.wrap(second);
            List<Object> nullableList = new ArrayList<>();
            nullableList.add(null);
            nullableList.add(blob1);

            List<String> plainList = ImmutableList.of("a", "b");
            Set<String> plainSet = ImmutableSet.of("x", "y");

            Vertex vertex = new Vertex("person");
            Edge edge = new Edge("knows");
            for (GraphElement element : List.of(vertex, edge)) {
                Set<Object> blobSet = new LinkedHashSet<>(List.of(blob1, blob2));
                element.property("listBlob", List.of(blob1, blob2, blob1))
                       .property("setBlob", blobSet)
                       .property("nullableBlob", nullableList)
                       .property("plainList", plainList)
                       .property("plainSet", plainSet);

                Assert.assertTrue(element.property("listBlob") instanceof List);
                Assert.assertTrue(element.property("setBlob") instanceof Set);
                Assert.assertSame(plainList, element.property("plainList"));
                Assert.assertSame(plainSet, element.property("plainSet"));

                Map<?, ?> decoded = JsonUtil.fromJson(JsonUtilCommon.toJson(element), Map.class);
                Map<?, ?> props = (Map<?, ?>) decoded.get("properties");
                Assert.assertEquals(List.of(firstBase64, secondBase64, firstBase64),
                                    props.get("listBlob"));
                Assert.assertEquals(List.of(firstBase64, secondBase64),
                                    props.get("setBlob"));
                Assert.assertEquals(Arrays.asList(null, firstBase64),
                                    props.get("nullableBlob"));
            }
        }
    }

    @Test
    public void testGraphManagerWritesBlobPropertiesOverRest() throws Exception {
        byte[] initialBytes = "hello-blob".getBytes(StandardCharsets.UTF_8);
        byte[] updatedBytes = new byte[]{0, 1, -2, 127};
        byte[] edgeBytes = new byte[]{9, 8, 7};
        String initialBase64 = Base64.getEncoder().encodeToString(initialBytes);
        String updatedBase64 = Base64.getEncoder().encodeToString(updatedBytes);
        String edgeBase64 = Base64.getEncoder().encodeToString(edgeBytes);

        List<String> capturedBodies = new CopyOnWriteArrayList<>();
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        ExecutorService executor = Executors.newCachedThreadPool();
        server.setExecutor(executor);
        server.createContext("/", exchange -> {
            String path = exchange.getRequestURI().getPath();
            String body = new String(exchange.getRequestBody().readAllBytes(),
                                     StandardCharsets.UTF_8);
            if (path.endsWith("/versions")) {
                replyJson(exchange, 200,
                          "{\"versions\":{\"version\":\"v1\",\"core\":\"1.8.0\"," +
                          "\"gremlin\":\"3.8.1\",\"api\":\"0.72.0.0\"}}");
                return;
            }
            capturedBodies.add(body);
            if (path.contains("/graph/vertices")) {
                replyJson(exchange, 200, body);
            } else {
                replyJson(exchange, 200,
                          "{\"id\":\"e1\",\"label\":\"knows\",\"type\":\"edge\"," +
                          "\"outV\":\"user_1\",\"inV\":\"user_2\"," +
                          "\"properties\":{\"edgeBlob\":\"" + edgeBase64 + "\"}}");
            }
        });
        server.start();

        try (CompiledBlobClass blobClass = CompiledBlobClass.standard();
             HugeClient client = HugeClient.builder("http://127.0.0.1:" +
                                                    server.getAddress().getPort(),
                                                    "DEFAULT", "hugegraph")
                                           .configTimeout(5).build()) {
            Vertex created = client.graph().addVertex(T.LABEL, "USER", T.ID, "user_1",
                                                      "testBlob", blobClass.wrap(initialBytes));
            Assert.assertEquals(initialBase64, created.property("testBlob"));

            client.graph().addEdge("user_1", "knows", "user_2",
                                   "edgeBlob", blobClass.wrap(edgeBytes));

            created.property("testBlob", blobClass.wrap(updatedBytes));
            Assert.assertEquals(updatedBase64, created.property("testBlob"));

            Assert.assertEquals(3, capturedBodies.size());
            Map<?, ?> createVertexBody = JsonUtil.fromJson(capturedBodies.get(0), Map.class);
            Assert.assertEquals(initialBase64,
                                ((Map<?, ?>) createVertexBody.get("properties")).get("testBlob"));
            Map<?, ?> createEdgeBody = JsonUtil.fromJson(capturedBodies.get(1), Map.class);
            Assert.assertEquals(edgeBase64,
                                ((Map<?, ?>) createEdgeBody.get("properties")).get("edgeBlob"));
            Map<?, ?> updateVertexBody = JsonUtil.fromJson(capturedBodies.get(2), Map.class);
            Assert.assertEquals(updatedBase64,
                                ((Map<?, ?>) updateVertexBody.get("properties")).get("testBlob"));
        } finally {
            server.stop(0);
            executor.shutdownNow();
        }
    }

    @Test
    public void testPropertyRejectsInvalidBlobCandidates() throws Exception {
        Vertex vertex = new Vertex("person");
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            vertex.property("fake", new FakeBlob(new byte[]{1}));
        }, e -> {
            Assert.assertContains("Invalid property value type", e.getMessage());
        });

        List<String> invalidBlobSources = List.of(
                "package org.apache.hugegraph.util;\n" +
                "public class Blob {}\n",
                "package org.apache.hugegraph.util;\n" +
                "class Blob { public byte[] bytes() { return new byte[]{1}; } }\n",
                "package org.apache.hugegraph.util;\n" +
                "public class Blob { public static byte[] bytes() { return new byte[]{1}; } }\n",
                "package org.apache.hugegraph.util;\n" +
                "public class Blob { public String bytes() { return \"x\"; } }\n"
        );
        for (String source : invalidBlobSources) {
            try (CompiledBlobClass invalidBlob = CompiledBlobClass.compile(source)) {
                Object instance = invalidBlob.newInstance();
                Assert.assertThrows(IllegalArgumentException.class, () -> {
                    vertex.property("invalid", instance);
                }, e -> {
                    Assert.assertContains("Invalid property value type", e.getMessage());
                });
            }
        }

        try (CompiledBlobClass nullBytes = CompiledBlobClass.compile(
                "package org.apache.hugegraph.util;\n" +
                "public class Blob { public byte[] bytes() { return null; } }\n")) {
            Object instance = nullBytes.newInstance();
            Assert.assertThrows(IllegalArgumentException.class, () -> {
                vertex.property("nullBytes", instance);
            }, e -> {
                Assert.assertContains("can't be null", e.getMessage());
            });
        }

        try (CompiledBlobClass throwingBytes = CompiledBlobClass.compile(
                "package org.apache.hugegraph.util;\n" +
                "public class Blob {\n" +
                "    public byte[] bytes() { throw new IllegalStateException(\"boom\"); }\n" +
                "}\n")) {
            Object instance = throwingBytes.newInstance();
            Assert.assertThrows(IllegalArgumentException.class, () -> {
                vertex.property("throwing", instance);
            }, e -> {
                Assert.assertContains("Failed to extract bytes", e.getMessage());
            });
        }

        Assert.assertEquals(0, vertex.sizeOfProperties());
    }

    private static Edge identifiedEdge() {
        Edge edge = new Edge("knows");
        edge.id("e1");
        edge.sourceId("v1");
        edge.targetId("v2");
        return edge;
    }

    private static void replyJson(HttpExchange exchange, int status, String body)
                                  throws IOException {
        byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.sendResponseHeaders(status, bytes.length);
        try (OutputStream output = exchange.getResponseBody()) {
            output.write(bytes);
        }
    }

    public static final class FakeBlob {

        private final byte[] bytes;

        public FakeBlob(byte[] bytes) {
            this.bytes = bytes;
        }

        public byte[] bytes() {
            return this.bytes;
        }
    }

    private static final class CompiledBlobClass implements AutoCloseable {

        private static final String STANDARD_BLOB_SOURCE =
                "package org.apache.hugegraph.util;\n" +
                "import java.util.Arrays;\n" +
                "public class Blob {\n" +
                "    private final byte[] bytes;\n" +
                "    private Blob(byte[] bytes) { this.bytes = bytes; }\n" +
                "    public byte[] bytes() { return this.bytes; }\n" +
                "    public static Blob wrap(byte[] bytes) { return new Blob(bytes); }\n" +
                "    @Override public int hashCode() { return Arrays.hashCode(this.bytes); }\n" +
                "    @Override public boolean equals(Object o) {\n" +
                "        return o instanceof Blob && Arrays.equals(this.bytes, ((Blob) o).bytes);\n" +
                "    }\n" +
                "}\n";

        private final Path dir;
        private final URLClassLoader loader;
        private final Class<?> type;

        private CompiledBlobClass(Path dir, URLClassLoader loader, Class<?> type) {
            this.dir = dir;
            this.loader = loader;
            this.type = type;
        }

        static CompiledBlobClass standard() throws Exception {
            return compile(STANDARD_BLOB_SOURCE);
        }

        static CompiledBlobClass compile(String source) throws Exception {
            Path dir = Files.createTempDirectory("hugegraph-blob-test-");
            URLClassLoader loader = null;
            boolean succeeded = false;
            try {
                Path sourceFile = dir.resolve("org/apache/hugegraph/util/Blob.java");
                Files.createDirectories(sourceFile.getParent());
                Files.writeString(sourceFile, source, StandardCharsets.UTF_8);

                JavaCompiler compiler = ToolProvider.getSystemJavaCompiler();
                Assert.assertNotNull("JDK compiler is required for tests", compiler);
                int status = compiler.run(null, null, null, "-d", dir.toString(),
                                          sourceFile.toString());
                Assert.assertEquals(0, status);

                loader = new URLClassLoader(new URL[]{dir.toUri().toURL()},
                                            GraphElementTest.class.getClassLoader());
                Class<?> type = Class.forName("org.apache.hugegraph.util.Blob", true, loader);
                succeeded = true;
                return new CompiledBlobClass(dir, loader, type);
            } finally {
                if (!succeeded) {
                    if (loader != null) {
                        loader.close();
                    }
                    deleteRecursively(dir);
                }
            }
        }

        Object wrap(byte[] bytes) throws Exception {
            Method wrap = this.type.getMethod("wrap", byte[].class);
            return wrap.invoke(null, (Object) bytes);
        }

        Object newInstance() throws Exception {
            Constructor<?> constructor = this.type.getDeclaredConstructor();
            constructor.setAccessible(true);
            return constructor.newInstance();
        }

        @Override
        public void close() throws IOException {
            try {
                this.loader.close();
            } finally {
                deleteRecursively(this.dir);
            }
        }

        private static void deleteRecursively(Path root) throws IOException {
            try (Stream<Path> walk = Files.walk(root)) {
                for (Path path : walk.sorted(Comparator.reverseOrder()).toList()) {
                    Files.deleteIfExists(path);
                }
            }
        }
    }
}
