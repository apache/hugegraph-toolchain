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

import static org.apache.hugegraph.service.saas.PrometheusService.countUnavailable;
import static org.apache.hugegraph.service.saas.PrometheusService.sampleCount;

import java.io.IOException;
import java.math.BigDecimal;
import java.util.HashMap;
import java.util.Map;
import java.util.Set;
import java.util.StringJoiner;
import java.util.TreeMap;
import java.util.TreeSet;
import java.util.regex.Pattern;

import com.fasterxml.jackson.databind.JsonNode;
import org.apache.hugegraph.util.JsonUtil;

final class PrometheusCounterWindow {

    // Bound the bulk response. Smaller reset groups use one raw query per affected series.
    private static final int BULK_THRESHOLD = 8;
    private static final int MAX_BULK_SAMPLES = 400_000;
    private static final int MAX_FALLBACK_QUERIES = 64;
    private static final int MAX_REGEX_LENGTH = 8192;
    private static final Pattern LABEL_NAME = Pattern.compile("[a-zA-Z_][a-zA-Z0-9_]*");

    private final SeriesQuery query;
    private final int maxSamplesPerBatch;
    private int fallbackQueries;

    PrometheusCounterWindow(SeriesQuery query) {
        this(query, MAX_BULK_SAMPLES);
    }

    PrometheusCounterWindow(SeriesQuery query, int maxSamplesPerBatch) {
        this.query = query;
        this.maxSamplesPerBatch = maxSamplesPerBatch;
    }

    long count(String selector, long start, long end, boolean allowEmpty) throws IOException {
        long duration = end - start;
        if (end <= start || duration <= 0) {
            throw countUnavailable("invalid counter window");
        }

        String range = "[" + duration + "s]";
        String window = selector + range;
        Map<Map<String, String>, Long> before = vector(selector, start);
        Map<Map<String, String>, Long> after = vector(selector, end);
        Map<Map<String, String>, Long> counts = vector("count_over_time(" + window + ")", end);
        if (!after.keySet().equals(counts.keySet()) || !after.keySet().containsAll(before.keySet())) {
            throw countUnavailable("missing ending or window samples");
        }
        if (counts.isEmpty()) {
            if (allowEmpty) {
                return 0L;
            }
            throw countUnavailable("empty counter window");
        }

        Map<Map<String, String>, Long> resets = vector("resets(" + window + ")", end);
        Map<Map<String, String>, Long> minima = vector("min_over_time(" + window + ")", end);
        if (!counts.keySet().equals(resets.keySet()) || !counts.keySet().equals(minima.keySet())) {
            throw countUnavailable("incomplete counter summaries");
        }

        Map<Map<String, String>, RawCounter> needsRaw = new HashMap<>();
        long total = 0L;
        for (Map.Entry<Map<String, String>, Long> series : after.entrySet()) {
            Map<String, String> labels = series.getKey();
            Long baseline = before.get(labels);
            long minimum = minima.get(labels);
            long samples = counts.get(labels);
            long seriesResets = resets.get(labels);
            if (samples == 0 || seriesResets >= samples || minimum > series.getValue()) {
                throw countUnavailable("invalid counter summaries");
            }
            if (baseline == null && (samples < 2 || minimum > 0)) {
                throw countUnavailable("no observable starting baseline");
            }

            long initial = baseline == null ? 0L : baseline;
            if (seriesResets == 0 && minimum >= initial) {
                total = add(total, series.getValue() - initial);
            } else {
                needsRaw.put(labels, new RawCounter(baseline, start));
            }
        }
        if (needsRaw.isEmpty()) {
            return total;
        }

        Set<String> labelNames = new TreeSet<>();
        counts.keySet().forEach(labels -> labelNames.addAll(labels.keySet()));
        if (needsRaw.size() > BULK_THRESHOLD) {
            readCandidateGroups(selector, start, end, counts, needsRaw, labelNames, 0);
        } else {
            readExactCandidates(selector, start, end, counts, needsRaw, labelNames);
        }
        for (Map.Entry<Map<String, String>, RawCounter> series : needsRaw.entrySet()) {
            Map<String, String> labels = series.getKey();
            RawCounter counter = series.getValue();
            if (counter.seen != counts.get(labels) || !after.get(labels).equals(counter.previous)) {
                throw countUnavailable("raw ending or sample count changed");
            }
            total = add(total, counter.total);
        }
        return total;
    }

