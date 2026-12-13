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

package org.apache.hugegraph.controller.saas;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import java.net.InetSocketAddress;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.util.Collections;
import java.util.HashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.BiFunction;

import org.apache.hugegraph.api.graph.GraphMetricsAPI.TypeCount;
import org.apache.hugegraph.api.graph.GraphMetricsAPI.TypeCounts;
import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.saas.GraphMetricsController.EvCountEntity;
import org.apache.hugegraph.controller.saas.GraphMetricsController.SchemaCount;
import org.apache.hugegraph.controller.saas.GraphMetricsController.SchemaMetrics;
import org.apache.hugegraph.driver.AuthManager;
import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.GraphSpaceManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.handler.CustomInterceptor;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.LoginInterceptor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.HugeClientPoolService;
import org.apache.hugegraph.service.graphs.GraphsService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.apache.hugegraph.structure.space.GraphSpace;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.http.HttpStatus;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.MockHttpServletRequestBuilder;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import com.sun.net.httpserver.HttpServer;

public class GraphSpaceMetricsControllerTest {

    private static final String SPACE = "DEFAULT";

    @Test
    public void testHistoryEndpointsDistinguishEmptyDataFromUpstreamFailure() throws Exception {
        AtomicReference<Integer> code = new AtomicReference<>(200);
        AtomicReference<String> body = new AtomicReference<>("{\"type_counts\":{}}");
        AtomicBoolean closeWithoutResponse = new AtomicBoolean();
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        String upstreamPath = "/graphspaces/DEFAULT/graphs/first/metrics/typecount";
        server.createContext(upstreamPath, exchange -> {
            if (closeWithoutResponse.get()) {
                exchange.close();
                return;
            }
            byte[] payload = body.get().getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(code.get(), payload.length);
            try (exchange) {
                exchange.getResponseBody().write(payload);
            }
        });
        RestClient rest = new RestClient("http://127.0.0.1:" + server.getAddress().getPort(),
                                         (String) null, 2);
        server.start();
        try {
            rest.setSupportGs(true);
            GraphManager manager = new GraphManager(rest, SPACE, "first");
            MockMvc mvc = historyMvc(manager);
            String spaceMetrics = "/api/v1.3/graphspaces/DEFAULT/metrics";
            String graphMetrics = "/api/v1.3/graphspaces/DEFAULT/graphs/first/metrics";
            String[] elementEndpoints = {spaceMetrics + "/element", graphMetrics + "/element"};
            String[] allEndpoints = {elementEndpoints[0], elementEndpoints[1],
                                     spaceMetrics + "/schema", graphMetrics + "/schema",
                                     graphMetrics + "/element/schema"};

            mvc.perform(get(URI.create("/api/v1.3//graphspaces/DEFAULT/metrics/element"))
                        .param("from", "20260101").param("to", "20260102"))
               .andExpect(status().isOk());

            for (String emptyBody : List.of("{\"type_counts\":{}}", "{\"type_counts\":null}")) {
                body.set(emptyBody);
                for (String endpoint : elementEndpoints) {
                    mvc.perform(get(endpoint).param("from", "20260101").param("to", "20260102"))
                       .andExpect(status().isOk())
                       .andExpect(jsonPath("$.data.length()").value(0));
                }
                mvc.perform(get(graphMetrics + "/element/schema").param("from", "20260101")
                            .param("to", "20260102").param("type", "vertex").param("schema", "person"))
                   .andExpect(status().isOk())
                   .andExpect(jsonPath("$.data.count_by_schema.length()").value(0));
            }

            for (Map.Entry<Integer, Integer> expected : Map.of(401, 401, 403, 403, 404, 502,
                                                               503, 502).entrySet()) {
                code.set(expected.getKey());
                body.set("{\"message\":\"private-history-upstream\",\"exception\":\"TestFailure\"}");
                for (String endpoint : allEndpoints) {
                    String response = mvc.perform(get(endpoint).param("from", "20260101")
                                          .param("to", "20260102").param("type", "vertex")
                                          .param("schema", "person"))
                                         .andExpect(status().is(expected.getValue()))
                                         .andExpect(jsonPath("$.status").value(expected.getValue()))
                                         .andExpect(jsonPath("$.message").isNotEmpty())
                                         .andReturn().getResponse().getContentAsString();
                    Assert.assertFalse(response.contains("private-history-upstream"));
                }
                Assert.assertNull(manager.getTypeCounts("20260101", "20260102"));
            }

            code.set(200);
            body.set("null");
            mvc.perform(get(graphMetrics + "/element").param("from", "20260101").param("to", "20260102"))
               .andExpect(status().isBadGateway())
               .andExpect(jsonPath("$.status").value(502));

            closeWithoutResponse.set(true);
            for (String endpoint : elementEndpoints) {
                mvc.perform(get(endpoint).param("from", "20260101").param("to", "20260102"))
                   .andExpect(status().isBadGateway())
                   .andExpect(jsonPath("$.message").value("metrics.history.unavailable"));
            }
        } finally {
            server.stop(0);
            rest.close();
        }
    }

