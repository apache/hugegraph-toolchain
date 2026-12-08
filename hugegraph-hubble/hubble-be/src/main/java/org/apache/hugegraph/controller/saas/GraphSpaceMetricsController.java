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

import java.util.ArrayList;
import java.util.Date;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.Set;

import org.apache.hugegraph.util.HubbleUtil;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.format.annotation.DateTimeFormat;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

import org.apache.hugegraph.api.graph.GraphMetricsAPI;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.controller.BaseController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.service.graphs.GraphsService;

import lombok.extern.slf4j.Slf4j;

@Slf4j
@RestController
@RequestMapping({Constant.API_VERSION + "graphspaces/{graphspace}/metrics",
                 Constant.API_VERSION + "/graphspaces/{graphspace}/metrics"})
public class GraphSpaceMetricsController extends BaseController {
    @Autowired
    private GraphsService g;

    @GetMapping("element")
    public Object elementMetrics(
            @PathVariable("graphspace") String graphSpace,
            @DateTimeFormat(pattern = "yyyyMMdd") String from,
            @RequestParam(name = "to", required = true)
            @DateTimeFormat(pattern = "yyyyMMdd") String to) {
        HugeClient client = this.authClient(graphSpace, null);
        Set<String> graphs = g.listGraphNames(client, graphSpace, "");

        Map<String, GraphMetricsAPI.TypeCount> gsTypeCounts = new HashMap<>();
        Map<String, Integer> graphsReported = new HashMap<>();

        for (String graph : graphs) {
            client.assignGraph(graphSpace, graph);
            Map<String, GraphMetricsAPI.TypeCount> history =
                    GraphMetricsController.readTypeHistory(client, from, to);
            history.forEach((date, sample) -> {
                if (sample != null && hasCounts(sample.getVertices()) && hasCounts(sample.getEdges())) {
                    mergeSnapshot(gsTypeCounts, date, sample);
                    graphsReported.merge(date, 1, Integer::sum);
                } else {
                    gsTypeCounts.putIfAbsent(date, null);
                }
            });
        }

        List<GraphMetricsController.EvCountEntity> list = new ArrayList<>();
        gsTypeCounts.forEach((date, sample) -> {
            GraphMetricsAPI.TypeCount total =
                    graphsReported.getOrDefault(date, 0) == graphs.size() ? sample : null;
            list.add(new GraphMetricsController.EvCountEntity(date, total));
        });
        return list;
    }

    private static boolean hasCounts(Map<String, Long> counts) {
        return counts != null && counts.values().stream().noneMatch(Objects::isNull);
    }

    @GetMapping("schema")
    public Object schemaMetrics(
            @PathVariable("graphspace") String graphSpace) {
        HugeClient client = this.authClient(graphSpace, null);
        Set<String> graphs = g.listGraphNames(client, graphSpace, "");
        GraphMetricsController.SchemaCount<Integer> schemaCount =
                new GraphMetricsController.SchemaCount<>(0, 0, 0, 0);
        if (graphs.isEmpty()) {
            return new GraphMetricsController.SchemaMetrics(
                    new GraphMetricsController.SchemaCount<>(0.0, 0.0, 0.0, 0.0), schemaCount);
        }

        String today = HubbleUtil.dateFormatDay(new Date());

        // 获取当前日期前14天的记录
        List<String> dateRange = GraphMetricsController.getRangeDate(today, -13);

        Map<String, GraphMetricsAPI.TypeCount> gsTypeCounts = new HashMap<>();
        Set<String> completeDates = new HashSet<>(dateRange.subList(0, 13));

        for (String graph : graphs) {
            client.assignGraph(graphSpace, graph);
            Map<String, GraphMetricsAPI.TypeCount> history =
                    GraphMetricsController.readTypeHistory(client, dateRange.get(0), dateRange.get(13));
            history.forEach((date, sample) -> mergeSnapshot(gsTypeCounts, date, sample));
            completeDates.removeIf(date -> !GraphMetricsController.hasSchemaSnapshot(history, date));
            schemaCount.pk += client.schema().getPropertyKeys().size();
            schemaCount.vl += client.schema().getVertexLabels().size();
            schemaCount.el += client.schema().getEdgeLabels().size();
            schemaCount.il += client.schema().getIndexLabels().size();
        }

        // A summed day is usable only when every graph reported a schema snapshot for it.
        gsTypeCounts.keySet().retainAll(completeDates);
        GraphMetricsController.SchemaCount<Double> schemaWeekRate =
                GraphMetricsController.weeklyGrowthRate(gsTypeCounts, dateRange, schemaCount);

        return new GraphMetricsController.SchemaMetrics(schemaWeekRate,
                                                        schemaCount);
    }

    private void mergeSnapshot(Map<String, GraphMetricsAPI.TypeCount> merged, String date,
                               GraphMetricsAPI.TypeCount sample) {
        if (sample == null) {
            merged.putIfAbsent(date, null);
            return;
        }
        GraphMetricsAPI.TypeCount total = merged.computeIfAbsent(date, ignored ->
                new GraphMetricsAPI.TypeCount(null, new HashMap<>(), new HashMap<>(),
                                              new HashMap<>()));
        String updateTime = sample.getDatetime();
        if (updateTime != null && (total.getDatetime() == null ||
                                  updateTime.compareTo(total.getDatetime()) > 0)) {
            total.setDatetime(updateTime);
        }
        mergeCounts(total.getVertices(), sample.getVertices());
        mergeCounts(total.getEdges(), sample.getEdges());
        mergeCounts(total.getSchemas(), sample.getSchemas());
    }

    private void mergeCounts(Map<String, Long> totals, Map<String, Long> counts) {
        if (counts == null) {
            return;
        }
        for (Map.Entry<String, Long> entry : counts.entrySet()) {
            if (entry.getValue() != null) {
                totals.merge(entry.getKey(), entry.getValue(), Long::sum);
            }
        }
    }

}
