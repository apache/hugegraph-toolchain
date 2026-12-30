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

import com.fasterxml.jackson.annotation.JsonProperty;
import lombok.AllArgsConstructor;
import lombok.Builder;
import lombok.Data;
import lombok.NoArgsConstructor;
import lombok.extern.slf4j.Slf4j;
import org.apache.hugegraph.api.graph.GraphMetricsAPI;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.controller.BaseController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.HugeException;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.rest.ClientException;
import org.apache.hugegraph.util.HubbleUtil;
import org.apache.hugegraph.util.E;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.format.annotation.DateTimeFormat;
import org.springframework.http.HttpStatus;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

import java.io.IOException;
import java.math.BigDecimal;
import java.math.RoundingMode;
import java.time.LocalDate;
import java.time.format.DateTimeFormatter;
import java.util.ArrayList;
import java.util.Date;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.stream.Collectors;

@Slf4j
@RestController
@RequestMapping({Constant.API_VERSION + "graphspaces/{graphspace}/graphs/{graph}/metrics",
                 Constant.API_VERSION + "/graphspaces/{graphspace}/graphs/{graph}/metrics"})
public class GraphMetricsController extends BaseController {
    private static final Logger LOG = LoggerFactory.getLogger(
            GraphMetricsController.class);

    @GetMapping("schema")
    public Object schemaMetrics(@PathVariable("graphspace") String graphSpace,
                                @PathVariable("graph") String graph) {

        HugeClient client = this.authClient(graphSpace, graph);
        String today = HubbleUtil.dateFormatDay(new Date());

        // 获取当前日期前14天的记录
        List<String> dateRange = getRangeDate(today, -13);

        LOG.info("schema metrics info: query type count from = [{}], to = [{}]",
                 dateRange.get(0), dateRange.get(13));

        SchemaCount<Integer> schemaCount =
                new SchemaCount<>(client.schema().getPropertyKeys().size(),
                                client.schema().getVertexLabels().size(),
                                client.schema().getEdgeLabels().size(),
                                client.schema().getIndexLabels().size());

        Map<String, GraphMetricsAPI.TypeCount> history =
                readTypeHistory(client, dateRange.get(0), dateRange.get(dateRange.size() - 1));
        SchemaCount<Double> schemaWeekRate = weeklyGrowthRate(history, dateRange, schemaCount);

        return new SchemaMetrics(schemaWeekRate, schemaCount);
    }

    /**
     * @return 返回当前日期前14天的日期列表
     */
    @GetMapping("element")
    public Object elementMetrics(
            @PathVariable("graphspace") String graphSpace,
            @PathVariable("graph") String graph,
            @RequestParam(name = "from", required = true)
            @DateTimeFormat(pattern = "yyyyMMdd") String from,
            @RequestParam(name = "to", required = true)
            @DateTimeFormat(pattern = "yyyyMMdd") String to) {
        HugeClient client = this.authClient(graphSpace, graph);
        return getEvCount(client, graphSpace, graph, from, to);
    }

    /**
     * 统计单种类型顶点或者边的日增长率及其存量数据增长率
     * 及其他统计信息
     * @param from 起始日期
     * @param to 终止日期
     * @param type 顶点或边
     * @param schema schema名称
     * @return
     */
    @GetMapping("element/schema")
    public Object elementSchemaMetrics(
            @PathVariable("graphspace") String graphSpace,
            @PathVariable("graph") String graph,
            @RequestParam(name = "from", required = true)
            @DateTimeFormat(pattern = "yyyyMMdd") String from,
            @RequestParam(name = "to", required = true)
            @DateTimeFormat(pattern = "yyyyMMdd") String to,
            @RequestParam(name = "type", required = true) String type,
            @RequestParam(name = "schema", required = true) String schema) {
        // 校验type参数
        E.checkArgument("vertex".equals(type) || "edge".equals(type),
                        String.format("type must in [vertex, edge], but got '%s'", type));

        // 校验schema存不存在
        HugeClient client = this.authClient(graphSpace, graph);
        boolean schemaExisted = false;
        if ("vertex".equals(type)) {
            schemaExisted = client.schema().getVertexLabel(schema) != null;
        } else {
            schemaExisted = client.schema().getEdgeLabel(schema) != null;
        }
        E.checkArgument(schemaExisted,
                        String.format("schema '%s' not existed", schema));

        // 计算单种类型顶点或者边的日增长率及其存量数据增长率
        PerEvEntity result = calGrowthRates(client, type, schema);

        // 组织当前schema顶点或者边按日期分布的数据
        ArrayList<ItemCount> itemCounts = new ArrayList<>();
        for (Map.Entry<String, GraphMetricsAPI.TypeCount> entry :
                readTypeHistory(client, from, to).entrySet()) {
            String k = entry.getKey();
            GraphMetricsAPI.TypeCount v = entry.getValue();
            if (v == null) {
                itemCounts.add(new ItemCount(k, null, null));
            } else {
                itemCounts.add(new ItemCount(k, v.getDatetime(),
                                             getEleCount(type, schema, v)));
            }
        }
        result.setCountBySchema(itemCounts);

        return result;
    }

