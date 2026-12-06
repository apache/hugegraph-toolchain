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
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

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