    @Test
    public void testBothRouteFormsRequireLoginAndGraphSpaceMembership() throws Exception {
        GraphManager manager = Mockito.mock(GraphManager.class);
        Mockito.when(manager.getTypeCountsOrThrow("20260101", "20260102")).thenReturn(new TypeCounts());
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        GraphSpace restricted = new GraphSpace(SPACE);
        restricted.setAuth(true);
        GraphSpaceManager spaces = Mockito.mock(GraphSpaceManager.class);
        Mockito.when(spaces.getGraphSpace(SPACE)).thenReturn(restricted);
        HugeClient allowed = scopedClient(spaces, manager);
        Mockito.when(allowed.auth().isSpaceMember(SPACE)).thenReturn(true);
        HugeClient denied = scopedClient(spaces, Mockito.mock(GraphManager.class));
        HugeClientPoolService pool = Mockito.mock(HugeClientPoolService.class);
        GraphsService graphs = Mockito.mock(GraphsService.class);
        Mockito.when(graphs.listGraphNames(allowed, SPACE, "")).thenReturn(Collections.singleton("first"));

        GraphMetricsController graphMetrics = new GraphMetricsController();
        GraphSpaceMetricsController spaceMetrics = new GraphSpaceMetricsController();
        ReflectionTestUtils.setField(graphMetrics, "config", config);
        ReflectionTestUtils.setField(spaceMetrics, "config", config);
        ReflectionTestUtils.setField(spaceMetrics, "g", graphs);
        CustomInterceptor scope = new CustomInterceptor();
        ReflectionTestUtils.setField(scope, "config", config);
        ReflectionTestUtils.setField(scope, "graphSpaceService", new GraphSpaceService());
        ReflectionTestUtils.setField(scope, "hugeClientPoolService", pool);
        MockMvc mvc = MockMvcBuilders.standaloneSetup(graphMetrics, spaceMetrics)
                                    .addMappedInterceptors(new String[]{"/api/**"},
                                                           scope, new LoginInterceptor())
                                    .setControllerAdvice(historyErrors(), new ResponseAdvisor())
                                    .build();
        for (String graph : new String[]{null, "first"}) {
            Mockito.when(pool.createAuthClient(SPACE, graph, "allowed")).thenReturn(allowed);
            Mockito.when(pool.createAuthClient(SPACE, graph, "denied")).thenReturn(denied);
            String graphScope = graph == null ? "" : "/graphs/" + graph;
            for (String separator : List.of("/", "//")) {
                URI uri = URI.create("/api/v1.3" + separator + "graphspaces/" + SPACE +
                                     graphScope + "/metrics/element");
                mvc.perform(historyRequest(uri))
                   .andExpect(status().isUnauthorized());
                mvc.perform(historyRequest(uri).sessionAttr(Constant.USERNAME_KEY, "member")
                                               .sessionAttr(Constant.TOKEN_KEY, "allowed"))
                   .andExpect(status().isOk())
                   .andExpect(jsonPath("$.data.length()").value(0));
                mvc.perform(historyRequest(uri).sessionAttr(Constant.USERNAME_KEY, "nonmember")
                                               .sessionAttr(Constant.TOKEN_KEY, "denied"))
                   .andExpect(status().isNotFound());
            }
            Mockito.verify(pool, Mockito.times(2)).createAuthClient(SPACE, graph, "allowed");
            Mockito.verify(pool, Mockito.times(2)).createAuthClient(SPACE, graph, "denied");
        }
        Mockito.verify(denied, Mockito.never()).graph();
        Mockito.verifyNoMoreInteractions(pool);
    }