    private PerEvEntity calGrowthRates(HugeClient client, String type,
                                       String schema) {
        String today = HubbleUtil.dateFormatDay(new Date());
        List<String> last4Days = getRangeDate(today, -3);
        Map<String, GraphMetricsAPI.TypeCount> counts =
                readTypeHistory(client, last4Days.get(0), last4Days.get(2));

        Long oldestTotal = getEleCount(type, schema, counts.get(last4Days.get(0)));
        Long previousTotal = getEleCount(type, schema, counts.get(last4Days.get(1)));
        Long recentTotal = getEleCount(type, schema, counts.get(last4Days.get(2)));
        boolean hasRecentPair = previousTotal != null && recentTotal != null;
        Long added = hasRecentPair ? recentTotal - previousTotal : null;
        Double addedGrowth = added != null && oldestTotal != null ?
                             netAdditionGrowthRate(previousTotal - oldestTotal, added) : null;

        return PerEvEntity.builder()
                          .addedGrowthRate(addedGrowth)
                          .totalGrowthRate(hasRecentPair ? growthRate(previousTotal, recentTotal) : null)
                          .preDayAdded(added)
                          .preDayTotal(recentTotal)
                          .type(schema).build();
    }

    public static List<EvCountEntity> getEvCount(HugeClient client, String gs,
                                                 String graph, String from,
                                                 String to) {
        client.assignGraph(gs, graph);
        List<EvCountEntity> list = new ArrayList<>();
        for (Map.Entry<String, GraphMetricsAPI.TypeCount> entry :
                readTypeHistory(client, from, to).entrySet()) {
            list.add(new EvCountEntity(entry.getKey(), entry.getValue()));
        }
        return list;

    }

    static Map<String, GraphMetricsAPI.TypeCount> readTypeHistory(HugeClient client,
                                                                 String from, String to) {
        GraphMetricsAPI.TypeCounts history;
        try {
            history = client.graph().getTypeCountsOrThrow(from, to);
        } catch (ServerException e) {
            if (e.status() == HttpStatus.UNAUTHORIZED.value()) {
                throw new ExternalException(e.status(), "metrics.history.unauthorized");
            }
            if (e.status() == HttpStatus.FORBIDDEN.value()) {
                throw new ExternalException(e.status(), "metrics.history.forbidden");
            }
            throw new ExternalException(HttpStatus.BAD_GATEWAY.value(), "metrics.history.unavailable");
        } catch (ClientException e) {
            throw new ExternalException(HttpStatus.BAD_GATEWAY.value(), "metrics.history.unavailable");
        } catch (Exception e) {
            // The REST client can propagate a checked transport exception without declaring it.
            if (e instanceof IOException) {
                throw new ExternalException(HttpStatus.BAD_GATEWAY.value(),
                                            "metrics.history.unavailable", e);
            }
            throw e;
        }
        if (history == null) {
            throw new ExternalException(HttpStatus.BAD_GATEWAY.value(), "metrics.history.unavailable");
        }
        Map<String, GraphMetricsAPI.TypeCount> samples = history.getTypeCounts();
        return samples == null ? Collections.emptyMap() : samples;
    }

