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

import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;

import org.apache.hugegraph.api.space.ServiceOptionAPI;
import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.driver.ServiceManager;
import org.apache.hugegraph.structure.space.OLTPService;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

import com.sun.net.httpserver.HttpServer;

public class ServiceManagerTest {

    private final List<String> requests = new CopyOnWriteArrayList<>();
    private HttpServer server;
    private RestClient client;
    private ServiceManager services;

    @Before
    public void setup() throws Exception {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", exchange -> {
            try (exchange) {
                String method = exchange.getRequestMethod();
                String path = exchange.getRequestURI().getPath();
                this.requests.add(method + " " + path);
                exchange.getRequestBody().readAllBytes();
                String json = switch (method + " " + path) {
                    case "GET /graphspaces/tenant/services/sample" -> "{\"name\":\"sample\"}";
                    case "GET /graphspaces/tenant/configs/rest/sample" -> "{\"example.option\":\"value\"}";
                    case "GET /contract-test/service-options" -> "[\"option\"]";
                    default -> "{}";
                };
                byte[] response = json.getBytes(StandardCharsets.UTF_8);
                exchange.getResponseHeaders().set("Content-Type", "application/json");
                exchange.sendResponseHeaders(200, response.length);
                exchange.getResponseBody().write(response);
            }
        });
        this.server.start();
        String endpoint = "http://127.0.0.1:" + this.server.getAddress().getPort();
        this.client = new RestClient(endpoint, "", "", 2);
        this.client.setSupportGs(true);
        this.services = new ServiceManager(this.client, "tenant");
    }

    @After
    public void teardown() {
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
    public void testDeleteWithNullConfirmationSendsNoRequests() {
        Assert.assertThrows(NullPointerException.class, () -> this.services.delService("sample", null));
        Assert.assertEquals(List.of(), this.requests);
    }

    @Test
    public void testDeleteWithNullNameSendsNoRequests() {
        Assert.assertThrows(NullPointerException.class, () -> this.services.delService(null, "confirm"));
        Assert.assertEquals(List.of(), this.requests);
    }

    @Test
    public void testUpdateWithNullNameSendsNoRequests() {
        for (OLTPService.DepleymentType deployment :
                List.of(OLTPService.DepleymentType.MANUAL, OLTPService.DepleymentType.K8S)) {
            OLTPService service = service(deployment);
            service.setName(null);

            Assert.assertThrows(NullPointerException.class, () -> this.services.updateService(service));
            Assert.assertEquals(List.of(), this.requests);
        }
    }

    @Test
    public void testUpdateWithNullConfigSendsNoRequests() {
        OLTPService service = service(OLTPService.DepleymentType.MANUAL);
        service.setConfigs(null);

        Assert.assertThrows(NullPointerException.class, () -> this.services.updateService(service));
        Assert.assertEquals(List.of(), this.requests);
    }

    @Test
    public void testUpdateWithValidConfigKeepsScopedRequestSequence() {
        OLTPService result = this.services.updateService(service(OLTPService.DepleymentType.K8S));

        Assert.assertEquals("sample", result.getName());
        Assert.assertEquals(Map.of("example.option", "value"), result.getConfigs());
        Assert.assertEquals(List.of(
                "PUT /graphspaces/tenant/configs/rest/sample",
                "DELETE /graphspaces/tenant/configs/rest/sample",
                "DELETE /graphspaces/tenant/services/sample",
                "POST /graphspaces/tenant/configs/rest",
                "POST /graphspaces/tenant/services",
                "GET /graphspaces/tenant/services/sample",
                "GET /graphspaces/tenant/configs/rest/sample"), this.requests);
    }

    @Test
    @SuppressWarnings("deprecation")
    public void testUnroutedServiceOptionsSendNoRequests() {
        ServiceOptionAPI options = new ServiceOptionAPI(this.client);

        Assert.assertThrows(IllegalStateException.class, options::get);
        Assert.assertEquals(List.of(), this.requests);
    }

    @Test
    @SuppressWarnings("deprecation")
    public void testServiceOptionsSubclassCanProvideRoute() {
        ServiceOptionAPI options = new RoutedServiceOptions(this.client);

        Assert.assertEquals(List.of("option"), options.get());
        Assert.assertEquals(List.of("GET /contract-test/service-options"), this.requests);
    }

    private static OLTPService service(OLTPService.DepleymentType type) {
        OLTPService service = new OLTPService();
        service.setName("sample");
        service.setDepleymentType(type);
        service.setConfigs(Map.of("example.option", "value"));
        return service;
    }

    @SuppressWarnings("deprecation")
    private static class RoutedServiceOptions extends ServiceOptionAPI {

        RoutedServiceOptions(RestClient client) {
            super(client);
            this.path("contract-test/service-options");
        }
    }
}