    private void readCandidateGroups(String selector, long start, long end, Map<Map<String, String>, Long> counts,
                                     Map<Map<String, String>, RawCounter> candidates, Set<String> labelNames,
                                     int waitingCandidates) throws IOException {
        String restricted = selector;
        Map<Map<String, String>, Long> matching = counts;
        String splitLabel = null;
        Set<String> splitValues = Set.of();
        for (String label : labelNames) {
            if (matching.size() == candidates.size()) {
                break;
            }
            Set<String> values = new TreeSet<>();
            candidates.keySet().forEach(labels -> values.add(labels.getOrDefault(label, "")));
            if (values.size() > 1 && (splitLabel == null || values.size() < splitValues.size())) {
                splitLabel = label;
                splitValues = values;
            }
            Map<Map<String, String>, Long> selected = new HashMap<>();
            matching.forEach((labels, count) -> {
                if (values.contains(labels.getOrDefault(label, ""))) {
                    selected.put(labels, count);
                }
            });
            if (selected.size() < matching.size()) {
                String matcher = groupMatcher(label, values);
                if (matcher != null) {
                    restricted = withMatcher(restricted, matcher);
                    matching = selected;
                }
            }
        }

        // Overlapping label combinations may need one exact query per series, including later groups.
        boolean useBoundedBulk = candidates.size() + waitingCandidates > MAX_FALLBACK_QUERIES - this.fallbackQueries &&
                                 fitsBulk(matching);
        if (matching.size() == candidates.size() || useBoundedBulk) {
            readRaw(restricted, start, end, matching, matching.keySet(), candidates);
        } else if (splitLabel == null || candidates.size() <= BULK_THRESHOLD) {
            readExactCandidates(restricted, start, end, matching, candidates, labelNames);
        } else {
            Map<String, Map<Map<String, String>, Long>> groupedCounts = groupByLabel(matching, splitLabel);
            int pending = waitingCandidates + candidates.size();
            for (Map.Entry<String, Map<Map<String, String>, RawCounter>> group :
                 groupByLabel(candidates, splitLabel).entrySet()) {
                String value = group.getKey();
                String matcher = labelName(splitLabel) + "=" + JsonUtil.toJson(value);
                pending -= group.getValue().size();
                readCandidateGroups(withMatcher(restricted, matcher), start, end, groupedCounts.get(value),
                                    group.getValue(), labelNames, pending);
            }
        }
    }

    private void readExactCandidates(String selector, long start, long end, Map<Map<String, String>, Long> counts,
                                     Map<Map<String, String>, RawCounter> candidates, Set<String> labelNames)
                                     throws IOException {
        for (Map.Entry<Map<String, String>, RawCounter> series : candidates.entrySet()) {
            Map<String, String> labels = series.getKey();
            readRaw(exact(selector, labels, labelNames), start, end, Map.of(labels, counts.get(labels)),
                    Set.of(labels), Map.of(labels, series.getValue()));
        }
    }

    private static <T> Map<String, Map<Map<String, String>, T>> groupByLabel(Map<Map<String, String>, T> series,
                                                                           String label) {
        Map<String, Map<Map<String, String>, T>> groups = new TreeMap<>();
        series.forEach((labels, value) -> groups.computeIfAbsent(labels.getOrDefault(label, ""), key -> new HashMap<>())
                                             .put(labels, value));
        return groups;
    }

    private void readRaw(String selector, long start, long end, Map<Map<String, String>, Long> counts,
                         Set<Map<String, String>> known, Map<Map<String, String>, RawCounter> counters)
                         throws IOException {
        if (!known.containsAll(counts.keySet())) {
            throw countUnavailable("unexpected raw counter series");
        }
        if (counters.keySet().stream().noneMatch(counts::containsKey)) {
            return;
        }
        if (!fitsBulk(counts)) {
            long middle = start + (end - start) / 2;
            if (middle == start) {
                throw countUnavailable("raw sample budget exceeded within one second");
            }
            readRaw(selector, start, middle, countRawSlice(selector, start, middle), known, counters);
            readRaw(selector, middle, end, countRawSlice(selector, middle, end), known, counters);
            return;
        }
        reserveFallbackQuery();
        Map<Map<String, String>, JsonNode> matrix = matrix(selector + "[" + (end - start) + "s]", end);
        if (!matrix.keySet().equals(counts.keySet())) {
            throw countUnavailable("incomplete raw counter response");
        }
        for (Map.Entry<Map<String, String>, RawCounter> series : counters.entrySet()) {
            JsonNode samples = matrix.get(series.getKey());
            if (samples != null) {
                if (!samples.isArray() || samples.size() != counts.get(series.getKey())) {
                    throw countUnavailable("raw sample count changed");
                }
                series.getValue().consume(samples, start, end);
            }
        }
    }

    private Map<Map<String, String>, Long> countRawSlice(String selector, long start, long end) throws IOException {
        reserveFallbackQuery();
        return vector("count_over_time(" + selector + "[" + (end - start) + "s])", end);
    }

    private void reserveFallbackQuery() {
        if (++this.fallbackQueries > MAX_FALLBACK_QUERIES) {
            throw countUnavailable("too many queries for raw counter windows");
        }
    }

