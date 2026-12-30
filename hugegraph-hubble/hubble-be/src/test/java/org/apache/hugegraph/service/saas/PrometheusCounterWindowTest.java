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

package org.apache.hugegraph.service.saas;

import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.function.Function;
import java.util.stream.IntStream;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.rest.AbstractRestClient;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;
import org.springframework.test.util.ReflectionTestUtils;

public class PrometheusCounterWindowTest {

    @Test
    public void testMultipleSlowReadsShareOneDeadline() throws Exception {
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        AtomicInteger requests = new AtomicInteger();
        server.createContext("/api/v1/query", exchange -> {
            int index = requests.getAndIncrement();
            try {
                if (index < 2) {
                    Thread.sleep(500);
                }
                int value = index == 1 || index == 2 ? 2 : 0;
                byte[] response = ("""
                        {"status":"success","data":{"resultType":"vector",
                        "result":[{"metric":{},"value":[100,"%s"]}]}}
                        """.formatted(value)).getBytes(StandardCharsets.UTF_8);
                exchange.sendResponseHeaders(200, response.length);
                exchange.getResponseBody().write(response);
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
            } finally {
                exchange.close();
            }
        });
        server.start();
        PrometheusService service = new PrometheusService("http://127.0.0.1:" + server.getAddress().getPort(), 800);
        try {
            ExternalException failure = (ExternalException) Assert.assertThrows(ExternalException.class,
                    () -> service.queryRequestCounterWindow("counter{}", 0, 60, false));
            Assert.assertEquals(503, failure.status());
            Assert.assertEquals(2, requests.get());
        } finally {
            ((AbstractRestClient) ReflectionTestUtils.getField(service, "client")).close();
            server.stop(0);
        }
    }

    @Test
    public void testDenseResetsSplitOneMatrixByTimeWithoutLosingItsBoundary() throws Exception {
        List<JsonNode> replies = List.of(vector(0, "100"), vector(60, "25"), vector(60, "2"), vector(60, "1"),
                                         vector(60, "5"), vector(30, "1"), matrix(30, "5"),
                                         vector(60, "1"), matrix(60, "25"));
        List<String> queries = new ArrayList<>();
        AtomicInteger next = new AtomicInteger();
        PrometheusCounterWindow window = new PrometheusCounterWindow((expression, time, type) -> {
            queries.add(type + " " + expression + "@" + time);
            return replies.get(next.getAndIncrement());
        }, 10);

        Assert.assertEquals(250L, window.count("counter{}", 0, 60, false));
        Assert.assertEquals(List.of("vector counter{}@0", "vector counter{}@60",
                                    "vector count_over_time(counter{}[60s])@60",
                                    "vector resets(counter{}[60s])@60",
                                    "vector min_over_time(counter{}[60s])@60",
                                    "vector count_over_time(counter{}[30s])@30", "matrix counter{}[30s]@30",
                                    "vector count_over_time(counter{}[30s])@60", "matrix counter{}[30s]@60"),
                            queries);
    }

    @Test
    public void testSparseResetsReadOnlyAffectedSeries() throws Exception {
        List<Map<String, String>> affected = IntStream.range(0, 9)
                                                       .mapToObj(i -> Map.of("instance", "node." + i))
                                                       .toList();
        List<Map<String, String>> stable = List.of(Map.of("instance", "nodeX0"));
        List<String> rawQueries = new ArrayList<>();
        PrometheusCounterWindow window = mixedWindow(affected, stable, 18, rawQueries,
                                                     query -> mixedMatrix(affected, List.of()));

        Assert.assertEquals(235L, window.count("counter{}", 0, 60, false));
        Assert.assertEquals(1, rawQueries.size());
        Assert.assertTrue(rawQueries.get(0).startsWith("counter{instance=~"));
        Assert.assertTrue(rawQueries.get(0).contains("node\\\\.0"));
    }

