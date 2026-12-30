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
import java.io.IOException;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.function.Supplier;

import org.apache.hugegraph.base.LocalDirectory;
import org.apache.hugegraph.base.ToolClient;
import org.apache.hugegraph.cmd.SubCommands;
import org.apache.hugegraph.exception.ToolsException;
import org.apache.hugegraph.manager.DumpGraphManager;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;

public class DumpGraphWorkerTest {

    private static final String SHARDS =
            "{\"shards\":[{\"start\":\"\",\"end\":\"\",\"length\":1}]}";
    private static final String VERTICES = "{\"vertices\":["
            + "{\"id\":1,\"label\":\"person\",\"properties\":{}},"
            + "{\"id\":2,\"label\":\"city\",\"properties\":{}}]}";
    private static final String EDGES = "{\"edges\":[{\"id\":\"edge1\",\"label\":\"livesIn\","
            + "\"outV\":1,\"outVLabel\":\"person\",\"inV\":2,\"inVLabel\":\"city\",\"properties\":{}}]}";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private final Map<String, TrackingOutput> outputs = new ConcurrentHashMap<>();
    private final Set<Thread> readers = ConcurrentHashMap.newKeySet();
    private HttpServer server;
    private volatile boolean failRead;

    @Before
    public void startFixture() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", exchange -> {
            String path = exchange.getRequestURI().getPath();
            int status = 200;
            String response;
            if (path.endsWith("/versions")) {
                response = "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.71\"}}";
            } else if (path.endsWith("/graphs/hugegraph")) {
                response = "{\"name\":\"hugegraph\",\"backend\":\"memory\"}";
            } else if (path.endsWith("/shards")) {
                response = SHARDS;
            } else if (path.endsWith("/vertices/scan") && !this.failRead) {
                response = VERTICES;
            } else if (path.endsWith("/edges/scan")) {
                response = EDGES;
            } else {
                status = 500;
                response = "{\"exception\":\"IllegalStateException\",\"message\":\"synthetic read failure\"}";
            }
            byte[] bytes = response.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, bytes.length);
            try (OutputStream body = exchange.getResponseBody()) {
                body.write(bytes);
            }
        });
        this.server.start();
    }

    @After
    public void stopFixture() {
        this.server.stop(0);
    }

    @Test
    public void testConfiguredWorkerReadsAndFinishesDump() throws Exception {
        DumpGraphManager manager = this.manager(new TrackingOutput(false, false));
        try {
            manager.dump();
        } finally {
            manager.close();
        }

        Assert.assertEquals(1, manager.threadsNum());
        Assert.assertEquals(2, this.outputs.size());
        TrackingOutput person = this.outputs.get("person");
        TrackingOutput city = this.outputs.get("city");
        Assert.assertEquals(1, person.closes);
        Assert.assertEquals(1, city.closes);
        ObjectMapper mapper = new ObjectMapper();
        JsonNode dumpedPerson = mapper.readTree(person.data.toByteArray());
        JsonNode dumpedCity = mapper.readTree(city.data.toByteArray());
        Assert.assertEquals(1, dumpedPerson.get("id").asInt());
        Assert.assertEquals(2, dumpedCity.get("id").asInt());
        Assert.assertEquals("edge1", dumpedPerson.get("edges").get(0).get("id").asText());
        Assert.assertEquals("edge1", dumpedCity.get("edges").get(0).get("id").asText());
        this.assertReaderStopped();
    }

    @Test
    public void testWriteFailureKeepsPrimaryAndClosesEveryTable() throws Exception {
        TrackingOutput person = new TrackingOutput(true, true);
        DumpGraphManager manager = this.manager(person);
        try {
            Throwable failure = Assert.assertThrows(ToolsException.class, manager::dump);
            Assert.assertTrue(failure.getCause().getMessage().contains("person"));
            Throwable cause = failure.getCause().getCause();
            Assert.assertSame(person.writeFailure, cause);
            Assert.assertEquals(List.of(person.closeFailure), List.of(cause.getSuppressed()));
        } finally {
            manager.close();
        }
        Assert.assertEquals(1, person.closes);
        Assert.assertEquals(1, this.outputs.get("city").closes);
        this.assertReaderStopped();
    }

    @Test
    public void testOutputCloseFailureFailsDump() throws Exception {
        TrackingOutput person = new TrackingOutput(false, true);
        DumpGraphManager manager = this.manager(person);
        try {
            Throwable failure = Assert.assertThrows(ToolsException.class, manager::dump);
            Assert.assertSame(person.closeFailure, failure.getCause().getCause());
        } finally {
            manager.close();
        }
        Assert.assertEquals(1, person.closes);
        Assert.assertEquals(1, this.outputs.get("city").closes);
        this.assertReaderStopped();
    }

    @Test
    public void testWriteAndCloseCanReportTheSameFailure() throws Exception {
        IOException streamFailure = new IOException("synthetic shared stream failure");
        TrackingOutput person = new TrackingOutput(streamFailure, streamFailure);
        DumpGraphManager manager = this.manager(person);
        try {
            Throwable failure = Assert.assertThrows(ToolsException.class, manager::dump);
            Assert.assertSame(streamFailure, failure.getCause().getCause());
            Assert.assertEquals(0, streamFailure.getSuppressed().length);
        } finally {
            manager.close();
        }
        Assert.assertEquals(1, person.closes);
        Assert.assertEquals(1, this.outputs.get("city").closes);
        this.assertReaderStopped();
    }

    @Test
    public void testFailedReaderStopsWorkersBeforeOutput() throws Exception {
        this.failRead = true;
        DumpGraphManager manager = this.manager(new TrackingOutput(false, false));
        try {
            Throwable failure = Assert.assertThrows(ToolsException.class, manager::dump);
            Throwable root = failure;
            while (root.getCause() != null) {
                root = root.getCause();
            }
            Assert.assertEquals("synthetic read failure", root.getMessage());
        } finally {
            manager.close();
        }
        Assert.assertTrue(this.outputs.isEmpty());
        this.assertReaderStopped();
    }

    private DumpGraphManager manager(TrackingOutput person) throws IOException {
        String url = "http://127.0.0.1:" + this.server.getAddress().getPort();
        ToolClient.ConnectionInfo info = new ToolClient.ConnectionInfo(url, "hugegraph", null, null,
                                                                     1_000, null, null);
        SubCommands.DumpGraph command = new SubCommands.DumpGraph();
        command.threadsNum = 1;
        command.retry(1);
        command.logDir(this.temporary.newFolder().getAbsolutePath());
        command.directory(this.temporary.newFolder().getAbsolutePath());
        DumpGraphManager manager = new DumpGraphManager(info) {
            @Override
            protected void directory(String path, Map<String, String> hdfsConf) {
                this.directory = new LocalDirectory(path) {
                    @Override
                    public OutputStream outputStream(String file, boolean compress, boolean override) {
                        Assert.assertFalse(compress);
                        Assert.assertTrue(override);
                        TrackingOutput output = file.equals("person") ? person : new TrackingOutput(false, false);
                        Assert.assertNull(DumpGraphWorkerTest.this.outputs.putIfAbsent(file, output));
                        return output;
                    }
                };
            }

            @Override
            public <R> R retry(Supplier<R> supplier, String description) {
                if (description.startsWith("backing up")) {
                    DumpGraphWorkerTest.this.readers.add(Thread.currentThread());
                }
                return super.retry(supplier, description);
            }
        };
        manager.init(command);
        return manager;
    }

    private void assertReaderStopped() throws InterruptedException {
        Assert.assertEquals(1, this.readers.size());
        Thread reader = this.readers.iterator().next();
        Assert.assertNotSame(Thread.currentThread(), reader);
        reader.join(2_000);
        Assert.assertFalse("Dump reader is still running", reader.isAlive());
    }

    private static class TrackingOutput extends OutputStream {

        private final ByteArrayOutputStream data = new ByteArrayOutputStream();
        private final IOException writeFailure;
        private final IOException closeFailure;
        private int closes;

        TrackingOutput(boolean failWrite, boolean failClose) {
            this(failWrite ? new IOException("synthetic write failure") : null,
                 failClose ? new IOException("synthetic close failure") : null);
        }

        TrackingOutput(IOException writeFailure, IOException closeFailure) {
            this.writeFailure = writeFailure;
            this.closeFailure = closeFailure;
        }

        @Override
        public void write(int value) throws IOException {
            if (this.writeFailure != null) {
                throw this.writeFailure;
            }
            this.data.write(value);
        }

        @Override
        public void close() throws IOException {
            this.closes++;
            if (this.closeFailure != null) {
                throw this.closeFailure;
            }
        }
    }
}
