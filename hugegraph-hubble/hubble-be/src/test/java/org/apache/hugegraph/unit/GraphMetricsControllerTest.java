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

import java.time.LocalDate;
import java.time.format.DateTimeFormatter;
import java.time.format.DateTimeParseException;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.HashMap;
import java.util.Locale;
import java.util.Map;

import org.junit.Test;
import org.mockito.Mockito;

import org.apache.hugegraph.api.graph.GraphMetricsAPI.TypeCount;
import org.apache.hugegraph.api.graph.GraphMetricsAPI.TypeCounts;
import org.apache.hugegraph.controller.saas.GraphMetricsController;
import org.apache.hugegraph.controller.saas.GraphMetricsController.PerEvEntity;
import org.apache.hugegraph.controller.saas.GraphMetricsController.SchemaCount;
import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.apache.hugegraph.testutil.Assert;

public class GraphMetricsControllerTest {

    private static final String LABEL = "sample";

    @Test
    public void testVertexNetGrowthWhenDeletionSlowsOrAccelerates() {
        assertElementGrowth("vertex", 100L, 90L, 85L, 0.5, -0.06);
        assertElementGrowth("vertex", 100L, 95L, 85L, -1.0, -0.11);
        assertElementGrowth("vertex", 100L, 95L, 95L, 1.0, 0.0);
    }

    @Test
    public void testEdgeNetGrowthWhenNetChangeCrossesZero() {
        assertElementGrowth("edge", 100L, 90L, 95L, 1.5, 0.06);
        assertElementGrowth("edge", 100L, 110L, 105L, -1.5, -0.05);
        assertElementGrowth("edge", 100L, 110L, 110L, -1.0, 0.0);
    }

    @Test
    public void testElementNetGrowthWithZeroPreviousChangeAndNormalGrowth() {
        for (String type : List.of("vertex", "edge")) {
            assertElementGrowth(type, 100L, 100L, 95L, -1.0, -0.05);
            assertElementGrowth(type, 100L, 100L, 105L, 1.0, 0.05);
            assertElementGrowth(type, 100L, 100L, 100L, 0.0, 0.0);
            assertElementGrowth(type, 100L, 110L, 130L, 1.0, 0.18);
            assertElementGrowth(type, 10L, 10L, 0L, -1.0, -1.0);
        }
    }

    @Test
    public void testMissingDailySamplesLeaveOnlyDerivableMetrics() {
        for (String type : List.of("vertex", "edge")) {
            PerEvEntity missingPrevious = elementGrowth(type, 20L, null, 10L);
            Assert.assertNull(missingPrevious.getAddedGrowthRate());
            Assert.assertNull(missingPrevious.getTotalGrowthRate());
            Assert.assertNull(missingPrevious.getPreDayAdded());
            Assert.assertEquals(Long.valueOf(10L), missingPrevious.getPreDayTotal());

            PerEvEntity missingOldest = elementGrowth(type, null, 10L, 20L);
            Assert.assertNull(missingOldest.getAddedGrowthRate());
            Assert.assertEquals(1.0, missingOldest.getTotalGrowthRate(), 0.0);
            Assert.assertEquals(Long.valueOf(10L), missingOldest.getPreDayAdded());
            Assert.assertEquals(Long.valueOf(20L), missingOldest.getPreDayTotal());

            PerEvEntity missingRecent = elementGrowth(type, 10L, 20L, null);
            Assert.assertNull(missingRecent.getAddedGrowthRate());
            Assert.assertNull(missingRecent.getTotalGrowthRate());
            Assert.assertNull(missingRecent.getPreDayAdded());
            Assert.assertNull(missingRecent.getPreDayTotal());
        }
    }

    @Test
    public void testRecordedZeroProducesGrowthRates() {
        for (String type : List.of("vertex", "edge")) {
            assertElementGrowth(type, 20L, 0L, 10L, 1.5, 1.0);
        }
    }

    private static void assertElementGrowth(String type, long oldest, long previous, long recent,
                                            double addedGrowth, double totalGrowth) {
        PerEvEntity metrics = elementGrowth(type, oldest, previous, recent);
        Assert.assertEquals(addedGrowth, metrics.getAddedGrowthRate(), 0.0);
        Assert.assertEquals(totalGrowth, metrics.getTotalGrowthRate(), 0.0);
        Assert.assertEquals(Long.valueOf(recent), metrics.getPreDayTotal());
        Assert.assertEquals(Long.valueOf(recent - previous), metrics.getPreDayAdded());
    }