    @Test
    public void testCorrelatedLabelsSplitAffectedSeriesIntoExactGroups() throws Exception {
        List<Map<String, String>> affected = new ArrayList<>();
        List<Map<String, String>> stable = new ArrayList<>();
        for (int i = 0; i < 10; i++) {
            Map<String, String> east = Map.of("instance", "node." + i, "zone", "east");
            Map<String, String> noZone = Map.of("instance", "node." + i);
            affected.add(i % 2 == 0 ? east : noZone);
            stable.add(i % 2 == 0 ? noZone : east);
        }
        List<String> rawQueries = new ArrayList<>();
        PrometheusCounterWindow window = mixedWindow(affected, stable, 20, rawQueries, query -> {
            Assert.assertTrue(query.contains("zone=\"east\"") || query.contains("zone=\"\""));
            boolean east = query.contains("zone=\"east\"");
            List<Map<String, String>> group = affected.stream()
                                                      .filter(labels -> labels.containsKey("zone") == east)
                                                      .toList();
            return mixedMatrix(group, List.of());
        });

        Assert.assertEquals(350L, window.count("counter{}", 0, 60, false));
        Assert.assertEquals(2, rawQueries.size());
    }

    @Test
    public void testInterleavedLabelsKeepAnAffordableBulkReadWithinTheQueryLimit() throws Exception {
        assertInterleavedLabels(512, List.of("counter{}[60s]"));
    }

    @Test
    public void testInterleavedGroupsReserveQueriesForLaterGroups() throws Exception {
        assertInterleavedLabels(256, List.of("counter{tag0=\"0\"}[60s]", "counter{tag0=\"1\"}[60s]"));
    }

    private static void assertInterleavedLabels(int maxSamples, List<String> expectedQueries) throws Exception {
        List<Map<String, String>> affected = new ArrayList<>();
        List<Map<String, String>> stable = new ArrayList<>();
        for (int i = 0; i < 256; i++) {
            Map<String, String> labels = new HashMap<>();
            for (int bit = 0; bit < 8; bit++) {
                labels.put("tag" + bit, String.valueOf((i >> bit) & 1));
            }
            (Integer.bitCount(i) % 2 == 0 ? affected : stable).add(labels);
        }
        List<String> rawQueries = new ArrayList<>();
        PrometheusCounterWindow window = mixedWindow(affected, stable, maxSamples, rawQueries, query -> {
            if (query.equals("counter{}[60s]")) {
                return mixedMatrix(affected, stable);
            }
            String value = query.contains("tag0=\"0\"") ? "0" : "1";
            return mixedMatrix(affected.stream().filter(row -> value.equals(row.get("tag0"))).toList(),
                               stable.stream().filter(row -> value.equals(row.get("tag0"))).toList());
        });

        Assert.assertEquals(4480L, window.count("counter{}", 0, 60, false));
        Assert.assertEquals(expectedQueries, rawQueries);
    }

    private static PrometheusCounterWindow mixedWindow(List<Map<String, String>> affected,
                                                        List<Map<String, String>> stable, int maxSamples,
                                                        List<String> rawQueries, Function<String, JsonNode> matrix) {
        List<JsonNode> summaries = List.of(mixedVector(affected, stable, 0, "100", "100"),
                                           mixedVector(affected, stable, 60, "25", "110"),
                                           mixedVector(affected, stable, 60, "2", "2"),
                                           mixedVector(affected, stable, 60, "1", "0"),
                                           mixedVector(affected, stable, 60, "5", "105"));
        AtomicInteger next = new AtomicInteger();
        return new PrometheusCounterWindow((expression, time, type) -> {
            int index = next.getAndIncrement();
            if (index < summaries.size()) {
                return summaries.get(index);
            }
            Assert.assertEquals("matrix", type);
            rawQueries.add(expression);
            return matrix.apply(expression);
        }, maxSamples);
    }

    private static JsonNode mixedVector(List<Map<String, String>> affected, List<Map<String, String>> stable,
                                        long time, String resetValue, String stableValue) {
        List<Map<String, Object>> rows = new ArrayList<>();
        affected.forEach(labels -> rows.add(Map.of("metric", labels, "value", List.of(time, resetValue))));
        stable.forEach(labels -> rows.add(Map.of("metric", labels, "value", List.of(time, stableValue))));
        return new ObjectMapper().valueToTree(rows);
    }

    private static JsonNode mixedMatrix(List<Map<String, String>> affected, List<Map<String, String>> stable) {
        List<Map<String, Object>> rows = new ArrayList<>();
        affected.forEach(labels -> rows.add(Map.of("metric", labels, "values",
                                                List.of(List.of(30, "5"), List.of(60, "25")))));
        stable.forEach(labels -> rows.add(Map.of("metric", labels, "values",
                                              List.of(List.of(30, "105"), List.of(60, "110")))));
        return new ObjectMapper().valueToTree(rows);
    }

