/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

package org.apache.hugegraph.testutil;

import java.io.IOException;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.nio.file.Path;
import java.util.concurrent.atomic.AtomicReference;

import org.apache.hugegraph.entity.enums.LoadStatus;
import org.apache.hugegraph.entity.load.LoadTask;
import org.apache.hugegraph.loader.HugeGraphLoader;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.mockito.Mockito;

import com.sun.net.httpserver.HttpServer;

public class NativeCleanupTestSupportTest {

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testFailureBeforeLoaderCreationReleasesServerPort() throws Exception {
        IllegalStateException expected = new IllegalStateException("input setup failed");
        Path input = Mockito.mock(Path.class);
        Mockito.when(input.toString()).thenThrow(expected);
        HttpServer server = loopbackServer();
        InetSocketAddress address = server.getAddress();
        try {
            Throwable failure = Assert.assertThrows(IllegalStateException.class,
                    () -> new NativeCleanupTestSupport(server, new LoadTask(), input, false, LoadStatus.PAUSED));

            Assert.assertSame(expected, failure);
            assertPortReleased(address);
        } finally {
            server.stop(0);
        }
    }

    @Test
    public void testFailureAfterLoaderCreationClosesLoaderAndReleasesServerPort() throws Exception {
        IllegalStateException expected = new IllegalStateException("task setup failed");
        LoadTask task = Mockito.mock(LoadTask.class);
        AtomicReference<HugeGraphLoader> loader = new AtomicReference<>();
        Mockito.doAnswer(invocation -> {
            loader.set(invocation.getArgument(0));
            throw expected;
        }).when(task).setLoader(Mockito.any(HugeGraphLoader.class));
        Path input = this.folder.newFile("input.json").toPath();
        HttpServer server = loopbackServer();
        InetSocketAddress address = server.getAddress();
        try {
            Throwable failure = Assert.assertThrows(IllegalStateException.class,
                    () -> new NativeCleanupTestSupport(server, task, input, false, LoadStatus.PAUSED));

            Assert.assertSame(expected, failure);
            assertPortReleased(address);
            Assert.assertTrue(loader.get().context().closed());
        } finally {
            try {
                if (loader.get() != null && !loader.get().context().closed()) {
                    loader.get().shutdown();
                }
            } finally {
                server.stop(0);
            }
        }
    }

    private static HttpServer loopbackServer() throws IOException {
        return HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
    }

    private static void assertPortReleased(InetSocketAddress address) throws IOException {
        try (ServerSocket socket = new ServerSocket()) {
            socket.setReuseAddress(true);
            socket.bind(address);
        }
    }
}
