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
import lombok.SneakyThrows;
import lombok.extern.slf4j.Slf4j;
import okhttp3.Call;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.rest.AbstractRestClient;
import org.apache.hugegraph.rest.RestHeaders;
import org.apache.hugegraph.rest.RestResult;
import org.apache.hugegraph.rest.SerializeException;
import org.apache.hugegraph.util.HubbleUtil;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.http.HttpStatus;
import org.springframework.stereotype.Service;

import java.io.IOException;
import java.math.BigDecimal;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.TimeUnit;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Requests metrics data stored by Prometheus.
 */

@Slf4j
@Service
public class PrometheusService {

    private static final String Q_PATH = "api/v1/query";
    private static final String Q_RANGE_PATH = "api/v1/query_range";
    private static final BigDecimal MAX_COUNT = BigDecimal.valueOf(Long.MAX_VALUE);
    private static final int HTTP_TIMEOUT_MS = 30_000;
    private static final int MAX_SAVED_COUNTER_LENGTH = 8192;
    private static final String REQUEST_COUNTER = "nginx_vts_filter_requests_total";
    private static final String LABEL_MATCHER =
            "[a-zA-Z_][a-zA-Z0-9_]*\\s*(?:=~|!~|!=|=)\\s*\"(?:[^\"\\\\\\r\\n]|\\\\[^\\r\\n])*+\"";
    private static final Pattern SAVED_REQUEST_COUNTER = Pattern.compile(
            "sum\\s*\\(\\s*" + REQUEST_COUNTER + "\\s*(?:\\{\\s*(" + LABEL_MATCHER +
            "(?:\\s*,\\s*" + LABEL_MATCHER + ")*+)?\\s*\\})?\\s*\\)");

    @Autowired
    private HugeConfig config;

    private MetricsClient client;
    private final long windowTimeoutNanos;

    public PrometheusService() {
        this.windowTimeoutNanos = TimeUnit.MILLISECONDS.toNanos(HTTP_TIMEOUT_MS);
    }

    public PrometheusService(String prometheusUrl) {
        this(prometheusUrl, HTTP_TIMEOUT_MS);
    }

    PrometheusService(String prometheusUrl, long windowTimeoutMillis) {
        this.client = new MetricsClient(prometheusUrl);
        this.windowTimeoutNanos = TimeUnit.MILLISECONDS.toNanos(windowTimeoutMillis);
    }

    private synchronized MetricsClient getClient() {
        if (client == null) {
            client = new MetricsClient(config.get(HubbleOptions.PROMETHEUS_URL));
        }
        return client;
    }

    public long queryByDelta(String query, long start, long end) {
        return queryByDelta(query, start, end, false);
    }

    public long queryRequestDetailsCount(String query, long start, long end) {
        if (query != null && query.length() <= MAX_SAVED_COUNTER_LENGTH) {
            Matcher match = SAVED_REQUEST_COUNTER.matcher(query.strip());
            if (match.matches()) {
                String labels = match.group(1);
                String selector = REQUEST_COUNTER + "{" + (labels == null ? "" : labels) + "}";
                return queryRequestCounterWindow(selector, start, end, true);
            }
        }
        // Keep the two-snapshot contract for other saved expressions.
        return queryByDelta(query, start, end, true);
    }

    public long queryRequestCounterWindow(String selector, long start, long end, boolean allowEmptyWindow) {
        MetricsClient client = getClient();
        long deadline = System.nanoTime() + this.windowTimeoutNanos;
        client.counterDeadline.set(deadline);
        try {
            long count = new PrometheusCounterWindow((query, time, type) ->
                         queryCounterSeries(client, query, time, type)).count(selector, start, end, allowEmptyWindow);
            if (System.nanoTime() - deadline >= 0L) {
                throw countUnavailable("counter query deadline exceeded");
            }
            return count;
        } catch (IOException | SerializeException e) {
            throw countUnavailable(start, end, e);
        } finally {
            client.counterDeadline.remove();
        }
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
            throw countUnavailable(start, end, e);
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
        if (query == null) {
            throw countUnavailable("missing count query");
        }
        return extractCount(readQuery(getClient().get(Q_PATH, Map.of("query", query, "time", timestamp))));
    }