    private static HugeClient scopedClient(GraphSpaceManager spaces, GraphManager graph) {
        HugeClient client = Mockito.mock(HugeClient.class);
        Mockito.when(client.graphSpace()).thenReturn(spaces);
        Mockito.when(client.graph()).thenReturn(graph);
        Mockito.when(client.auth()).thenReturn(Mockito.mock(AuthManager.class));
        return client;
    }

    private static MockHttpServletRequestBuilder historyRequest(URI uri) {
        return get(uri).param("from", "20260101").param("to", "20260102");
    }

    private static MockMvc historyMvc(GraphManager manager) {
        HugeClient client = Mockito.mock(HugeClient.class);
        Mockito.when(client.graph()).thenReturn(manager);
        SchemaManager schema = Mockito.mock(SchemaManager.class);
        Mockito.when(schema.getVertexLabel("person")).thenReturn(new VertexLabel("person"));
        Mockito.when(client.schema()).thenReturn(schema);
        GraphsService graphs = Mockito.mock(GraphsService.class);
        Mockito.when(graphs.listGraphNames(client, SPACE, "")).thenReturn(Collections.singleton("first"));
        GraphSpaceMetricsController spaceMetrics = new GraphSpaceMetricsController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return client;
            }
        };
        ReflectionTestUtils.setField(spaceMetrics, "g", graphs);
        GraphMetricsController graphMetrics = new GraphMetricsController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return client;
            }
        };
        return MockMvcBuilders.standaloneSetup(graphMetrics, spaceMetrics)
                              .setControllerAdvice(historyErrors(), new ResponseAdvisor())
                              .build();
    }

    private static ExceptionAdvisor historyErrors() {
        ExceptionAdvisor errors = new ExceptionAdvisor();
        ReflectionTestUtils.setField(errors, "messageSourceHandler", new MessageSourceHandler() {
            @Override
            public String getMessage(String message, Object... args) {
                return message;
            }
        });
        return errors;
    }

    @Test
    public void testSchemaGrowthUsesAllGraphsInEitherOrder() {
        for (List<String> order : List.of(List.of("first", "second"),
                                          List.of("second", "first"))) {
            GraphSpaceMetricsController controller = controller(
                    order, GraphSpaceMetricsControllerTest::completeSchemaHistory);
            SchemaMetrics result = (SchemaMetrics) controller.schemaMetrics(SPACE);

            Assert.assertEquals(new SchemaCount<>(2, 2, 2, 4), result.getItemCount());
            Assert.assertEquals(new SchemaCount<>(1.0, -0.5, 0.5, 0.5),
                                result.getWeeklyGrowthRate());
        }
    }

    @Test
    public void testEmptyGraphSpaceHasZeroSchemaGrowth() {
        GraphSpaceMetricsController controller = controller(List.of(), (graph, from) -> {
            throw new AssertionError("An empty graph space has no graph history to request");
        });
        SchemaMetrics result = (SchemaMetrics) controller.schemaMetrics(SPACE);

        Assert.assertEquals(new SchemaCount<>(0, 0, 0, 0), result.getItemCount());
        Assert.assertEquals(new SchemaCount<>(0.0, 0.0, 0.0, 0.0), result.getWeeklyGrowthRate());
    }

    @Test
    public void testSchemaGrowthIsUnknownWhenOneGraphHasNoHistory() {
        GraphSpaceMetricsController controller = controller(
                List.of("second", "first"), (graph, from) -> "first".equals(graph) ?
                        completeSchemaHistory(graph, from) : new TypeCounts());
        SchemaMetrics result = (SchemaMetrics) controller.schemaMetrics(SPACE);

        Assert.assertEquals(new SchemaCount<>(2, 2, 2, 4), result.getItemCount());
        Assert.assertEquals(new SchemaCount<>(null, null, null, null), result.getWeeklyGrowthRate());
    }

    @Test
    public void testSchemaGrowthIsUnknownWhenOneGraphMissesADay() {
        for (List<String> order : List.of(List.of("first", "second"),
                                          List.of("second", "first"))) {
            GraphSpaceMetricsController controller = controller(order, (graph, from) -> {
                TypeCounts complete = completeSchemaHistory(graph, from);
                if ("second".equals(graph)) {
                    complete.getTypeCounts().remove(GraphMetricsController.getRangeDate(from, 1).get(1));
                }
                return complete;
            });
            SchemaMetrics result = (SchemaMetrics) controller.schemaMetrics(SPACE);

            Assert.assertEquals(new SchemaCount<>(2, 2, 2, 4), result.getItemCount());
            Assert.assertEquals(new SchemaCount<>(null, null, null, null), result.getWeeklyGrowthRate());
        }
    }

    @Test
    public void testSchemaMetricsRejectUnavailableHistory() {
        GraphSpaceMetricsController controller = controller(
                List.of("first", "second"),
                (graph, from) -> "first".equals(graph) ? history(graph, from) : null);

        ExternalException exception = (ExternalException) Assert.assertThrows(
                ExternalException.class, () -> controller.schemaMetrics(SPACE));
        Assert.assertEquals(HttpStatus.BAD_GATEWAY.value(), exception.status());
    }

    @Test
    public void testElementMetricsRejectUnavailableHistory() {
        GraphSpaceMetricsController controller = controller(
                List.of("first", "second"),
                (graph, from) -> "first".equals(graph) ? history(graph, from) : null);

        ExternalException exception = (ExternalException) Assert.assertThrows(ExternalException.class,
                () -> controller.elementMetrics(SPACE, "20260101", "20260108"));
        Assert.assertEquals(HttpStatus.BAD_GATEWAY.value(), exception.status());
    }

    @Test
    public void testElementCountsKeepVertexAndEdgeTotalsWithoutChangingSource() {
        String day = "20260101";
        TypeCounts first = history("first", day);
        TypeCounts second = history("second", day);
        GraphSpaceMetricsController controller = controller(
                List.of("first", "second"), (graph, from) -> "first".equals(graph) ? first : second);

        for (int i = 0; i < 2; i++) {
            List<?> rows = (List<?>) controller.elementMetrics(SPACE, day, "20260108");
            EvCountEntity result = rows.stream().map(EvCountEntity.class::cast)
                                       .filter(row -> day.equals(row.getDate()))
                                       .findFirst().orElseThrow();
            Assert.assertEquals(Long.valueOf(10L), result.getVerticesCount());
            Assert.assertEquals(Long.valueOf(10L), result.getEdgesCount());
            Assert.assertEquals("2026-01-01 12:00:00", result.getUpdateTime());

            EvCountEntity missing = rows.stream().map(EvCountEntity.class::cast)
                                        .filter(row -> "20260102".equals(row.getDate()))
                                        .findFirst().orElseThrow();
            Assert.assertNull(missing.getVerticesCount());
            Assert.assertNull(missing.getEdgesCount());
            Assert.assertNull(missing.getUpdateTime());

            EvCountEntity zero = rows.stream().map(EvCountEntity.class::cast)
                                     .filter(row -> "20260108".equals(row.getDate()))
                                     .findFirst().orElseThrow();
            Assert.assertEquals(Long.valueOf(0L), zero.getVerticesCount());
            Assert.assertEquals(Long.valueOf(0L), zero.getEdgesCount());
        }

        Assert.assertEquals(Map.of("person", 2L, "device", 3L),
                            first.getTypeCounts().get(day).getVertices());
    }

    @Test
    public void testElementCountsNeverReportIncompleteGraphSpaceTotals() {
        String firstDay = "20260101";
        List<String> dates = GraphMetricsController.getRangeDate(firstDay, 3);
        TypeCount complete = new TypeCount("2026-01-01 08:00:00",
                                           Map.of("person", 2L), Map.of("knows", 5L), null);
        Map<String, TypeCount> first = Map.of(dates.get(1), complete, dates.get(2), complete,
                                              dates.get(3), complete);
        Map<String, TypeCount> second = new HashMap<>();
        second.put(dates.get(2), null);
        second.put(dates.get(3), TypeCount.builder().edges(Map.of()).build());

        for (List<String> order : List.of(List.of("first", "second"), List.of("second", "first"))) {
            GraphSpaceMetricsController controller = controller(order, (graph, from) ->
                    new TypeCounts("first".equals(graph) ? first : second));

            List<?> rows = (List<?>) controller.elementMetrics(SPACE, firstDay, dates.get(3));
            Assert.assertEquals(3, rows.size());
            for (Object row : rows) {
                EvCountEntity sample = (EvCountEntity) row;
                Assert.assertNull(sample.getVerticesCount());
                Assert.assertNull(sample.getEdgesCount());
                Assert.assertTrue(sample.getVertices().isEmpty());
                Assert.assertTrue(sample.getEdges().isEmpty());
                Assert.assertNull(sample.getUpdateTime());
            }
        }
    }

    private static GraphSpaceMetricsController controller(
            List<String> order, BiFunction<String, String, TypeCounts> history) {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphManager graphManager = Mockito.mock(GraphManager.class);
        SchemaManager schemaManager = Mockito.mock(SchemaManager.class);
        GraphsService graphs = Mockito.mock(GraphsService.class);
        AtomicReference<String> assigned = new AtomicReference<>();
        Mockito.when(graphs.listGraphNames(client, SPACE, "")).thenReturn(new LinkedHashSet<>(order));
        Mockito.when(client.assignGraph(Mockito.eq(SPACE), Mockito.anyString())).thenAnswer(call -> {
            assigned.set(call.getArgument(1));
            return client;
        });
        Mockito.when(client.graph()).thenReturn(graphManager);
        Mockito.when(client.schema()).thenReturn(schemaManager);
        Mockito.when(graphManager.getTypeCountsOrThrow(Mockito.anyString(), Mockito.anyString()))
               .thenAnswer(call -> history.apply(assigned.get(), call.getArgument(0)));
        Mockito.when(schemaManager.getPropertyKeys()).thenReturn(Collections.nCopies(1, null));
        Mockito.when(schemaManager.getVertexLabels()).thenReturn(Collections.nCopies(1, null));
        Mockito.when(schemaManager.getEdgeLabels()).thenReturn(Collections.nCopies(1, null));
        Mockito.when(schemaManager.getIndexLabels()).thenReturn(Collections.nCopies(2, null));
        GraphSpaceMetricsController controller = new GraphSpaceMetricsController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return client;
            }
        };
        ReflectionTestUtils.setField(controller, "g", graphs);
        return controller;
    }

    private static TypeCounts completeSchemaHistory(String graph, String firstDay) {
        TypeCounts history = history(graph, firstDay);
        for (String date : GraphMetricsController.getRangeDate(firstDay, 12)) {
            history.getTypeCounts().putIfAbsent(date, TypeCount.builder().schemas(Map.of()).build());
        }
        return history;
    }

    private static TypeCounts history(String graph, String firstDay) {
        List<String> dates = GraphMetricsController.getRangeDate(firstDay, 7);
        Map<String, TypeCount> values = new HashMap<>();
        if ("first".equals(graph)) {
            values.put(firstDay, new TypeCount("2026-01-01 08:00:00",
                       new HashMap<>(Map.of("person", 2L, "device", 3L)),
                       new HashMap<>(Map.of("knows", 3L)),
                       Map.of("pk_count", 2L, "vl_count", 5L, "el_count", 10L)));
            values.put(dates.get(1), null);
            Map<String, Long> partial = new HashMap<>(Map.of("pk_count", 3L, "vl_count", 1L,
                                                            "el_count", 4L));
            partial.put("il_count", null);
            values.put(dates.get(7), new TypeCount("2026-01-08 08:00:00",
                       new HashMap<>(), new HashMap<>(), partial));
        } else {
            values.put(firstDay, new TypeCount("2026-01-01 12:00:00",
                       new HashMap<>(Map.of("person", 5L)), new HashMap<>(Map.of("knows", 7L)),
                       Map.of("pk_count", 3L, "vl_count", 5L, "el_count", 2L, "il_count", 8L)));
            values.put(dates.get(7), new TypeCount("2026-01-08 12:00:00",
                       new HashMap<>(), new HashMap<>(),
                       Map.of("pk_count", 5L, "vl_count", 2L, "el_count", 12L, "il_count", 8L)));
        }
        return new TypeCounts(values);
    }
}