    private Map<Map<String, String>, Long> vector(String expression, long time) throws IOException {
        Map<Map<String, String>, Long> vector = new HashMap<>();
        for (JsonNode row : this.query.execute(expression, time, "vector")) {
            if (vector.put(labels(row), wholeCount(row.path("value"))) != null) {
                throw countUnavailable("duplicate counter series");
            }
        }
        return vector;
    }

    private Map<Map<String, String>, JsonNode> matrix(String expression, long time) throws IOException {
        Map<Map<String, String>, JsonNode> matrix = new HashMap<>();
        for (JsonNode row : this.query.execute(expression, time, "matrix")) {
            if (row.has("histograms") || matrix.put(labels(row), row.path("values")) != null) {
                throw countUnavailable("invalid raw counter series");
            }
        }
        return matrix;
    }

    private static Map<String, String> labels(JsonNode row) {
        JsonNode metric = row.path("metric");
        if (!metric.isObject()) {
            throw countUnavailable("invalid series labels");
        }
        Map<String, String> labels = new HashMap<>();
        metric.fields().forEachRemaining(entry -> {
            if (!entry.getValue().isTextual()) {
                throw countUnavailable("invalid label value");
            }
            if (!"__name__".equals(entry.getKey())) {
                labels.put(entry.getKey(), entry.getValue().textValue());
            }
        });
        return labels;
    }

    private static String exact(String selector, Map<String, String> labels, Set<String> labelNames) {
        StringJoiner matchers = new StringJoiner(",");
        for (String label : labelNames) {
            // An empty matcher excludes series with an additional nonempty label.
            matchers.add(labelName(label) + "=" + JsonUtil.toJson(labels.getOrDefault(label, "")));
        }
        return labelNames.isEmpty() ? selector : withMatcher(selector, matchers.toString());
    }

    private static String withMatcher(String selector, String matcher) {
        String prefix = selector.substring(0, selector.length() - 1);
        return prefix + (prefix.endsWith("{") ? "" : ",") + matcher + "}";
    }

    private static String labelName(String label) {
        return LABEL_NAME.matcher(label).matches() ? label : JsonUtil.toJson(label);
    }

    private static String groupMatcher(String label, Set<String> values) {
        if (values.size() == 1) {
            return labelName(label) + "=" + JsonUtil.toJson(values.iterator().next());
        }
        StringBuilder regex = new StringBuilder();
        boolean first = true;
        for (String value : values) {
            if (!first) {
                regex.append('|');
            }
            first = false;
            for (int i = 0; i < value.length(); i++) {
                char character = value.charAt(i);
                if ("\\.^$|?*+()[]{}".indexOf(character) >= 0) {
                    regex.append('\\');
                }
                regex.append(character);
                if (regex.length() > MAX_REGEX_LENGTH) {
                    return null;
                }
            }
        }
        return labelName(label) + "=~" + JsonUtil.toJson(regex.toString());
    }

    private boolean fitsBulk(Map<Map<String, String>, Long> counts) {
        long remaining = this.maxSamplesPerBatch;
        for (long count : counts.values()) {
            if (count > remaining) {
                return false;
            }
            remaining -= count;
        }
        return true;
    }

    private static long wholeCount(JsonNode sample) {
        try {
            return sampleCount(sample).longValueExact();
        } catch (ArithmeticException e) {
            throw countUnavailable("fractional counter sample");
        }
    }

    private static long add(long total, long count) {
        try {
            return Math.addExact(total, count);
        } catch (ArithmeticException e) {
            throw countUnavailable("request count overflow");
        }
    }

    private static final class RawCounter {

        private Long previous;
        private BigDecimal lastTime;
        private long seen;
        private long total;

        private RawCounter(Long baseline, long start) {
            this.previous = baseline;
            this.lastTime = BigDecimal.valueOf(start);
        }

        private void consume(JsonNode samples, long start, long end) {
            BigDecimal from = this.lastTime.max(BigDecimal.valueOf(start));
            BigDecimal to = BigDecimal.valueOf(end);
            for (JsonNode sample : samples) {
                long current = wholeCount(sample);
                BigDecimal time = sample.get(0).decimalValue();
                if (time.compareTo(from) <= 0 || time.compareTo(to) > 0) {
                    throw countUnavailable("raw sample outside the ordered window");
                }
                if (this.previous == null && current != 0) {
                    throw countUnavailable("no observable starting baseline");
                }
                long baseline = this.previous == null ? 0L : this.previous;
                this.total = add(this.total, current >= baseline ? current - baseline : current);
                this.previous = current;
                this.seen++;
                from = time;
            }
            this.lastTime = from;
        }
    }

    @FunctionalInterface
    interface SeriesQuery {
        JsonNode execute(String expression, long time, String type) throws IOException;
    }
}