    private Long getEleCount(String type, String schema,
                             GraphMetricsAPI.TypeCount typeCount) {
        if (typeCount == null) {
            return null;
        }

        Map<String, Long> countMap;
        if ("vertex".equals(type)) {
            countMap = typeCount.getVertices();
        } else if ("edge".equals(type)) {
            countMap = typeCount.getEdges();
        } else {
            throw new HugeException("undefine type: type must in [vertex, edge]");
        }

        return countMap == null ? null : countMap.getOrDefault(schema, 0L);
    }

    /**
     * 计算周增长率
     *
     * @param map  日期范围下类型统计数据
     * @param dateRange   日期范围
     * @param todaySchema 当前日期下的schema统计
     * @return schema的周增长率
     */
    public static SchemaCount<Double> weeklyGrowthRate(
            Map<String, GraphMetricsAPI.TypeCount> map,
            List<String> dateRange,
            SchemaCount<Integer> todaySchema) {

        E.checkArgument(dateRange.size() == 14,
                        "The weekly growth date range size must be 14");
        for (String date : dateRange.subList(0, 13)) {
            if (!hasSchemaSnapshot(map, date)) {
                return new SchemaCount<>();
            }
        }

        SchemaCount<Long> previous = sumSchemaCounts(map, dateRange.subList(0, 7));
        SchemaCount<Long> current = sumSchemaCounts(map, dateRange.subList(7, 13));
        current.pk += todaySchema.pk;
        current.vl += todaySchema.vl;
        current.el += todaySchema.el;
        current.il += todaySchema.il;
        return new SchemaCount<>(growthRate(previous.pk, current.pk),
                                 growthRate(previous.vl, current.vl),
                                 growthRate(previous.el, current.el),
                                 growthRate(previous.il, current.il));
    }

    static boolean hasSchemaSnapshot(Map<String, GraphMetricsAPI.TypeCount> counts, String date) {
        GraphMetricsAPI.TypeCount snapshot = counts == null ? null : counts.get(date);
        return snapshot != null && snapshot.getSchemas() != null;
    }

    private static SchemaCount<Long> sumSchemaCounts(
            Map<String, GraphMetricsAPI.TypeCount> counts, List<String> dates) {
        SchemaCount<Long> total = new SchemaCount<>(0L, 0L, 0L, 0L);
        for (String date : dates) {
            Map<String, Long> schemas = counts.get(date).getSchemas();
            total.pk += schemaCount(schemas, "pk_count");
            total.vl += schemaCount(schemas, "vl_count");
            total.el += schemaCount(schemas, "el_count");
            total.il += schemaCount(schemas, "il_count");
        }
        return total;
    }

    private static long schemaCount(Map<String, Long> schemas, String key) {
        Long count = schemas.get(key);
        return count == null ? 0L : count;
    }

    /**
     * Measure the signed change in daily net additions relative to the
     * magnitude of the previous change. A zero baseline uses the current sign.
     */
    private static double netAdditionGrowthRate(long previous, long current) {
        if (previous == 0L) {
            return Long.signum(current);
        }
        return BigDecimal.valueOf(current).subtract(BigDecimal.valueOf(previous))
                         .divide(BigDecimal.valueOf(previous).abs(), 2, RoundingMode.HALF_EVEN)
                         .doubleValue();
    }

    /**
     * @return num2 - num1 相比于 num1 的增长率
     * 只保留两位小数
     */
    private static Double growthRate(Long num1, Long num2) {
        E.checkArgument(num1 != null, "num1 can't be null");
        E.checkArgument(num2 != null, "num2 can't be null");
        E.checkArgument(num1 >= 0, "num1 must be non-negative");
        E.checkArgument(num2 >= 0, "num2 must be non-negative");
        if (num1 == 0 && num2 == 0) {
            return 0.0;
        }
        if (num1 == 0) {
            return 1.0;
        }
        if (num2 == 0) {
            return -1.0;
        }
        return BigDecimal.valueOf(num2).subtract(BigDecimal.valueOf(num1))
                         .divide(BigDecimal.valueOf(num1), 2, RoundingMode.HALF_EVEN)
                         .doubleValue();
    }