    @Test
    public void testNewSeriesWithPositiveMinimumAndResetCountsFromZero() throws Exception {
        ObjectMapper mapper = new ObjectMapper();
        Map<String, String> single = Map.of("instance", "single");
        Map<String, String> reset = Map.of("instance", "reset");
        List<JsonNode> replies = List.of(
                mapper.valueToTree(List.of()),
                mapper.valueToTree(List.of(
                        Map.of("metric", single, "value", List.of(60, "5")),
                        Map.of("metric", reset, "value", List.of(60, "4")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", single, "value", List.of(60, "1")),
                        Map.of("metric", reset, "value", List.of(60, "3")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", single, "value", List.of(60, "0")),
                        Map.of("metric", reset, "value", List.of(60, "1")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", single, "value", List.of(60, "5")),
                        Map.of("metric", reset, "value", List.of(60, "2")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", reset, "values",
                               List.of(List.of(20, "7"), List.of(40, "2"), List.of(60, "4"))))));
        AtomicInteger next = new AtomicInteger();
        PrometheusCounterWindow window = new PrometheusCounterWindow((expression, time, type) ->
                replies.get(next.getAndIncrement()));

        Assert.assertEquals(16L, window.count("counter{}", 0, 60, false));
        Assert.assertEquals(6, next.get());
    }

    @Test
    public void testSeriesStoppingBeforeEndCountsUpToLastInWindowSample() throws Exception {
        ObjectMapper mapper = new ObjectMapper();
        Map<String, String> live = Map.of("instance", "live");
        Map<String, String> retired = Map.of("instance", "retired");
        Map<String, String> ephemeral = Map.of("instance", "ephemeral");
        List<JsonNode> replies = List.of(
                mapper.valueToTree(List.of(
                        Map.of("metric", live, "value", List.of(0, "10")),
                        Map.of("metric", retired, "value", List.of(0, "20")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", live, "value", List.of(60, "25")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", live, "value", List.of(60, "2")),
                        Map.of("metric", retired, "value", List.of(60, "2")),
                        Map.of("metric", ephemeral, "value", List.of(60, "3")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", live, "value", List.of(60, "0")),
                        Map.of("metric", retired, "value", List.of(60, "0")),
                        Map.of("metric", ephemeral, "value", List.of(60, "1")))),
                mapper.valueToTree(List.of(
                        Map.of("metric", live, "value", List.of(60, "15")),
                        Map.of("metric", retired, "value", List.of(60, "24")),
                        Map.of("metric", ephemeral, "value", List.of(60, "2")))));
        JsonNode retiredRaw = mapper.valueToTree(List.of(
                Map.of("metric", retired, "values",
                       List.of(List.of(10, "24"), List.of(20, "30")))));
        JsonNode ephemeralRaw = mapper.valueToTree(List.of(
                Map.of("metric", ephemeral, "values",
                       List.of(List.of(15, "5"), List.of(25, "2"), List.of(35, "6")))));
        List<String> rawQueries = new ArrayList<>();
        AtomicInteger next = new AtomicInteger();
        PrometheusCounterWindow window = new PrometheusCounterWindow((expression, time, type) -> {
            if ("matrix".equals(type)) {
                rawQueries.add(expression);
                return expression.contains("retired") ? retiredRaw : ephemeralRaw;
            }
            return replies.get(next.getAndIncrement());
        });

        // live: 25 - 10 = 15, retired: 30 - 20 = 10, ephemeral: 5 + 2 + (6 - 2) = 11.
        Assert.assertEquals(36L, window.count("counter{}", 0, 60, false));
        Assert.assertEquals(2, rawQueries.size());
    }

    private static JsonNode vector(long time, String value) {
        return rows("value", time, value);
    }

    private static JsonNode matrix(long time, String value) {
        return rows("values", time, value);
    }

    private static JsonNode rows(String field, long time, String value) {
        List<Map<String, Object>> rows = new ArrayList<>();
        for (int i = 0; i < 10; i++) {
            List<Object> sample = List.of(time, value);
            Object samples = "values".equals(field) ? List.of(sample) : sample;
            rows.add(Map.of("metric", Map.of("instance", "series-" + i), field, samples));
        }
        return new ObjectMapper().valueToTree(rows);
    }
}
