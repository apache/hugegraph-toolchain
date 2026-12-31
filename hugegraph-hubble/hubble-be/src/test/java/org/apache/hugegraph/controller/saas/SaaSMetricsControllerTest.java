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
import java.util.Arrays;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.atomic.AtomicInteger;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.query.ApplicationInfo;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.rest.AbstractRestClient;
import org.apache.hugegraph.rest.SerializeException;
import org.apache.hugegraph.service.auth.UserService;
import org.apache.hugegraph.service.query.ApplicationInfoService;
import org.apache.hugegraph.service.saas.PrometheusService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.Test;
import org.mockito.Mockito;
import org.slf4j.LoggerFactory;
import org.springframework.mock.web.MockHttpServletResponse;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.MockMvcRequestBuilders;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import ch.qos.logback.classic.Level;
import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.classic.spi.ThrowableProxyUtil;
import ch.qos.logback.core.read.ListAppender;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;

public class SaaSMetricsControllerTest {

    private static final String METRICS_PATH = "/api/v1.3/saas/metrics";
    private static final String GRAPH_PATH = "/api/v1.3/saas/graphspaces/DEFAULT/graphs/hugegraph";
    private static final Reply EMPTY_VECTOR = new Reply(200, """
            {"status":"success","data":{"resultType":"vector","result":[]}}
            """);
    private static final Reply[] EMPTY_WINDOW = {EMPTY_VECTOR, EMPTY_VECTOR, EMPTY_VECTOR};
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
            protected HugeClient requireGraphSpaceAdministrator(String operation) {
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
        try (PrometheusFixture fixture = new PrometheusFixture(counterWindow("0", "0"))) {
            Assert.assertEquals(Long.valueOf(0L), fixture.service.queryCountOffSet1Day("20261202 23:59:59"));
            String selector = "nginx_vts_filter_requests_total{}";
            String window = selector + "[86400s]";
            Assert.assertEquals(selector, parameter(fixture.requests.get(0), "query"));
            Assert.assertEquals(selector, parameter(fixture.requests.get(1), "query"));
            Assert.assertEquals("count_over_time(" + window + ")", parameter(fixture.requests.get(2), "query"));
            Assert.assertEquals("resets(" + window + ")", parameter(fixture.requests.get(3), "query"));
            Assert.assertEquals("min_over_time(" + window + ")", parameter(fixture.requests.get(4), "query"));
            long start = Long.parseLong(parameter(fixture.requests.get(0), "time"));
            long end = Long.parseLong(parameter(fixture.requests.get(1), "time"));
            Assert.assertEquals(Instant.parse("2026-12-02T15:59:59Z").getEpochSecond(), end);
            Assert.assertEquals(86_400L, end - start);
            Assert.assertEquals(5, fixture.instantReads.get());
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
            ExternalException failure = (ExternalException) Assert.assertThrows(ExternalException.class,
                    () -> fixture.service.queryRequestCounterWindow("counter{}", 100, 200, false));
            Assert.assertTrue(failure.getCause() instanceof IOException);
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH)).andReturn().getResponse());
        }
    }

    @Test
    public void testMalformedCountRetainsCauseWithoutExposingBody() throws Exception {
        String upstreamBody = "PRIVATE_METRICS_BODY_SENTINEL:";
        Reply malformed = new Reply(200, upstreamBody);
        Logger logger = (Logger) LoggerFactory.getLogger(PrometheusService.class);
        Level previousLevel = logger.getLevel();
        ListAppender<ILoggingEvent> captured = new ListAppender<>();
        captured.start();
        logger.addAppender(captured);
        logger.setLevel(Level.DEBUG);
        try (PrometheusFixture fixture = new PrometheusFixture(malformed, malformed, malformed)) {
            ExternalException saved = (ExternalException) Assert.assertThrows(ExternalException.class,
                    () -> fixture.service.queryRequestDetailsCount("sum(counter)", 100, 200));
            Assert.assertTrue(saved.getCause() instanceof SerializeException);

            ExternalException builtIn = (ExternalException) Assert.assertThrows(ExternalException.class,
                    () -> fixture.service.queryRequestCounterWindow("counter{}", 100, 200, false));
            Assert.assertTrue(builtIn.getCause() instanceof SerializeException);

            MockHttpServletResponse response = metricsMvc(fixture.service)
                    .perform(MockMvcRequestBuilders.get(METRICS_PATH)).andReturn().getResponse();
            assertUnavailable(response);
            Assert.assertFalse(response.getContentAsString().contains(upstreamBody));
            Assert.assertTrue(captured.list.stream().anyMatch(event ->
                    event.getFormattedMessage().contains("100 to 200 (JsonParseException)")));
            for (ILoggingEvent event : captured.list) {
                Assert.assertFalse(event.getFormattedMessage().contains(upstreamBody));
                if (event.getThrowableProxy() != null) {
                    Assert.assertFalse(ThrowableProxyUtil.asString(event.getThrowableProxy()).contains(upstreamBody));
                }
            }
        } finally {
            logger.setLevel(previousLevel);
            logger.detachAppender(captured);
            captured.stop();
        }
    }

    @Test
    public void testMetricsPropagatesUnavailableAndRetriesWithoutCachingIt() throws Exception {
        Reply valid = sample("10");
        try (PrometheusFixture fixture = new PrometheusFixture(windows(
                new Reply[]{new Reply(503, valid.body())}, counterWindow("0", "0")))) {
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
            Assert.assertEquals(6, fixture.instantReads.get());
        }
    }

    @Test
    public void testMetricsReportsTheObservedCounterDelta() throws Exception {
        try (PrometheusFixture fixture = new PrometheusFixture(counterWindow("15", "200"))) {
            MockMvc mvc = metricsMvc(fixture.service);
            MockHttpServletResponse response = mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH))
                                                   .andReturn().getResponse();
            Assert.assertEquals(200, response.getStatus());
            JsonNode payload = new ObjectMapper().readTree(response.getContentAsString());
            Assert.assertTrue(payload.path("data").path("pre-day-query-count").isIntegralNumber());
            Assert.assertEquals(185L, payload.path("data").path("pre-day-query-count").longValue());
            Assert.assertEquals(5, fixture.instantReads.get());
        }
    }

    @Test
    public void testResetLoadsOnlyItsRawSeriesWithTheOriginalSelector() throws Exception {
        Map<String, String> reset = Map.of("instance", "node \"\\+% 中文", "region-name", "west");
        Map<String, String> stable = Map.of("instance", "node \"\\+% 中文", "region-name", "west", "rack", "A");
        Reply[] series = {
                vector(Map.of(reset, "100", stable, "20")), vector(Map.of(reset, "25", stable, "100")),
                vector(Map.of(reset, "3", stable, "2")), vector(Map.of(reset, "1", stable, "0")),
                vector(Map.of(reset, "5", stable, "20"))
        };
        Reply raw = matrix(List.of(rawSeries(reset, List.of(120L, 150L, 200L), List.of("120", "5", "25"))));
        try (PrometheusFixture fixture = new PrometheusFixture(windows(series, new Reply[]{raw}))) {
            long estimate = fixture.service.queryRequestCounterWindow("counter{case=\"mixed\"}", 100, 200, false);
            Assert.assertEquals(125L, estimate);
            URI request = fixture.requests.get(5);
            Assert.assertEquals("POST", fixture.methods.get(5));
            Assert.assertEquals("counter{case=\"mixed\",instance=" + JsonUtil.toJson(reset.get("instance")) +
                                ",rack=\"\",\"region-name\"=\"west\"}[100s]", parameter(request, "query"));
        }
        Reply unrelated = matrix(List.of(rawSeries(reset, List.of(120L, 150L, 200L), List.of("120", "5", "25")),
                                         rawSeries(stable, List.of(120L, 200L), List.of("40", "100"))));
        try (PrometheusFixture fixture = new PrometheusFixture(windows(series, new Reply[]{unrelated}))) {
            assertCounterUnavailable(fixture);
        }
    }

    @Test
    public void testConcentratedResetsUseASingleBoundedRawWindow() throws Exception {
        Map<Map<String, String>, String> baselines = new HashMap<>();
        List<Map<String, Object>> raw = new ArrayList<>();
        for (int i = 0; i < 9; i++) {
            Map<String, String> labels = Map.of("instance", "restart-" + i);
            baselines.put(labels, "100");
            raw.add(rawSeries(labels, List.of(120L, 150L, 200L), List.of("120", "5", "25")));
        }
        try (PrometheusFixture fixture = new PrometheusFixture(vector(baselines), vector(withValue(baselines, "25")),
                vector(withValue(baselines, "3")), vector(withValue(baselines, "1")),
                vector(withValue(baselines, "5")), matrix(raw))) {
            Assert.assertEquals(405L, fixture.service.queryRequestCounterWindow("counter{}", 100, 200, false));
            Assert.assertEquals(6, fixture.instantReads.get());
            Assert.assertEquals("counter{}[100s]", parameter(fixture.requests.get(5), "query"));
        }
    }

    @Test
    public void testSeriesCreatedInsideWindowCountsFromZero() throws Exception {
        try (PrometheusFixture fixture = new PrometheusFixture(EMPTY_VECTOR, sample("12"), sample("2"),
                                                                 sample("0"), sample("7"))) {
            Assert.assertEquals(12L, fixture.service.queryRequestCounterWindow("counter{}", 100, 200, true));
            Assert.assertEquals(5, fixture.instantReads.get());
        }
        Map<String, String> healthy = Map.of("instance", "healthy");
        Map<String, String> missing = Map.of("instance", "missing");
        try (PrometheusFixture fixture = new PrometheusFixture(vector(Map.of(healthy, "0", missing, "8")),
                vector(Map.of(healthy, "0")), vector(Map.of(healthy, "2")))) {
            assertCounterUnavailable(fixture);
            Assert.assertEquals(3, fixture.instantReads.get());
        }
    }

    private static void assertCounterUnavailable(PrometheusFixture fixture) {
        ExternalException failure = (ExternalException) Assert.assertThrows(ExternalException.class,
                () -> fixture.service.queryRequestCounterWindow("counter{}", 100, 200, true));
        Assert.assertEquals(503, failure.status());
    }

    @Test
    public void testRequestDetailsPropagatesUnavailableAndDistributionStillReturnsRange() throws Exception {
        Reply valid = sample("10");
        String query = "sum(rate(counter{filter_name=~\"/route a\\\\+b%\"}[2m]))";
        try (PrometheusFixture fixture = new PrometheusFixture(new Reply(503, valid.body()))) {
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
            Assert.assertEquals(1, fixture.instantReads.get());
            URI rangeRequest = fixture.requests.get(1);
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
        Reply[] active = counterWindow("10", "23");
        try (PrometheusFixture fixture = new PrometheusFixture(windows(active, active, active, active))) {
            MockHttpServletResponse response = metricsMvc(fixture.service)
                    .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                    .andReturn().getResponse();
            Assert.assertEquals(200, response.getStatus());
            JsonNode data = new ObjectMapper().readTree(response.getContentAsString()).path("data");
            Assert.assertTrue(data.path("count_during24h").isIntegralNumber());
            Assert.assertEquals(13L, data.path("count_during24h").longValue());
            Assert.assertEquals(3, data.path("apps_request_details").size());
            Assert.assertEquals(13L, data.path("apps_request_details").path(0).path("count_during24h").longValue());
            Assert.assertEquals(20, fixture.instantReads.get());
            Assert.assertEquals("3", data.path("distribution_during24h").path(0).path(1).asText());
            List<URI> ranges = fixture.requests.stream()
                                      .filter(uri -> "/api/v1/query_range".equals(uri.getPath()))
                                      .toList();
            Assert.assertEquals(4, ranges.size());
            Assert.assertEquals(SaaSMetricsController.defaultGremlinApp("local", "DEFAULT", "hugegraph")
                                                     .getDistributionQuery(), parameter(ranges.get(0), "query"));
            Assert.assertEquals("900", parameter(ranges.get(0), "step"));
            Assert.assertEquals("sum(nginx_vts_filter_requests_total{idc=~\"local\", filter=~\".*DEFAULT.*\"})",
                                data.path("count_query").asText());
        }
    }

    @Test
    public void testRequestDetailsKeepsUnusedBatchAppsWithZeroCount() throws Exception {
        Reply[] newlyActive = {EMPTY_VECTOR, sample("8"), sample("2"), sample("0"), sample("0")};
        try (PrometheusFixture fixture = new PrometheusFixture(windows(
                newlyActive, EMPTY_WINDOW, EMPTY_WINDOW, newlyActive))) {
            MockHttpServletResponse response = metricsMvc(fixture.service)
                    .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                    .andReturn().getResponse();
            Assert.assertEquals(200, response.getStatus());
            JsonNode data = new ObjectMapper().readTree(response.getContentAsString()).path("data");
            Assert.assertEquals(8L, data.path("count_during24h").longValue());
            Map<String, Long> appCounts = new HashMap<>();
            for (JsonNode app : data.path("apps_request_details")) {
                JsonNode count = app.path("count_during24h");
                Assert.assertTrue(count.isIntegralNumber());
                appCounts.put(app.path("app_info").path("app_name").asText(), count.longValue());
            }
            Assert.assertEquals(Map.of("GREMLIN", 8L, "VERTEX-UPDATE", 0L, "EDGE-UPDATE", 0L), appCounts);
            Assert.assertEquals(16, fixture.instantReads.get());
        }
    }

    @Test
    public void testRequestDetailsRejectsInsufficientSamplesAndBadResponses() throws Exception {
        Reply warnings = new Reply(200, sample("10").body().replace(
                "\"data\":", "\"warnings\":[\"some series were omitted\"],\"data\":"));
        for (Reply unavailable : List.of(new Reply(200, "not json"),
                                         new Reply(503, EMPTY_VECTOR.body()), warnings)) {
            try (PrometheusFixture fixture = new PrometheusFixture(unavailable)) {
                assertUnavailable(metricsMvc(fixture.service)
                        .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                        .andReturn().getResponse());
                Assert.assertEquals(1, fixture.requests.size());
            }
        }
        try (PrometheusFixture fixture = new PrometheusFixture(sample("0"), sample("1"), EMPTY_VECTOR)) {
            assertUnavailable(metricsMvc(fixture.service)
                    .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                    .andReturn().getResponse());
            Assert.assertEquals(3, fixture.instantReads.get());
        }
    }

    @Test
    public void testSavedRequestCounterUsesPerSeriesResetCalculation() throws Exception {
        String selector = "nginx_vts_filter_requests_total{filter=~\"custom[{]app[}]\\\\.prod\"}";
        Map<String, String> labels = Map.of("instance", "one");
        Reply raw = matrix(List.of(rawSeries(labels, List.of(120L, 150L, 200L), List.of("120", "5", "25"))));
        try (PrometheusFixture fixture = new PrometheusFixture(vector(Map.of(labels, "100")),
                vector(Map.of(labels, "25")), vector(Map.of(labels, "3")), vector(Map.of(labels, "1")),
                vector(Map.of(labels, "5")), raw)) {
            Assert.assertEquals(45L, fixture.service.queryRequestDetailsCount("sum(" + selector + ")", 100L, 200L));
            Assert.assertEquals(selector, parameter(fixture.requests.get(0), "query"));
            Assert.assertEquals(selector, parameter(fixture.requests.get(1), "query"));
            Assert.assertEquals(6, fixture.instantReads.get());
        }
    }

    @Test
    public void testSavedCounterNormalizesAnEmptySelector() throws Exception {
        String metric = "nginx_vts_filter_requests_total";
        for (String query : List.of("sum(" + metric + ")", " sum ( " + metric + " { } ) ")) {
            try (PrometheusFixture fixture = new PrometheusFixture(counterWindow("10", "23"))) {
                Assert.assertEquals(13L, fixture.service.queryRequestDetailsCount(query, 100L, 200L));
                Assert.assertEquals(metric + "{}", parameter(fixture.requests.get(0), "query"));
            }
        }
    }

    @Test
    public void testOtherSavedRequestCounterExpressionsKeepTheirExactSnapshots() throws Exception {
        String metric = "nginx_vts_filter_requests_total";
        for (String query : List.of("sum by (instance) (" + metric + ")",
                                    "sum(" + metric + "{filter=\"custom\",})",
                                    "sum(" + metric + "{filter='custom'})",
                                    "sum(" + metric + " offset 2m)", "sum(" + metric + ") + 9")) {
            try (PrometheusFixture fixture = new PrometheusFixture(sample("20"), sample("12"))) {
                Assert.assertEquals(8L, fixture.service.queryRequestDetailsCount(query, 100L, 200L));
                Assert.assertEquals(2, fixture.instantReads.get());
                Assert.assertEquals(query, parameter(fixture.requests.get(0), "query"));
                Assert.assertEquals(query, parameter(fixture.requests.get(1), "query"));
            }
        }
    }

    @Test
    public void testSavedExpressionRetainsItsTwoSnapshotContract() throws Exception {
        String countQuery = "sum(request_counter_total offset 2m) + 9";
        ApplicationInfo configured = ApplicationInfo.builder().appName("stored").countQuery(countQuery)
                                                    .distributionQuery("sum(rate(request_counter_total[2m]))").build();
        Reply[] zero = counterWindow("0", "0");
        try (PrometheusFixture fixture = new PrometheusFixture(windows(
                new Reply[]{sample("20"), sample("12")}, zero, zero, zero, zero))) {
            MockHttpServletResponse response = metricsMvc(fixture.service, List.of(configured))
                    .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details")).andReturn().getResponse();
            Assert.assertEquals(200, response.getStatus());
            JsonNode apps = new ObjectMapper().readTree(response.getContentAsString())
                                             .path("data").path("apps_request_details");
            Assert.assertEquals(4, apps.size());
            Assert.assertEquals("stored", apps.path(0).path("app_info").path("app_name").asText());
            Assert.assertEquals(8L, apps.path(0).path("count_during24h").longValue());
            URI latest = fixture.requests.get(0);
            URI earliest = fixture.requests.get(1);
            Assert.assertEquals(countQuery, parameter(latest, "query"));
            Assert.assertEquals(countQuery, parameter(earliest, "query"));
            Assert.assertEquals(86_400L, Long.parseLong(parameter(latest, "time")) -
                                         Long.parseLong(parameter(earliest, "time")));
        }
        for (Reply start : List.of(sample("20"), EMPTY_VECTOR)) {
            try (PrometheusFixture fixture = new PrometheusFixture(sample("12"), start)) {
                assertUnavailable(metricsMvc(fixture.service, List.of(configured))
                        .perform(MockMvcRequestBuilders.get(GRAPH_PATH + "/request-details"))
                        .andReturn().getResponse());
                Assert.assertEquals(2, fixture.instantReads.get());
            }
        }
    }

    @Test
    public void testGlobalMetricsDoesNotCacheEmptySnapshotsAsZero() throws Exception {
        try (PrometheusFixture fixture = new PrometheusFixture(windows(EMPTY_WINDOW, counterWindow("2", "15")))) {
            MockMvc mvc = metricsMvc(fixture.service);
            assertUnavailable(mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH)).andReturn().getResponse());
            MockHttpServletResponse recovered = mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH))
                                                   .andReturn().getResponse();
            Assert.assertEquals(200, recovered.getStatus());
            JsonNode data = new ObjectMapper().readTree(recovered.getContentAsString()).path("data");
            Assert.assertEquals(13L, data.path("pre-day-query-count").longValue());
            mvc.perform(MockMvcRequestBuilders.get(METRICS_PATH));
            Assert.assertEquals(8, fixture.instantReads.get());
        }
    }

    private static void assertUnavailable(MockHttpServletResponse response) throws IOException {
        JsonNode payload = new ObjectMapper().readTree(response.getContentAsString());
        Assert.assertEquals(503, response.getStatus());
        Assert.assertEquals(503, payload.path("status").asInt());
        Assert.assertTrue(payload.path("data").isMissingNode() || payload.path("data").isNull());
        Assert.assertTrue(payload.path("cause").isMissingNode() || payload.path("cause").isNull());
        Assert.assertFalse(payload.path("message").asText().isEmpty());
    }

    private static MockMvc metricsMvc(PrometheusService service) {
        return metricsMvc(service, List.of());
    }

    private static MockMvc metricsMvc(PrometheusService service, List<ApplicationInfo> configured) {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphSpaceService graphSpaceService = Mockito.mock(GraphSpaceService.class);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        ApplicationInfoService apps = Mockito.mock(ApplicationInfoService.class);
        Mockito.when(graphSpaceService.metrics(client)).thenReturn(Map.of(
                "gsCount", 1L, "gCount", 2L, "vlCount", 3L, "elCount", 4L, "preDayTaskCount", 5L));
        Mockito.when(config.get(HubbleOptions.IDC)).thenReturn("local");
        Mockito.when(apps.query(Mockito.anyString())).thenReturn(configured);
        SaaSMetricsController controller = new SaaSMetricsController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return client;
            }
        };
        ReflectionTestUtils.setField(controller, "graphSpaceService", graphSpaceService);
        ReflectionTestUtils.setField(controller, "prometheusService", service);
        ReflectionTestUtils.setField(controller, "config", config);
        UserService users = Mockito.mock(UserService.class);
        Mockito.when(users.isSuperAdmin(client)).thenReturn(true);
        ReflectionTestUtils.setField(controller, "userService", users);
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
                {"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[100,"%s"]}]}}
                """.formatted(value));
    }

    private static Reply[] counterWindow(String before, String after) {
        return new Reply[]{sample(before), sample(after), sample("2"), sample("0"), sample(before)};
    }

    private static Reply vector(Map<Map<String, String>, String> series) {
        return response("vector", series.entrySet().stream()
                         .map(entry -> Map.of("metric", entry.getKey(), "value", List.of(100L, entry.getValue())))
                         .toList());
    }

    private static Map<Map<String, String>, String> withValue(Map<Map<String, String>, String> labels, String value) {
        Map<Map<String, String>, String> series = new HashMap<>();
        labels.keySet().forEach(label -> series.put(label, value));
        return series;
    }

    private static Map<String, Object> rawSeries(Map<String, String> labels, List<Long> times, List<String> values) {
        List<List<Object>> samples = new ArrayList<>();
        for (int i = 0; i < times.size(); i++) {
            samples.add(List.of(times.get(i), values.get(i)));
        }
        return Map.of("metric", labels, "values", samples);
    }

    private static Reply matrix(List<Map<String, Object>> rows) {
        return response("matrix", rows);
    }

    private static Reply response(String type, List<?> rows) {
        return new Reply(200, JsonUtil.toJson(Map.of("status", "success",
                                "data", Map.of("resultType", type, "result", rows))));
    }

    private static Reply[] windows(Reply[]... windows) {
        return Arrays.stream(windows).flatMap(Arrays::stream).toArray(Reply[]::new);
    }

    private record Reply(int status, String body) {
    }

    private static class PrometheusFixture implements AutoCloseable {

        private final HttpServer server;
        private final PrometheusService service;
        private final List<URI> requests = new CopyOnWriteArrayList<>();
        private final List<String> methods = new CopyOnWriteArrayList<>();
        private final AtomicInteger instantReads = new AtomicInteger();

        PrometheusFixture(Reply... samples) throws IOException {
            this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            this.server.createContext("/", exchange -> {
                URI uri = exchange.getRequestURI();
                if ("POST".equals(exchange.getRequestMethod())) {
                    String parameters = new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
                    uri = URI.create(uri.getPath() + "?" + parameters);
                }
                this.requests.add(uri);
                this.methods.add(exchange.getRequestMethod());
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