    public static List<String> getRangeDate(String start, int days) {
        LocalDate date = LocalDate.parse(start, DateTimeFormatter.BASIC_ISO_DATE);
        LocalDate first = days < 0 ? date.plusDays(days) : date;
        LocalDate last = days > 0 ? date.plusDays(days) : date;
        return first.datesUntil(last.plusDays(1))
                    .map(DateTimeFormatter.BASIC_ISO_DATE::format)
                    .collect(Collectors.toList());
    }

    @Data
    @NoArgsConstructor
    @AllArgsConstructor
    @Builder
    public static class PerEvEntity {
        @JsonProperty("total_growth_rate")
        public Double totalGrowthRate = 0.0;
        @JsonProperty("added_growth_rate")
        public Double addedGrowthRate = 0.0;

        @JsonProperty("pre_day_total")
        public Long preDayTotal = 0L;
        @JsonProperty("pre_day_added")
        public Long preDayAdded = 0L;
        @JsonProperty("type")
        public String type;
        @JsonProperty("count_by_schema")
        public List<ItemCount> countBySchema = new ArrayList<>();
    }

    @Data
    @NoArgsConstructor
    @AllArgsConstructor
    @Builder
    public static class EvCountEntity {
        @JsonProperty("vertices_count")
        public Long verticesCount;

        @JsonProperty("edges_count")
        public Long edgesCount;

        @JsonProperty("date")
        public String date;

        @JsonProperty("update_time")
        public String updateTime;

        @JsonProperty("vertices")
        public List<Item> vertices = new ArrayList<>();
        @JsonProperty("edges")
        public List<Item> edges = new ArrayList<>();

        public EvCountEntity(String date, GraphMetricsAPI.TypeCount typeCount) {
            this.date = date;
            if (typeCount == null) {
                return;
            }
            this.vertices = mergeItem(typeCount.getVertices());
            this.edges = mergeItem(typeCount.getEdges());
            this.updateTime = typeCount.getDatetime();
            this.verticesCount = mergeCount(typeCount.getVertices());
            this.edgesCount = mergeCount(typeCount.getEdges());
        }

        private List<Item> mergeItem(Map<String, Long> evTypeCount) {
            ArrayList<Item> list = new ArrayList<>();
            if (evTypeCount == null) {
                return list;
            }
            for (Map.Entry<String, Long> entry : evTypeCount.entrySet()) {
                Item item = new Item(entry.getKey(), entry.getValue());
                list.add(item);
            }
            return list;
        }

        private Long mergeCount(Map<String, Long> map) {
            if (map == null) {
                return null;
            }
            long count = 0L;
            for (Long value : map.values()) {
                if (value == null) {
                    return null;
                }
                count += value;
            }
            return count;
        }
    }

    @Data
    @NoArgsConstructor
    @AllArgsConstructor
    @Builder
    public static class Item {
        @JsonProperty("type")
        private String type;

        @JsonProperty("count")
        private Long count;
    }

    @Data
    @NoArgsConstructor
    @AllArgsConstructor
    @Builder
    public static class ItemCount {
        @JsonProperty("date")
        private String date;

        @JsonProperty("update_time")
        private String updateTime;

        @JsonProperty("count")
        private Long count;
    }

    @Data
    @NoArgsConstructor
    @AllArgsConstructor
    @Builder
    public static class SchemaMetrics {
        @JsonProperty("weekly_growth_rate")
        private SchemaCount<Double> weeklyGrowthRate;

        @JsonProperty("item_count")
        private SchemaCount<Integer> itemCount;
    }

    @Data
    @NoArgsConstructor
    @AllArgsConstructor
    @Builder
    public static class SchemaCount<T> {
        @JsonProperty("pk")
        public T pk;

        @JsonProperty("vl")
        public T vl;

        @JsonProperty("el")
        public T el;

        @JsonProperty("il")
        public T il;
    }

}
