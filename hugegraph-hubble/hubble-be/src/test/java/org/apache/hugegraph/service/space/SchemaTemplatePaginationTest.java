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
import java.util.Collections;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.stream.Collectors;
import java.util.stream.IntStream;

import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

import com.baomidou.mybatisplus.core.metadata.IPage;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class SchemaTemplatePaginationTest {

    private static final String SPACE_PATH = "/graphspaces/SPACE/schematemplates";
    private static final String OTHER_PATH = "/graphspaces/OTHER/schematemplates";
    private static final String SCHEMA = "schema.propertyKey(\"name\").asText().create()";
    private static final String OTHER_SCHEMA = "schema.propertyKey(\"other\").asText().create()";
    private static final List<String> NAMES = IntStream.rangeClosed(1, 51)
            .mapToObj(i -> String.format(Locale.ROOT, "template-%02d", i))
            .collect(Collectors.toList());

    private final SchemaTemplateService service = new SchemaTemplateService();
    private final ObjectMapper json = new ObjectMapper();
    private final List<String> names = new CopyOnWriteArrayList<>(NAMES);
    private final List<String> requests = new CopyOnWriteArrayList<>();
    private volatile String unavailable;
    private HttpServer server;
    private HugeClient client;

    @Before
    public void openFixture() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/versions", exchange -> reply(exchange, 200,
                Map.of("versions", Map.of("core", "1.8.0", "api", "0.72.0.0"))));
        this.server.createContext(SPACE_PATH, this::templates);
        this.server.createContext(OTHER_PATH, this::templates);
        this.server.start();
        String url = "http://127.0.0.1:" + this.server.getAddress().getPort();
        this.client = HugeClient.builder(url, "SPACE", null).graphRequired(false).build();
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
    public void testReadsOnlyTheRequestedPageAndPreservesOrderAndTotal() {
        assertPage(this.service.queryPage(this.client, "", 1, 20),
                   1, 20, 51, NAMES.subList(0, 20));
        assertRequests(SPACE_PATH, NAMES.subList(0, 20));

        assertPage(this.service.queryPage(this.client, "", 6, 10),
                   6, 10, 51, List.of("template-51"));
        assertRequests(SPACE_PATH, List.of("template-51"));

        this.client.schemaTemplateManager().deleteSchemaTemplate("template-51");
        assertPage(this.service.queryPage(this.client, "", 6, 10),
                   6, 10, 50, Collections.emptyList());
        assertRequests(SPACE_PATH, Collections.emptyList());

        assertPage(this.service.queryPage(this.client, "", 5, 10),
                   5, 10, 50, NAMES.subList(40, 50));
        assertRequests(SPACE_PATH, NAMES.subList(40, 50));
    }

    @Test
    public void testFiltersBeforePaginationAndKeepsAllRecordsMode() {
        assertPage(this.service.queryPage(this.client, "-1", 2, 3),
                   2, 3, 10, List.of("template-13", "template-14", "template-15"));
        assertRequests(SPACE_PATH, List.of("template-13", "template-14", "template-15"));

        assertPage(this.service.queryPage(this.client, "", 2, -1), 2, 51, 51, NAMES);
        assertRequests(SPACE_PATH, NAMES);

        assertPage(this.service.queryPage(this.client, "missing", 1, 10),
                   1, 10, 0, Collections.emptyList());
        assertRequests(SPACE_PATH, Collections.emptyList());
    }

    @Test
    public void testReadsSameNameFromTheSelectedGraphSpace() {
        IPage<Map> page = this.service.queryPage(this.client, "template-01", 1, 10);
        assertPage(page, 1, 10, 1, List.of("template-01"));
        Assert.assertEquals(SCHEMA, page.getRecords().get(0).get("schema"));
        assertRequests(SPACE_PATH, List.of("template-01"));

        this.client.assignGraph("OTHER", null);
        page = this.service.queryPage(this.client, "template-01", 1, 10);
        assertPage(page, 1, 10, 1, List.of("template-01"));
        Assert.assertEquals(OTHER_SCHEMA, page.getRecords().get(0).get("schema"));
        assertRequests(OTHER_PATH, List.of("template-01"));
    }

    @Test
    public void testSurfacesCurrentPageErrorsWithoutReadingOffPageDetails() {
        this.unavailable = "template-51";
        assertPage(this.service.queryPage(this.client, "", 1, 1),
                   1, 1, 51, List.of("template-01"));
        assertRequests(SPACE_PATH, List.of("template-01"));

        ServerException error = (ServerException) Assert.assertThrows(ServerException.class,
                () -> this.service.queryPage(this.client, "", 6, 10));
        Assert.assertEquals(404, error.status());
        Assert.assertEquals("Template unavailable", error.getMessage());
        assertRequests(SPACE_PATH, List.of("template-51"));
    }

    private static void assertPage(IPage<Map> page, long current, long size,
                                   long total, List<String> expected) {
        Assert.assertEquals(current, page.getCurrent());
        Assert.assertEquals(size, page.getSize());
        Assert.assertEquals(total, page.getTotal());
        Assert.assertEquals((total + size - 1) / size, page.getPages());
        Assert.assertEquals(expected, page.getRecords().stream()
                                          .map(record -> record.get("name"))
                                          .collect(Collectors.toList()));
    }

    private void assertRequests(String prefix, List<String> details) {
        List<String> expected = new ArrayList<>();
        expected.add(prefix);
        details.forEach(name -> expected.add(prefix + "/" + name));
        Assert.assertEquals(expected, this.requests);
        this.requests.clear();
    }

    private void templates(HttpExchange exchange) throws IOException {
        String prefix = exchange.getHttpContext().getPath();
        String path = exchange.getRequestURI().getPath();
        if (path.equals(prefix)) {
            List<String> reversed = new ArrayList<>(this.names);
            Collections.reverse(reversed);
            this.requests.add(path);
            reply(exchange, 200, Map.of("schema_templates", reversed));
            return;
        }
        String name = path.substring(prefix.length() + 1);
        if ("DELETE".equals(exchange.getRequestMethod()) && this.names.remove(name)) {
            try (exchange) {
                exchange.sendResponseHeaders(204, -1);
            }
            return;
        }
        this.requests.add(path);
        if (!this.names.contains(name) || name.equals(this.unavailable)) {
            reply(exchange, 404, Map.of("message", "Template unavailable"));
            return;
        }
        String schema = prefix.equals(SPACE_PATH) ? SCHEMA : OTHER_SCHEMA;
        reply(exchange, 200, Map.of("name", name, "schema", schema));
    }

    private void reply(HttpExchange exchange, int status, Object body) throws IOException {
        try (exchange) {
            byte[] bytes = this.json.writeValueAsBytes(body);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, bytes.length);
            exchange.getResponseBody().write(bytes);
        }
    }
}