    private static JsonNode queryCounterSeries(MetricsClient client, String query, long timestamp,
                                               String type) throws IOException {
        RestResult result;
        // Selected label groups may make the count summaries as long as the raw query.
        if ("matrix".equals(type) || query.length() > 512) {
            String body = "query=" + URLEncoder.encode(query, StandardCharsets.UTF_8) + "&time=" + timestamp;
            RestHeaders headers = new RestHeaders().add(RestHeaders.CONTENT_TYPE, "application/x-www-form-urlencoded");
            result = client.post(Q_PATH, body, headers);
        } else {
            result = client.get(Q_PATH, Map.of("query", query, "time", timestamp));
        }
        JsonNode response = readQuery(result);
        for (String field : List.of("warnings", "infos")) {
            JsonNode diagnostics = response.path(field);
            if (!diagnostics.isMissingNode() && (!diagnostics.isArray() || !diagnostics.isEmpty())) {
                throw countUnavailable("query returned " + field);
            }
        }
        return querySeries(response, type);
    }

    private static JsonNode readQuery(RestResult result) {
        if (result.status() < 200 || result.status() >= 300) {
            throw countUnavailable("HTTP " + result.status());
        }
        JsonNode response = result.readObject(JsonNode.class);
        if (response == null || !"success".equals(response.path("status").asText())) {
            throw countUnavailable("unsuccessful query");
        }
        return response;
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
        return queryRequestCounterWindow(REQUEST_COUNTER + "{}",
                                         timestamps[0], timestamps[1], false);
    }

    private static Optional<BigDecimal> extractCount(JsonNode payload) {
        JsonNode series = querySeries(payload, "vector");
        if (series.size() > 1) {
            throw countUnavailable("expected an instant vector with at most one sample");
        }
        if (series.isEmpty()) {
            return Optional.empty();
        }
        return Optional.of(sampleCount(series.get(0).path("value")));
    }

    private static JsonNode querySeries(JsonNode payload, String type) {
        JsonNode data = payload.path("data");
        JsonNode series = data.path("result");
        if (!type.equals(data.path("resultType").asText()) || !series.isArray()) {
            throw countUnavailable("expected a " + type + " response");
        }
        return series;
    }

    static BigDecimal sampleCount(JsonNode sample) {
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
        return count;
    }

    private static long integerCount(BigDecimal count) {
        // Preserve the integer contract without expanding a tiny exponent during conversion.
        return count.compareTo(BigDecimal.ONE) < 0 ? 0L : count.longValue();
    }

    static ExternalException countUnavailable(String reason) {
        log.warn("Prometheus instant request count unavailable ({})", reason);
        return new ExternalException(HttpStatus.SERVICE_UNAVAILABLE.value(), "saas.request-count.unavailable");
    }

    private static ExternalException countUnavailable(long start, long end, Exception cause) {
        Throwable diagnostic = cause instanceof SerializeException && cause.getCause() != null ?
                               cause.getCause() : cause;
        // Deserialize errors can include the full upstream response in their exception messages.
        log.warn("Prometheus instant request count unavailable for {} to {} ({}): {}",
                 start, end, diagnostic.getClass().getSimpleName(), diagnostic.getStackTrace());
        return new ExternalException(HttpStatus.SERVICE_UNAVAILABLE.value(), "saas.request-count.unavailable", cause);
    }

    private static class MetricsClient extends AbstractRestClient {

        private final ThreadLocal<Long> counterDeadline = new ThreadLocal<>();
        private final OkHttpClient counterClient = new OkHttpClient.Builder()
                .connectTimeout(HTTP_TIMEOUT_MS, TimeUnit.MILLISECONDS)
                .readTimeout(HTTP_TIMEOUT_MS, TimeUnit.MILLISECONDS)
                .build();

        public MetricsClient(String url) {
            super(url, HTTP_TIMEOUT_MS);
        }

        @Override
        @SneakyThrows
        protected Response request(Request.Builder request) {
            Long deadline = this.counterDeadline.get();
            if (deadline == null) {
                return super.request(request);
            }
            // Apply one deadline before each call starts, including the response body read.
            Call call = this.counterClient.newCall(request.build());
            call.timeout().deadlineNanoTime(deadline);
            return call.execute();
        }

        @Override
        public void close() {
            super.close();
            this.counterClient.dispatcher().executorService().shutdown();
            this.counterClient.connectionPool().evictAll();
        }

        @Override
        protected void checkStatus(Response response, int... ints) {

        }
    }
}
