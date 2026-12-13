/*
 *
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
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;

import org.junit.Assert;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.test.util.ReflectionTestUtils;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.ConfigController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.VersionManager;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.HugeClientPoolService;
import org.apache.hugegraph.service.auth.AuthModeService;
import org.apache.hugegraph.structure.version.Versions;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class ConfigControllerTest {

    @Test
    public void testStandaloneConfigReadsSingleLiveApiVersionForCapabilities()
            throws IOException {
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        AtomicBoolean failProbe = new AtomicBoolean();
        AtomicInteger versionCalls = new AtomicInteger();
        List<String> requests = new CopyOnWriteArrayList<>();
        server.createContext("/", exchange -> {
            String path = exchange.getRequestURI().getPath();
            requests.add(path);
            switch (path) {
                case "/versions":
                    int call = versionCalls.getAndIncrement();
                    if (call > 0 && failProbe.get()) {
                        reply(exchange, 503, "{}");
                        break;
                    }
                    String apiVersion = call == 0 ? "0.66" : call == 1 ? "0.67" : "0.73";
                    String coreVersion = call == 0 ? "1.8.0" : "1.5.0";
                    reply(exchange, 200, "{\"versions\":{\"api\":\"" + apiVersion +
                                         "\",\"core\":\"" + coreVersion + "\"}}");
                    break;
                case "/graphspaces/DEFAULT/graphs":
                    reply(exchange, 200, "{\"graphs\":[]}");
                    break;
                default:
                    reply(exchange, 404, "{}");
            }
        });
        server.start();
        try {
            String url = "http://127.0.0.1:" + server.getAddress().getPort();
            HugeConfig config = Mockito.mock(HugeConfig.class);
            Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
            AuthModeService authMode = Mockito.mock(AuthModeService.class);
            Mockito.when(authMode.update(false)).thenReturn(false);
            ConfigController controller = new ConfigController() {
                @Override
                protected HugeClient createUnauthClient() {
                    versionCalls.set(0);
                    HugeClient client = HugeClient.builder(url, "DEFAULT", null, true).build();
                    // Track the controller's own probes separately from client construction.
                    versionCalls.set(1);
                    requests.clear();
                    return client;
                }
            };
            ReflectionTestUtils.setField(controller, "config", config);
            ReflectionTestUtils.setField(controller, "hugeClientPoolService",
                                         new HugeClientPoolService());
            ReflectionTestUtils.setField(controller, "authModeService", authMode);

            Map<String, Object> result = controller.getConfig();

            Assert.assertEquals(List.of("/graphspaces/DEFAULT/graphs", "/versions"), requests);
            Assert.assertEquals(Map.of("pd_enabled", false,
                                       "server_capabilities_verified", true,
                                       "auth_enabled", false,
                                       "graph_create_enabled", true,
                                       "schema_clone_enabled", false,
                                       "cypher_enabled", false), result);

            failProbe.set(true);
            result = controller.getConfig();

            Assert.assertEquals(List.of("/graphspaces/DEFAULT/graphs", "/versions"), requests);
            Assert.assertEquals(Map.of("pd_enabled", false,
                                       "server_capabilities_verified", false,
                                       "auth_enabled", false,
                                       "graph_create_enabled", false,
                                       "schema_clone_enabled", false,
                                       "cypher_enabled", false), result);
        } finally {
            server.stop(0);
        }
    }

    private static void reply(HttpExchange exchange, int status, String json) throws IOException {
        byte[] body = json.getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.sendResponseHeaders(status, body.length);
        try (OutputStream output = exchange.getResponseBody()) {
            output.write(body);
        }
    }

    @Test
    public void testPdConfigUsesDiscoveredServerCapabilities() {
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        HugeClient client = Mockito.mock(HugeClient.class);
        VersionManager versionManager = stubVersionResponse(client, "0.72", "1.8.0");
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(client.isServerAuthEnabled()).thenReturn(false);
        Mockito.when(authMode.update(false)).thenReturn(false);

        ConfigController controller = new ConfigController() {
            @Override
            protected HugeClient createUnauthClient() {
                return client;
            }
        };
        ReflectionTestUtils.setField(controller, "config", config);
        ReflectionTestUtils.setField(controller, "hugeClientPoolService",
                                     new HugeClientPoolService());
        ReflectionTestUtils.setField(controller, "authModeService", authMode);

        Map<String, Object> result = controller.getConfig();

        Assert.assertEquals(Map.of("pd_enabled", true,
                                   "server_capabilities_verified", true,
                                   "auth_enabled", false,
                                   "graph_create_enabled", true,
                                   "schema_clone_enabled", false,
                                   "cypher_enabled", true), result);
        Mockito.verify(versionManager).getVersions();
        Mockito.verify(client).close();
    }

    @Test
    public void testPdConfigRetriesAfterAuthProbeFailure() {
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        ConfigController controller = new ConfigController() {
            @Override
            protected HugeClient createUnauthClient() {
                throw new IllegalStateException("server unavailable");
            }
        };
        ReflectionTestUtils.setField(controller, "config", config);
        ReflectionTestUtils.setField(controller, "hugeClientPoolService",
                                     new HugeClientPoolService());
        ReflectionTestUtils.setField(controller, "authModeService", authMode);

        Map<String, Object> result = controller.getConfig();

        Assert.assertEquals(Map.of("pd_enabled", true,
                                   "server_capabilities_verified", false,
                                   "auth_enabled", true,
                                   "graph_create_enabled", false,
                                   "schema_clone_enabled", false,
                                   "cypher_enabled", false), result);
    }

    @Test
    public void testBootstrapConfigDoesNotExposeBackendUrl() {
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        HugeClient client = Mockito.mock(HugeClient.class);
        stubVersionResponse(client, "0.66", "1.5.0");
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(client.isServerAuthEnabled()).thenReturn(false);
        Mockito.when(authMode.update(false)).thenReturn(false);

        ConfigController controller = new ConfigController() {
            @Override
            protected HugeClient createUnauthClient() {
                return client;
            }
        };
        ReflectionTestUtils.setField(controller, "config", config);
        ReflectionTestUtils.setField(controller, "hugeClientPoolService",
                                     new HugeClientPoolService());
        ReflectionTestUtils.setField(controller, "authModeService", authMode);

        Map<String, Object> result = controller.getConfig();

        Assert.assertEquals(Map.of("pd_enabled", false,
                                   "server_capabilities_verified", true,
                                   "auth_enabled", false,
                                   "graph_create_enabled", false,
                                   "schema_clone_enabled", false,
                                   "cypher_enabled", false), result);
        Mockito.verify(config, Mockito.never()).get(HubbleOptions.SERVER_URL);
        Mockito.verify(client).close();
    }

    @Test
    public void testStandaloneConfigExposesServerCapabilities() {
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        HugeClient client = Mockito.mock(HugeClient.class);
        stubVersionResponse(client, "0.73", "1.8.0");
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(client.isServerAuthEnabled()).thenReturn(true);
        Mockito.when(authMode.update(true)).thenReturn(true);

        ConfigController controller = new ConfigController() {
            @Override
            protected HugeClient createUnauthClient() {
                return client;
            }
        };
        ReflectionTestUtils.setField(controller, "config", config);
        ReflectionTestUtils.setField(controller, "hugeClientPoolService",
                                     new HugeClientPoolService());
        ReflectionTestUtils.setField(controller, "authModeService", authMode);

        Map<String, Object> result = controller.getConfig();

        Assert.assertEquals(Map.of("pd_enabled", false,
                                   "server_capabilities_verified", true,
                                   "auth_enabled", true,
                                   "graph_create_enabled", true,
                                   "schema_clone_enabled", true,
                                   "cypher_enabled", true), result);
        Mockito.verify(client).close();
    }

    @Test
    public void testStandaloneConfigSurvivesCapabilityProbeFailure() {
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        ConfigController controller = new ConfigController() {
            @Override
            protected HugeClient createUnauthClient() {
                throw new IllegalStateException("server unavailable");
            }
        };
        ReflectionTestUtils.setField(controller, "config", config);
        ReflectionTestUtils.setField(controller, "hugeClientPoolService",
                                     new HugeClientPoolService());
        ReflectionTestUtils.setField(controller, "authModeService", authMode);

        Map<String, Object> result = controller.getConfig();

        Assert.assertEquals(Map.of("pd_enabled", false,
                                   "server_capabilities_verified", false,
                                   "auth_enabled", true,
                                   "graph_create_enabled", false,
                                   "schema_clone_enabled", false,
                                   "cypher_enabled", false), result);
    }

    private static VersionManager stubVersionResponse(HugeClient client, String api, String core) {
        VersionManager versionManager = Mockito.mock(VersionManager.class);
        Versions versions = Mockito.mock(Versions.class);
        Mockito.when(client.versionManager()).thenReturn(versionManager);
        Mockito.when(versionManager.getVersions()).thenReturn(versions);
        Mockito.when(versions.get("api")).thenReturn(api);
        Mockito.when(versions.get("core")).thenReturn(core);
        return versionManager;
    }
}
