/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.controller.saas;

import java.io.IOException;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.net.URI;
import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.time.Instant;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.atomic.AtomicInteger;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.rest.AbstractRestClient;
import org.apache.hugegraph.service.query.ApplicationInfoService;
import org.apache.hugegraph.service.saas.PrometheusService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.mock.web.MockHttpServletResponse;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.MockMvcRequestBuilders;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;

public class SaaSMetricsControllerTest {

    private static final String METRICS_PATH = "/api/v1.3/saas/metrics";
    private static final String GRAPH_PATH = "/api/v1.3/saas/graphspaces/DEFAULT/graphs/hugegraph";
    private static final Reply EMPTY_VECTOR = new Reply(200, """
            {"status":"success","data":{"resultType":"vector","result":[]}}
            """);
    private static final String DISTRIBUTION = """
            {"status":"success","data":{"resultType":"matrix","result":[{"values":[[100,"3"]]}]}}
            """;

    @Test
    public void testMetricsSerializesUnavailableElementCounts() {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphSpaceService graphSpaceService =
                Mockito.mock(GraphSpaceService.class);
        PrometheusService prometheusService =
                Mockito.mock(PrometheusService.class);
        SaaSMetricsController controller = new SaaSMetricsController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return client;
            }
        };
        ReflectionTestUtils.setField(controller, "graphSpaceService",
                                     graphSpaceService);
        ReflectionTestUtils.setField(controller, "prometheusService",
                                     prometheusService);

        Map<String, Long> metrics = new HashMap<>();
        metrics.put("gsCount", 1L);
        metrics.put("gCount", 2L);
        metrics.put("vCount", null);
        metrics.put("eCount", null);
        metrics.put("vlCount", 3L);
        metrics.put("elCount", 4L);
        metrics.put("preDayTaskCount", 5L);
        Mockito.when(graphSpaceService.metrics(client)).thenReturn(metrics);
        Mockito.when(prometheusService.queryCountOffSet1Day(
                             Mockito.anyString())).thenReturn(6L);

        Object result = controller.metrics();
        JsonNode json = new ObjectMapper().valueToTree(result);

        Assert.assertTrue(json.get("vertex-count").isNull());
        Assert.assertTrue(json.get("edge-count").isNull());
        Assert.assertEquals(1L, json.get("graph-space-count").longValue());
        Assert.assertEquals(2L, json.get("graph-count").longValue());
    }

    @Test
    public void testInstantQueryUsesOneEncodingAndReadsScientificCounts() throws Exception {
        String query = "sum(nginx_vts_filter_requests_total{filter_name=\"POST::/gremlin\"})";
        try (PrometheusFixture fixture = new PrometheusFixture(sample("1.23e3"), sample("1.29E1"))) {
            long result = fixture.service.queryByDelta(query, 100, 200);
            Assert.assertEquals(2, fixture.requests.size());
            Assert.assertEquals(List.of("/api/v1/query", "/api/v1/query"),
                                fixture.requests.stream().map(URI::getPath).toList());
            Assert.assertEquals(query, parameter(fixture.requests.get(0), "query"));
            Assert.assertEquals("200", parameter(fixture.requests.get(0), "time"));
            Assert.assertEquals("100", parameter(fixture.requests.get(1), "time"));
            Assert.assertEquals(1218L, result);
        }
    }

    @Test
    public void testDailyQueryKeepsObservedZeroAndExactTimeWindow() throws Exception {
        try (PrometheusFixture fixture = new PrometheusFixture(sample("0"), sample("0.0e4"))) {
            Assert.assertEquals(Long.valueOf(0L), fixture.service.queryCountOffSet1Day("20261202 23:59:59"));
            Assert.assertEquals("sum(nginx_vts_filter_requests_total{})",
                                parameter(fixture.requests.get(0), "query"));
            long end = Long.parseLong(parameter(fixture.requests.get(0), "time"));
            long start = Long.parseLong(parameter(fixture.requests.get(1), "time"));
            Assert.assertEquals(Instant.parse("2026-12-02T15:59:59Z").getEpochSecond(), end);
            Assert.assertEquals(86_400L, end - start);
        }
    }

    @Test
    public void testFiniteLimitsKeepNumericContract() throws Exception {
        try (PrometheusFixture fixture = new PrometheusFixture(sample("9.223372036854775807e18"),
                                                                 sample("1e-2147483647"))) {
            Assert.assertEquals(Long.MAX_VALUE, fixture.service.queryByDelta("sum(counter)", 100, 200));
        }
    }

    @Test
    public void testInvalidOrMissingInstantSampleCannotProducePartialDelta() throws Exception {
        Reply valid = sample("10");
        List<Reply> unavailable = List.of(
                new Reply(503, valid.body()),
                new Reply(200, valid.body().replace("success", "error")),
                new Reply(200, valid.body().replace("vector", "matrix")),
                EMPTY_VECTOR,
                new Reply(200, valid.body().replace("[100,\"10\"]", "[\"10\"]")),
                new Reply(200, valid.body().replace("\"10\"", "10")),
                new Reply(200, "not json"),
                sample("NaN"), sample("+Inf"), sample("-1"), sample("9.223372036854775808e18")
        );
        for (Reply invalid : unavailable) {
            try (PrometheusFixture fixture = new PrometheusFixture(valid, invalid)) {
                ExternalException failure = (ExternalException) Assert.assertThrows(ExternalException.class,
                        () -> fixture.service.queryByDelta("sum(counter)", 100, 200));
                Assert.assertEquals(503, failure.status());
            }
        }
    }

    @Test
    public void testUnavailableTransportUsesSameEnvelope() throws Exception {
        try (PrometheusFixture fixture = new PrometheusFixture()) {
            MockMvc mvc = metricsMvc(fixture.service);
            fixture.server.stop(0);
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH)).andReturn().getResponse());
        }
    }

    @Test
    public void testMetricsPropagatesUnavailableAndRetriesWithoutCachingIt() throws Exception {
        Reply valid = sample("10");
        try (PrometheusFixture fixture = new PrometheusFixture(new Reply(503, valid.body()), valid, valid)) {
            MockMvc mvc = metricsMvc(fixture.service);
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH)).andReturn().getResponse());
            Assert.assertEquals(1, fixture.instantReads.get());

            MockHttpServletResponse recovered = mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH))
                                                   .andReturn().getResponse();
            JsonNode payload = new ObjectMapper().readTree(recovered.getContentAsString());
            Assert.assertEquals(200, recovered.getStatus());
            Assert.assertTrue(payload.path("data").path("pre-day-query-count").isIntegralNumber());
            Assert.assertEquals(0L, payload.path("data").path("pre-day-query-count").longValue());
            mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH));
            Assert.assertEquals(3, fixture.instantReads.get());
        }
    }

    @Test
    public void testCounterDecreaseIsUnavailableForBothCountEndpoints() throws Exception {
        Reply lower = sample("12");
        Reply higher = sample("20");
        try (PrometheusFixture fixture = new PrometheusFixture(lower, higher, sample("12.1"), sample("12.9"),
                                                                 higher, higher)) {
            MockMvc mvc = metricsMvc(fixture.service);
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH)).andReturn().getResponse());
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                                 .andReturn().getResponse());
            Assert.assertEquals(4, fixture.instantReads.get());

            MockHttpServletResponse recovered = mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH))
                                                   .andReturn().getResponse();
            Assert.assertEquals(200, recovered.getStatus());
            JsonNode payload = new ObjectMapper().readTree(recovered.getContentAsString());
            Assert.assertTrue(payload.path("data").path("pre-day-query-count").isIntegralNumber());
            Assert.assertEquals(0L, payload.path("data").path("pre-day-query-count").longValue());
            Assert.assertEquals(6, fixture.instantReads.get());
        }
    }

    @Test
    public void testRequestDetailsPropagatesUnavailableAndDistributionStillReturnsRange() throws Exception {
        Reply valid = sample("10");
        String query = "sum(rate(counter{filter_name=~\"/route a\\\\+b%\"}[2m]))";
        try (PrometheusFixture fixture = new PrometheusFixture(valid, new Reply(503, valid.body()))) {
            MockMvc mvc = metricsMvc(fixture.service);
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                                 .andReturn().getResponse());
            MockHttpServletResponse range = mvc.perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-distribution")
                                               .param("start", "100").param("end", "200")
                                               .param("step", "30").param("query", query))
                                               .andReturn().getResponse();
            Assert.assertEquals(200, range.getStatus());
            JsonNode payload = new ObjectMapper().readTree(range.getContentAsString());
            Assert.assertEquals("3", payload.path("data").path(0).path(1).asText());
            Assert.assertEquals(2, fixture.instantReads.get());
            URI rangeRequest = fixture.requests.get(2);
            Assert.assertEquals("/api/v1/query_range", rangeRequest.getPath());
            Assert.assertEquals(query, parameter(rangeRequest, "query"));
            Assert.assertTrue(rangeRequest.getRawQuery().contains("%7B"));
            Assert.assertFalse(rangeRequest.getRawQuery().contains("%257B"));
            Assert.assertEquals("100", parameter(rangeRequest, "start"));
            Assert.assertEquals("200", parameter(rangeRequest, "end"));
            Assert.assertEquals("30", parameter(rangeRequest, "step"));
        }
    }

    @Test
    public void testRequestDetailsRetainsCountsAndDistributionOnSuccess() throws Exception {
        Reply end = sample("23");
        Reply start = sample("10");
        try (PrometheusFixture fixture = new PrometheusFixture(end, start, end, start, end, start, end, start)) {
            MockHttpServletResponse response = metricsMvc(fixture.service)
                    .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                    .andReturn().getResponse();
            Assert.assertEquals(200, response.getStatus());
            JsonNode data = new ObjectMapper().readTree(response.getContentAsString()).path("data");
            Assert.assertTrue(data.path("count_during24h").isIntegralNumber());
            Assert.assertEquals(13L, data.path("count_during24h").longValue());
            Assert.assertEquals(3, data.path("apps_request_details").size());
            Assert.assertEquals(13L, data.path("apps_request_details").path(0).path("count_during24h").longValue());
            Assert.assertEquals("3", data.path("distribution_during24h").path(0).path(1).asText());
            List<URI> ranges = fixture.requests.stream()
                                      .filter(uri -> "/api/v1/query_range".equals(uri.getPath()))
                                      .toList();
            Assert.assertEquals(4, ranges.size());
            Assert.assertEquals(SaaSMetricsController.defaultGremlinApp("local", "DEFAULT", "hugegraph")
                                                     .getDistributionQuery(), parameter(ranges.get(0), "query"));
            Assert.assertEquals("900", parameter(ranges.get(0), "step"));
        }
    }

    @Test
    public void testRequestDetailsKeepsUnusedBatchAppsWithZeroCount() throws Exception {
        Reply end = sample("23");
        Reply start = sample("10");
        try (PrometheusFixture fixture = new PrometheusFixture(end, start, EMPTY_VECTOR, EMPTY_VECTOR,
                                                                 EMPTY_VECTOR, EMPTY_VECTOR, end, start)) {
            MockHttpServletResponse response = metricsMvc(fixture.service)
                    .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                    .andReturn().getResponse();
            Assert.assertEquals(200, response.getStatus());
            JsonNode data = new ObjectMapper().readTree(response.getContentAsString()).path("data");
            Assert.assertEquals(13L, data.path("count_during24h").longValue());
            Map<String, Long> appCounts = new HashMap<>();
            for (JsonNode app : data.path("apps_request_details")) {
                JsonNode count = app.path("count_during24h");
                Assert.assertTrue(count.isIntegralNumber());
                appCounts.put(app.path("app_info").path("app_name").asText(), count.longValue());
            }
            Assert.assertEquals(Map.of("GREMLIN", 13L, "VERTEX-UPDATE", 0L, "EDGE-UPDATE", 0L), appCounts);
            Assert.assertEquals(8, fixture.instantReads.get());
        }
    }

    @Test
    public void testRequestDetailsRejectsOneEmptySnapshotAndBadResponses() throws Exception {
        Reply valid = sample("10");
        Reply invalid = new Reply(200, "not json");
        Reply unavailable = new Reply(503, EMPTY_VECTOR.body());
        for (Reply[] pair : List.of(new Reply[]{EMPTY_VECTOR, valid}, new Reply[]{valid, EMPTY_VECTOR},
                                    new Reply[]{EMPTY_VECTOR, invalid}, new Reply[]{EMPTY_VECTOR, unavailable})) {
            Reply end = sample("23");
            Reply start = sample("10");
            try (PrometheusFixture fixture = new PrometheusFixture(pair[0], pair[1], end, start,
                                                                   end, start, end, start)) {
                assertUnavailable(metricsMvc(fixture.service)
                        .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                        .andReturn().getResponse());
            }
        }
    }

    @Test
    public void testGlobalMetricsDoesNotCacheEmptySnapshotsAsZero() throws Exception {
        try (PrometheusFixture fixture = new PrometheusFixture(EMPTY_VECTOR, EMPTY_VECTOR,
                                                                 sample("23"), sample("10"))) {
            MockMvc mvc = metricsMvc(fixture.service);
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH)).andReturn().getResponse());
            MockHttpServletResponse recovered = mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH))
                                                   .andReturn().getResponse();
            Assert.assertEquals(200, recovered.getStatus());
            JsonNode data = new ObjectMapper().readTree(recovered.getContentAsString()).path("data");
            Assert.assertEquals(13L, data.path("pre-day-query-count").longValue());
            mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH));
            Assert.assertEquals(4, fixture.instantReads.get());
        }
    }

    private static void assertUnavailable(MockHttpServletResponse response) throws IOException {
        JsonNode payload = new ObjectMapper().readTree(response.getContentAsString());
        Assert.assertEquals(503, response.getStatus());
        Assert.assertEquals(503, payload.path("status").asInt());
        Assert.assertTrue(payload.path("data").isMissingNode() || payload.path("data").isNull());
        Assert.assertFalse(payload.path("message").asText().isEmpty());
    }

    private static MockMvc metricsMvc(PrometheusService service) {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphSpaceService graphSpaceService = Mockito.mock(GraphSpaceService.class);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        ApplicationInfoService apps = Mockito.mock(ApplicationInfoService.class);
        Mockito.when(graphSpaceService.metrics(client)).thenReturn(Map.of(
                "gsCount", 1L, "gCount", 2L, "vlCount", 3L, "elCount", 4L, "preDayTaskCount", 5L));
        Mockito.when(config.get(HubbleOptions.IDC)).thenReturn("local");
        Mockito.when(apps.query(Mockito.anyString())).thenAnswer(invocation -> new ArrayList<>());
        SaaSMetricsController controller = new SaaSMetricsController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return client;
            }
        };
        ReflectionTestUtils.setField(controller, "graphSpaceService", graphSpaceService);
        ReflectionTestUtils.setField(controller, "prometheusService", service);
        ReflectionTestUtils.setField(controller, "config", config);
        ReflectionTestUtils.setField(controller, "appInfoService", apps);

        ExceptionAdvisor exceptions = new ExceptionAdvisor();
        MessageSourceHandler messages = Mockito.mock(MessageSourceHandler.class);
        Mockito.when(messages.getMessage(Mockito.anyString(), Mockito.nullable(Object[].class)))
               .thenAnswer(invocation -> invocation.getArgument(0));
        ReflectionTestUtils.setField(exceptions, "messageSourceHandler", messages);
        return MockMvcBuilders.standaloneSetup(controller)
                              .setControllerAdvice(exceptions, new ResponseAdvisor())
                              .build();
    }

    private static String parameter(URI uri, String name) {
        String prefix = name + "=";
        for (String pair : uri.getRawQuery().split("&")) {
            if (pair.startsWith(prefix)) {
                return URLDecoder.decode(pair.substring(prefix.length()), StandardCharsets.UTF_8);
            }
        }
        throw new AssertionError("Missing fixture query parameter " + name);
    }

    private static Reply sample(String value) {
        return new Reply(200, """
                {"status":"success","data":{"resultType":"vector","result":[{"value":[100,"%s"]}]}}
                """.formatted(value));
    }

    private record Reply(int status, String body) {
    }

    private static class PrometheusFixture implements AutoCloseable {

        private final HttpServer server;
        private final PrometheusService service;
        private final List<URI> requests = new CopyOnWriteArrayList<>();
        private final AtomicInteger instantReads = new AtomicInteger();

        PrometheusFixture(Reply... samples) throws IOException {
            this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            this.server.createContext("/", exchange -> {
                URI uri = exchange.getRequestURI();
                this.requests.add(uri);
                Reply reply;
                if (uri.getPath().endsWith("/query_range")) {
                    reply = new Reply(200, DISTRIBUTION);
                } else {
                    int index = this.instantReads.getAndIncrement();
                    reply = index < samples.length ? samples[index] : new Reply(500, "{}");
                }
                byte[] body = reply.body().getBytes(StandardCharsets.UTF_8);
                exchange.getResponseHeaders().set("Content-Type", "application/json");
                exchange.sendResponseHeaders(reply.status(), body.length);
                try (OutputStream output = exchange.getResponseBody()) {
                    output.write(body);
                }
            });
            this.server.start();
            this.service = new PrometheusService("http://127.0.0.1:" + this.server.getAddress().getPort());
        }

        @Override
        public void close() {
            try {
                AbstractRestClient client = (AbstractRestClient) ReflectionTestUtils.getField(this.service, "client");
                client.close();
            } finally {
                this.server.stop(0);
            }
        }
    }
}
