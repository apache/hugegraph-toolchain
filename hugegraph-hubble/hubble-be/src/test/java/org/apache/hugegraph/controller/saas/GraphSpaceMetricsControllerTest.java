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

import java.util.Collections;
import java.util.HashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.BiFunction;

import org.apache.hugegraph.api.graph.GraphMetricsAPI.TypeCount;
import org.apache.hugegraph.api.graph.GraphMetricsAPI.TypeCounts;
import org.apache.hugegraph.controller.saas.GraphMetricsController.EvCountEntity;
import org.apache.hugegraph.controller.saas.GraphMetricsController.SchemaCount;
import org.apache.hugegraph.controller.saas.GraphMetricsController.SchemaMetrics;
import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.service.graphs.GraphsService;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.http.HttpStatus;
import org.springframework.test.util.ReflectionTestUtils;

public class GraphSpaceMetricsControllerTest {

    private static final String SPACE = "DEFAULT";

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
            Assert.assertEquals(Long.valueOf(0L), missing.getVerticesCount());
            Assert.assertEquals(Long.valueOf(0L), missing.getEdgesCount());
            Assert.assertNull(missing.getUpdateTime());
        }

        Assert.assertEquals(Map.of("person", 2L, "device", 3L),
                            first.getTypeCounts().get(day).getVertices());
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
        Mockito.when(graphManager.getTypeCounts(Mockito.anyString(), Mockito.anyString()))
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
