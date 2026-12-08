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

import java.io.IOException;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.concurrent.atomic.AtomicInteger;

import org.apache.hugegraph.base.LocalDirectory;
import org.apache.hugegraph.base.ToolClient;
import org.apache.hugegraph.cmd.SubCommands;
import org.apache.hugegraph.exception.ToolsException;
import org.apache.hugegraph.manager.DumpGraphManager;
import org.junit.After;
import org.junit.Assert;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.sun.net.httpserver.HttpServer;

public class DumpGraphManagerTest {

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private HttpServer server;
    private boolean summaryPrinted;

    @Before
    public void setup() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", exchange -> {
            String path = exchange.getRequestURI().getPath();
            String response;
            int status = 200;
            if (path.endsWith("/versions")) {
                response = "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.71\"}}";
            } else if (path.endsWith("/graphs/hugegraph")) {
                response = "{\"name\":\"hugegraph\",\"backend\":\"memory\"}";
            } else if (path.endsWith("/vertices/shards")) {
                response = "{\"shards\":[{\"start\":\"\",\"end\":\"\",\"length\":1}]}";
            } else if (path.endsWith("/vertices/scan")) {
                response = "{\"vertices\":[{\"id\":1,\"label\":\"person\",\"properties\":{\"name\":\"Ada\"}}]}";
            } else if (path.endsWith("/edges/shards")) {
                response = "{\"shards\":[]}";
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
    public void testSuccessfulDumpWritesFileAndPrintsSummary() throws IOException {
        Path target = this.temporary.newFolder().toPath();
        DumpGraphManager manager = this.manager(new LocalDirectory(target.toString()));
        try {
            manager.dump();
            Assert.assertTrue(this.summaryPrinted);
            Assert.assertTrue(Files.readString(target.resolve("person")).contains("\"name\":\"Ada\""));
        } finally {
            manager.close();
        }
    }

    @Test
    public void testCloseFailureFailsDump() throws IOException {
        this.assertDumpFails(null, new IOException("injected close error"));
    }

    @Test
    public void testFlushFailureRemainsPrimaryWhenCloseAlsoFails() throws IOException {
        this.assertDumpFails(new IOException("injected flush error"), new IOException("injected close error"));
    }

    private void assertDumpFails(IOException flushFailure, IOException closeFailure) throws IOException {
        AtomicInteger closes = new AtomicInteger();
        LocalDirectory directory = new LocalDirectory(this.temporary.newFolder().getAbsolutePath()) {
            @Override
            public OutputStream outputStream(String file, boolean compress, boolean override) {
                return new OutputStream() {
                    @Override
                    public void write(int value) throws IOException {
                        if (flushFailure != null) {
                            throw flushFailure;
                        }
                    }

                    @Override
                    public void close() throws IOException {
                        closes.incrementAndGet();
                        throw closeFailure;
                    }
                };
            }
        };
        DumpGraphManager manager = this.manager(directory);
        try {
            manager.dump();
            Assert.fail("A failed output must fail dump");
        } catch (ToolsException failure) {
            Throwable taskFailure = failure.getCause();
            Assert.assertTrue(taskFailure.getMessage().contains("Failed to write dump file 'person'"));
            Throwable outputFailure = taskFailure.getCause();
            Assert.assertSame(flushFailure == null ? closeFailure : flushFailure, outputFailure);
            if (flushFailure != null) {
                Assert.assertArrayEquals(new Throwable[]{closeFailure}, outputFailure.getSuppressed());
            }
        } finally {
            manager.close();
        }
        Assert.assertEquals(1, closes.get());
        Assert.assertFalse(this.summaryPrinted);
    }

    private DumpGraphManager manager(LocalDirectory target) throws IOException {
        String url = "http://127.0.0.1:" + this.server.getAddress().getPort();
        ToolClient.ConnectionInfo info = new ToolClient.ConnectionInfo(url, "hugegraph", null, null,
                                                                      1000, null, null);
        DumpGraphManager manager = new DumpGraphManager(info) {
            @Override
            public void init(SubCommands.DumpGraph dump) {
                super.init(dump);
                this.directory = target;
            }

            @Override
            protected void printSummary(String type) {
                summaryPrinted = true;
            }
        };
        SubCommands.DumpGraph dump = new SubCommands.DumpGraph();
        dump.directory(target.directory());
        dump.logDir(this.temporary.newFolder().getAbsolutePath());
        dump.threadsNum = 2;
        dump.retry(1);
        manager.init(dump);
        return manager;
    }
}
