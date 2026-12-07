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
import java.util.Set;

import org.apache.hugegraph.util.HubbleUtil;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.format.annotation.DateTimeFormat;
import org.springframework.http.HttpStatus;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

import org.apache.hugegraph.api.graph.GraphMetricsAPI;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.controller.BaseController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.service.graphs.GraphsService;

import lombok.extern.slf4j.Slf4j;

@Slf4j
@RestController
@RequestMapping(Constant.API_VERSION + "/graphspaces/{graphspace}/metrics")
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

        for (String graph : graphs) {
            client.assignGraph(graphSpace, graph);
            GraphMetricsAPI.TypeCounts typeCounts =
                    client.graph().getTypeCounts(from, to);
            mergeHistory(gsTypeCounts, typeCounts);
        }

        List<GraphMetricsController.EvCountEntity> list = new ArrayList<>();
        for (Map.Entry<String, GraphMetricsAPI.TypeCount> entry :
                gsTypeCounts.entrySet()) {
            list.add(new GraphMetricsController.EvCountEntity(entry.getKey(),
                                                              entry.getValue()));
        }
        return list;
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
            GraphMetricsAPI.TypeCounts typeCounts =
                    client.graph().getTypeCounts(dateRange.get(0), dateRange.get(13));
            mergeHistory(gsTypeCounts, typeCounts);
            completeDates.removeIf(date -> !GraphMetricsController.hasSchemaSnapshot(typeCounts.getTypeCounts(), date));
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

    private void mergeHistory(
            Map<String, GraphMetricsAPI.TypeCount> merged,
            GraphMetricsAPI.TypeCounts history) {
        if (history == null) {
            throw new ExternalException(HttpStatus.BAD_GATEWAY.value(),
                                        "graphspace.metrics.history.unavailable");
        }
        if (history.getTypeCounts() == null) {
            return;
        }
        for (Map.Entry<String, GraphMetricsAPI.TypeCount> entry :
                history.getTypeCounts().entrySet()) {
            String date = entry.getKey();
            GraphMetricsAPI.TypeCount current = entry.getValue();
            if (current == null) {
                merged.putIfAbsent(date, null);
                continue;
            }
            GraphMetricsAPI.TypeCount total = merged.computeIfAbsent(date, ignored ->
                    new GraphMetricsAPI.TypeCount(null, new HashMap<>(), new HashMap<>(),
                                                  new HashMap<>()));
            String updateTime = current.getDatetime();
            if (updateTime != null && (total.getDatetime() == null ||
                                      updateTime.compareTo(total.getDatetime()) > 0)) {
                total.setDatetime(updateTime);
            }
            mergeCounts(total.getVertices(), current.getVertices());
            mergeCounts(total.getEdges(), current.getEdges());
            mergeCounts(total.getSchemas(), current.getSchemas());
        }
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