    private static PerEvEntity elementGrowth(String type, Long oldest, Long previous, Long recent) {
        GraphManager graph = Mockito.mock(GraphManager.class);
        SchemaManager schema = Mockito.mock(SchemaManager.class);
        HugeClient client = Mockito.mock(HugeClient.class);
        Mockito.when(client.graph()).thenReturn(graph);
        Mockito.when(client.schema()).thenReturn(schema);
        if ("vertex".equals(type)) {
            VertexLabel label = Mockito.mock(VertexLabel.class);
            Mockito.when(schema.getVertexLabel(LABEL)).thenReturn(label);
        } else {
            EdgeLabel label = Mockito.mock(EdgeLabel.class);
            Mockito.when(schema.getEdgeLabel(LABEL)).thenReturn(label);
        }
        Mockito.when(graph.getTypeCounts(Mockito.anyString(), Mockito.anyString())).thenAnswer(call -> {
            LocalDate start = LocalDate.parse(call.getArgument(0), DateTimeFormatter.BASIC_ISO_DATE);
            Long[] totals = {oldest, previous, recent};
            Map<String, TypeCount> counts = new HashMap<>();
            for (int i = 0; i < totals.length; i++) {
                if (totals[i] == null) {
                    continue;
                }
                String day = start.plusDays(i).format(DateTimeFormatter.BASIC_ISO_DATE);
                Map<String, Long> labels = Map.of(LABEL, totals[i]);
                TypeCount count = "vertex".equals(type)
                                  ? TypeCount.builder().vertices(labels).build()
                                  : TypeCount.builder().edges(labels).build();
                counts.put(day, count);
            }
            return new TypeCounts(counts);
        });
        GraphMetricsController controller = new GraphMetricsController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graphName) {
                Assert.assertEquals("space", graphSpace);
                Assert.assertEquals("graph", graphName);
                return client;
            }
        };

        PerEvEntity metrics = (PerEvEntity) controller.elementSchemaMetrics(
                "space", "graph", "20260701", "20260703", type, LABEL);
        Mockito.verify(graph, Mockito.times(2)).getTypeCounts(Mockito.anyString(), Mockito.anyString());
        Mockito.verifyNoMoreInteractions(graph);
        return metrics;
    }

    @Test
    public void testGrowthRatesAreIndependentOfLocaleAndAcceptPartialSchemas() {
        Locale previous = Locale.getDefault(Locale.Category.FORMAT);
        try {
            Locale.setDefault(Locale.Category.FORMAT, Locale.GERMANY);
            List<String> dates = GraphMetricsController.getRangeDate("20260714", -13);
            Map<String, TypeCount> counts = new HashMap<>();
            counts.put(dates.get(0), TypeCount.builder().schemas(
                    Map.of("pk_count", 8L, "vl_count", 4L, "el_count", 3L)).build());
            counts.put(dates.get(1), new TypeCount());
            counts.put(dates.get(7), TypeCount.builder().schemas(Map.of("pk_count", 2L)).build());
            SchemaCount<Double> result = GraphMetricsController.weeklyGrowthRate(
                    counts, dates, new SchemaCount<>(8, 3, 2, 1));

            Assert.assertEquals(0.25, result.pk, 0.0);
            Assert.assertEquals(-0.25, result.vl, 0.0);
            Assert.assertEquals(-0.33, result.el, 0.0);
            Assert.assertEquals(1.0, result.il, 0.0);
        } finally {
            Locale.setDefault(Locale.Category.FORMAT, previous);
        }
    }

    @Test
    public void testDateRangesCrossLeapDayAndYearBoundary() {
        Assert.assertEquals(List.of("20240228", "20240229", "20240301"),
                            GraphMetricsController.getRangeDate("20240301", -2));
        Assert.assertEquals(List.of("20251231", "20260101", "20260102"),
                            GraphMetricsController.getRangeDate("20251231", 2));
        Assert.assertEquals(List.of("20260101"),
                            GraphMetricsController.getRangeDate("20260101", 0));
    }

    @Test(expected = DateTimeParseException.class)
    public void testInvalidDateIsRejected() {
        GraphMetricsController.getRangeDate("20260229", -1);
    }

    @Test
    public void testWeeklyGrowthRateAcceptsSparseTypeCounts() {
        List<String> dateRange = Arrays.asList(
                "20260701", "20260702", "20260703", "20260704",
                "20260705", "20260706", "20260707", "20260708",
                "20260709", "20260710", "20260711", "20260712",
                "20260713", "20260714"
        );
        SchemaCount<Integer> today = new SchemaCount<>(1, 2, 3, 4);

        SchemaCount<Double> result = GraphMetricsController.weeklyGrowthRate(
                Collections.emptyMap(), dateRange, today);

        Assert.assertEquals(1.0, result.pk);
        Assert.assertEquals(1.0, result.vl);
        Assert.assertEquals(1.0, result.el);
        Assert.assertEquals(1.0, result.il);
    }
}
