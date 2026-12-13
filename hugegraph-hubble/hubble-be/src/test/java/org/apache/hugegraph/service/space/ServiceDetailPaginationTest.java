/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.service.space;

import java.io.IOException;
import java.net.InetSocketAddress;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.function.Function;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.factory.PDHugeClientFactory;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.structure.space.HStoreNodeInfo;
import org.apache.hugegraph.structure.space.OLTPService;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.test.util.ReflectionTestUtils;

import com.baomidou.mybatisplus.core.metadata.IPage;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class ServiceDetailPaginationTest {

    private static final String STORES = "/hstore";
    private static final String SERVICES = "/graphspaces/SPACE/services";
    private static final String CONFIGS = "/graphspaces/SPACE/configs/rest";

    private final List<String> requests = new CopyOnWriteArrayList<>();
    private final ObjectMapper json = new ObjectMapper();
    private HttpServer server;
    private HugeClient client;
    private volatile String unavailable;

    @Before
    public void openFixture() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/versions", exchange -> this.reply(exchange, 200,
                Map.of("versions", Map.of("core", "1.8.0", "api", "0.72.0.0"))));
        this.server.createContext(STORES, this::resources);
        this.server.createContext(SERVICES, this::resources);
        this.server.createContext(CONFIGS, this::resources);
        this.server.start();
        String endpoint = "http://127.0.0.1:" + this.server.getAddress().getPort();
        this.client = HugeClient.builder(endpoint, "SPACE", null).graphRequired(false).build();
    }

    @After
    public void closeFixture() {
        try {
            if (this.client != null) {
                this.client.close();
            }
        } finally {
            if (this.server != null) {
                this.server.stop(0);
            }
        }
    }

    @Test
    public void testStoreReadsOnlyPageAndKeepsOnPageErrors() {
        HStoreService service = new HStoreService();
        this.unavailable = STORES + "/5";

        assertPage(service.listPage(this.client, 2, 2), HStoreNodeInfo::id,
                   2, 2, 5, List.of("3", "4"));
        this.assertRequests(STORES, STORES + "/3", STORES + "/4");

        assertPage(service.listPage(this.client, 4, 2), HStoreNodeInfo::id, 4, 2, 5, List.of());
        this.assertRequests(STORES);

        ServerException error = (ServerException) Assert.assertThrows(ServerException.class,
                () -> service.listPage(this.client, 3, 2));
        Assert.assertEquals(404, error.status());
        this.assertRequests(STORES, STORES + "/5");

        this.unavailable = null;
        assertPage(service.listPage(this.client, 2, -1), HStoreNodeInfo::id,
                   2, 5, 5, List.of("1", "2", "3", "4", "5"));
        this.assertRequests(STORES, STORES + "/1", STORES + "/2", STORES + "/3",
                            STORES + "/4", STORES + "/5");
    }

    @Test
    public void testOltpPagesFilteredNamesBeforeDetailsAndDiscovery() {
        PDHugeClientFactory pd = Mockito.mock(PDHugeClientFactory.class);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        Mockito.when(pd.getURLs(Mockito.eq("cluster"), Mockito.eq("SPACE"), Mockito.anyString()))
               .thenReturn(List.of("http://node", "http://node"));
        OLTPServerService service = new OLTPServerService();
        service.cluster = "cluster";
        service.pdHugeClientFactory = pd;
        ReflectionTestUtils.setField(service, "config", config);
        this.unavailable = SERVICES + "/service-05";

        IPage<Object> page = service.queryPage(this.client, "service-", 2, 2);
        assertPage(page, value -> ((OLTPService) value).getName(),
                   2, 2, 5, List.of("service-03", "service-04"));
        this.assertRequests(SERVICES, SERVICES + "/service-03", CONFIGS + "/service-03",
                            SERVICES + "/service-04", CONFIGS + "/service-04");
        for (Object value : page.getRecords()) {
            OLTPService details = (OLTPService) value;
            Assert.assertEquals(List.of("http://node"), details.getUrls());
            Assert.assertEquals(1, details.getRunning());
            Assert.assertEquals(OLTPService.ServiceStatus.RUNNING, details.getStatus());
            Assert.assertEquals(Map.of("source", details.getName()), details.getConfigs());
        }

        assertPage(service.queryPage(this.client, "missing", 1, 2),
                   value -> ((OLTPService) value).getName(), 1, 2, 0, List.of());
        this.assertRequests(SERVICES);

        ServerException error = (ServerException) Assert.assertThrows(ServerException.class,
                () -> service.queryPage(this.client, "service-", 3, 2));
        Assert.assertEquals(404, error.status());
        this.assertRequests(SERVICES, SERVICES + "/service-05");

        Mockito.verify(pd).getURLs("cluster", "SPACE", "service-03");
        Mockito.verify(pd).getURLs("cluster", "SPACE", "service-04");
        Mockito.verifyNoMoreInteractions(pd);
    }

    private static <T> void assertPage(IPage<T> page, Function<T, String> name,
                                       long current, long size, long total, List<String> expected) {
        Assert.assertEquals(current, page.getCurrent());
        Assert.assertEquals(size, page.getSize());
        Assert.assertEquals(total, page.getTotal());
        Assert.assertEquals((total + size - 1) / size, page.getPages());
        Assert.assertEquals(expected, page.getRecords().stream().map(name).toList());
    }

    private void assertRequests(String... expected) {
        Assert.assertEquals(List.of(expected), new ArrayList<>(this.requests));
        this.requests.clear();
    }

    private void resources(HttpExchange exchange) throws IOException {
        String path = exchange.getRequestURI().getPath();
        this.requests.add(path);
        if (path.equals(this.unavailable)) {
            this.reply(exchange, 404, Map.of("message", "Details unavailable"));
            return;
        }
        String prefix = exchange.getHttpContext().getPath();
        String name = path.substring(path.lastIndexOf('/') + 1);
        Object response = switch (prefix) {
            case STORES -> path.equals(STORES) ? Map.of("nodes", List.of("4", "1", "3", "2", "5")) :
                           Map.of("id", name);
            case SERVICES -> path.equals(SERVICES) ? Map.of("services", List.of(
                    "service-04", "outside", "service-01", "service-03", "service-05", "service-02")) :
                    Map.of("name", name, "deployment_type", "MANUAL");
            case CONFIGS -> Map.of("source", name);
            default -> throw new IllegalStateException("Unexpected fixture path");
        };
        this.reply(exchange, 200, response);
    }

    private void reply(HttpExchange exchange, int status, Object data) throws IOException {
        try (exchange) {
            byte[] response = this.json.writeValueAsBytes(data);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, response.length);
            exchange.getResponseBody().write(response);
        }
    }
}
