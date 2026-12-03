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

import com.fasterxml.jackson.databind.JsonNode;
import lombok.extern.slf4j.Slf4j;
import okhttp3.Response;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.rest.AbstractRestClient;
import org.apache.hugegraph.rest.RestResult;
import org.apache.hugegraph.rest.SerializeException;
import org.apache.hugegraph.util.HubbleUtil;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.http.HttpStatus;
import org.springframework.stereotype.Service;

import java.io.IOException;
import java.math.BigDecimal;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;

/**
 * Requests metrics data stored by Prometheus.
 */

@Slf4j
@Service
public class PrometheusService {

    private static final String Q_PATH = "api/v1/query";
    private static final String Q_RANGE_PATH = "api/v1/query_range";
    private static final BigDecimal MAX_COUNT = BigDecimal.valueOf(Long.MAX_VALUE);

    @Autowired
    private HugeConfig config;

    private MetricsClient client;

    public PrometheusService() {
    }

    public PrometheusService(String prometheusUrl) {
        client = new MetricsClient(prometheusUrl, 30000);
    }

    private MetricsClient getClient() {
        if (client == null) {
            client = new MetricsClient(config.get(HubbleOptions.PROMETHEUS_URL),
                                       30000);
        }
        return client;
    }

    public long queryByDelta(String query, long start, long end) {
        return queryByDelta(query, start, end, false);
    }

    public long queryRequestDetailsCount(String query, long start, long end) {
        // Unused request selectors can legitimately have no series at either instant.
        return queryByDelta(query, start, end, true);
    }

    private long queryByDelta(String query, long start, long end, boolean allowEmptyWindow) {
        log.debug("Query Prometheus count between {} and {}", start, end);
        try {
            Optional<BigDecimal> endSample = queryByTimestamp(query, end);
            Optional<BigDecimal> startSample = queryByTimestamp(query, start);
            if (endSample.isEmpty() || startSample.isEmpty()) {
                if (allowEmptyWindow && endSample.isEmpty() && startSample.isEmpty()) {
                    return 0L;
                }
                throw countUnavailable("missing instant vector sample");
            }
            BigDecimal endCount = endSample.get();
            BigDecimal startCount = startSample.get();
            if (endCount.compareTo(startCount) < 0) {
                throw countUnavailable("counter decreased between samples");
            }
            return integerCount(endCount) - integerCount(startCount);
        } catch (IOException | SerializeException e) {
            throw countUnavailable(e.getClass().getSimpleName());
        }
    }

    /**
     * 根据时间戳查询当前的统计数据
     *
     * @param query     promSQL查询语句
     * @param timestamp 时间戳
     * @return 当前时间戳采样对应的请求量，成功但未匹配时间序列时为空
     */
    private Optional<BigDecimal> queryByTimestamp(String query, long timestamp) throws IOException {
        Map<String, Object> map = new HashMap<>();
        map.put("query", query);
        map.put("time", timestamp);
        RestResult result = getClient().get(Q_PATH, map);
        if (result.status() < 200 || result.status() >= 300) {
            throw countUnavailable("HTTP " + result.status());
        }
        return extractCount(result.readObject(JsonNode.class));
    }

    /**
     * 根据指定范围查询数据
     *
     * @param query 查询条件
     * @param from  起始时间戳
     * @param to    结束时间戳
     * @param step  时间步长/s (比如(to-from)=10s, step=2s, 则返回5组数据)
     * @return 返回查询结果
     */
    public List<List<Object>> queryByRange(String query, long from, long to, long step) {
        log.info("queryByDelta: query=[{}] start=[{}], end=[{}], step=[{}]", query, from, to, step);
        Map<String, Object> map = new HashMap<>();
        map.put("query", query);
        map.put("start", from);
        map.put("end", to);
        map.put("step", step);
        RestResult result = getClient().get(Q_RANGE_PATH, map);
        return extractDistribution(
                HubbleUtil.uncheckedCast(result.readObject(Map.class)));

    }

    private List<List<Object>> extractDistribution(Map<String, Object> map) {
        List<List<Object>> values = null;
        try {
            Map<String, Object> map1 =
                    HubbleUtil.uncheckedCast(map.get("data"));
            List<Object> list = HubbleUtil.uncheckedCast(map1.get("result"));
            Map<String, Object> map2 = HubbleUtil.uncheckedCast(list.get(0));
            values = HubbleUtil.uncheckedCast(map2.get("values"));
        } catch (Exception e) {
            log.error("extract distribution from prometheus response error");
        }
        return values;
    }

    /**
     * 统计当前日期往前一天的请求量
     *
     * @param lastDay 例如 20231206 23:59:59
     * @return 前一天的请求量
     */
    public Long queryCountOffSet1Day(String lastDay) {
        long[] timestamps = HubbleUtil.getTimestampsBefore24Hours(lastDay);
        String query = "sum(nginx_vts_filter_requests_total{})";
        return queryByDelta(query, timestamps[0], timestamps[1]);
    }

    private static Optional<BigDecimal> extractCount(JsonNode payload) {
        if (payload == null || !"success".equals(payload.path("status").asText())) {
            throw countUnavailable("unsuccessful query");
        }
        JsonNode data = payload.path("data");
        JsonNode series = data.path("result");
        if (!"vector".equals(data.path("resultType").asText()) || !series.isArray() || series.size() > 1) {
            throw countUnavailable("expected an instant vector with at most one sample");
        }
        if (series.isEmpty()) {
            return Optional.empty();
        }
        JsonNode sample = series.get(0).path("value");
        if (!sample.isArray() || sample.size() != 2 || !sample.get(0).isNumber() ||
            !Double.isFinite(sample.get(0).doubleValue()) || !sample.get(1).isTextual()) {
            throw countUnavailable("invalid instant vector sample");
        }

        BigDecimal count;
        try {
            count = new BigDecimal(sample.get(1).textValue());
        } catch (NumberFormatException e) {
            throw countUnavailable("invalid numeric sample");
        }
        if (count.signum() < 0 || count.compareTo(MAX_COUNT) > 0) {
            throw countUnavailable("sample outside the request count bounds");
        }
        return Optional.of(count);
    }

    private static long integerCount(BigDecimal count) {
        // Preserve the integer contract without expanding a tiny exponent during conversion.
        return count.compareTo(BigDecimal.ONE) < 0 ? 0L : count.longValue();
    }

    private static ExternalException countUnavailable(String reason) {
        log.warn("Prometheus instant request count unavailable ({})", reason);
        return new ExternalException(HttpStatus.SERVICE_UNAVAILABLE.value(), "saas.request-count.unavailable");
    }

    private static class MetricsClient extends AbstractRestClient {

        public MetricsClient(String url, int timeout) {
            super(url, timeout);
        }

        @Override
        protected void checkStatus(Response response, int... ints) {

        }
    }
}
