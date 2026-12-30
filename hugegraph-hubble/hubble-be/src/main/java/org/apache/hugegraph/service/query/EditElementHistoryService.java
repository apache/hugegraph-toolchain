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

package org.apache.hugegraph.service.query;

import static java.time.temporal.ChronoField.HOUR_OF_DAY;
import static java.time.temporal.ChronoField.MINUTE_OF_HOUR;
import static java.time.temporal.ChronoField.NANO_OF_SECOND;

import java.sql.SQLException;
import java.time.DateTimeException;
import java.time.LocalDateTime;
import java.time.ZonedDateTime;
import java.time.format.DateTimeFormatter;
import java.time.format.DateTimeFormatterBuilder;
import java.time.format.ResolverStyle;
import java.time.temporal.TemporalAccessor;
import java.util.Date;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.function.Function;
import java.util.function.IntSupplier;
import java.util.regex.Pattern;
import java.util.stream.Collectors;

import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.stereotype.Service;

import org.apache.hugegraph.entity.query.ElementEditHistory;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.mapper.query.EditElementHistoryMapper;
import org.apache.hugegraph.util.HubbleUtil;
import com.baomidou.mybatisplus.core.conditions.query.QueryWrapper;
import com.baomidou.mybatisplus.core.metadata.IPage;
import com.baomidou.mybatisplus.core.toolkit.Wrappers;
import com.baomidou.mybatisplus.extension.plugins.pagination.Page;
import org.apache.commons.lang3.StringUtils;
import org.apache.commons.lang3.exception.ExceptionUtils;

import lombok.extern.slf4j.Slf4j;

@Slf4j
@Service
public class EditElementHistoryService {

    private static final Pattern COMPACT_DATE =
            Pattern.compile("^([0-9]{4})([0-9]{2})([0-9]{2})(?=[ Tt]|$)");
    private static final Pattern DATE_TIME_SPACE =
            Pattern.compile("^([+-]?[0-9]+-[0-9]+-[0-9]+) ");
    private static final Pattern COMPACT_CLOCK =
            Pattern.compile("(?<=[Tt])([0-9]{2})([0-9]{2})([0-9]{2})?(?=[ .+Zz-]|$)");
    private static final DateTimeFormatter HISTORY_TIME_FORMAT = new DateTimeFormatterBuilder()
            .parseCaseInsensitive()
            .appendPattern("u-M-d")
            .optionalStart().appendPattern("'T'H:m")
            .optionalStart().appendPattern(":s")
            .optionalStart().appendFraction(NANO_OF_SECOND, 1, 9, true).optionalEnd()
            .optionalEnd()
            .optionalStart().appendOffset("+HH:mm:ss", "Z")
            .optionalStart().appendLiteral('[').appendZoneRegionId().appendLiteral(']').optionalEnd()
            .optionalEnd()
            .optionalStart().appendLiteral(' ').appendZoneOrOffsetId().optionalEnd()
            .optionalEnd()
            .parseDefaulting(HOUR_OF_DAY, 0)
            .parseDefaulting(MINUTE_OF_HOUR, 0)
            .toFormatter(Locale.ROOT).withResolverStyle(ResolverStyle.STRICT);

    @Autowired
    private EditElementHistoryMapper mapper;

    public List<ElementEditHistory> queryByLimit(String graphspace,
                                                 String graph, int limit) {
        return mapper.queryByLimit(graphspace, graph, limit);
    }

    public int add(ElementEditHistory history) {
        return mapper.insert(history);
    }

    public int add(List<ElementEditHistory> histories) {
        if (histories == null || histories.isEmpty()) {
            return 0;
        }
        return this.recordAppliedEdits(histories.size(), () -> this.mapper.insertBatch(histories));
    }

    public int add(String graphspace, String graph,
                   String elementId, String label, int propertyNum,
                   String optionType, Date optionTime,
                   String optionPerson, String content) {
        ElementEditHistory eleEditHis = ElementEditHistory.builder()
                                  .graphspace(graphspace)
                                  .graph(graph)
                                  .elementId(elementId)
                                  .label(label)
                                  .propertyNum(propertyNum)
                                  .optionType(optionType)
                                  .optionTime(optionTime)
                                  .optionPerson(optionPerson)
                                  .content(content)
                                  .build();
        return this.recordAppliedEdits(1, () -> this.mapper.insert(eleEditHis));
    }

    private int recordAppliedEdits(int requestedRows, IntSupplier write) {
        // Graph edits are already applied. A history-store failure must not change their outcome.
        try {
            int writtenRows = write.getAsInt();
            if (writtenRows != requestedRows) {
                log.warn("Incomplete edit history for applied graph edits: requestedRows={}, writtenRows={}",
                         requestedRows, writtenRows);
            }
            return writtenRows;
        } catch (Exception e) {
            // Mapper exceptions can contain the rejected SQL parameters.
            Throwable root = e;
            SQLException sql = null;
            for (Throwable cause : ExceptionUtils.getThrowables(e)) {
                root = cause;
                if (cause instanceof SQLException databaseError) {
                    sql = databaseError;
                }
            }
            String sqlState = sql == null ? null : sql.getSQLState();
            if (sqlState != null && !sqlState.matches("[A-Z0-9]{5}")) {
                sqlState = null;
            }
            Integer errorCode = sql == null || sql.getErrorCode() == 0 ? null : sql.getErrorCode();
            log.error("Failed to persist edit history for applied graph edits: " +
                      "requestedRows={}, rootError={}, sqlState={}, errorCode={}",
                      requestedRows, root.getClass().getSimpleName(), sqlState, errorCode);
            return 0;
        }
    }

    public IPage<ElementEditHistory> list(String graphSpace,
                                          String graph,
                                          int current,
                                          int pageSize) {
        QueryWrapper<ElementEditHistory> query = Wrappers.query();
        query.eq("graphspace", graphSpace)
             .eq("graph", graph)
             .orderByDesc("option_time");
        Page<ElementEditHistory> page = new Page<>(current, pageSize);
        return this.mapper.selectPage(page, query);
    }

    public IPage<ElementEditHistory> queryByConditions(String graphSpace,
                                                       String graph,
                                                       List<String> optionPersons,
                                                       List<String> optionTypes,
                                                       String elementId,
                                                       String optionTimeFrom,
                                                       String optionTimeTo,
                                                       int current,
                                                       int pageSize) {
        QueryWrapper<ElementEditHistory> query = Wrappers.query();
        query.eq("graphspace", graphSpace)
             .eq("graph", graph)
             .orderByDesc("option_time");

        if (!elementId.isEmpty()) {
            query.eq("element_id", elementId);
        }

        if (!optionPersons.isEmpty()) {
            query.in("option_person", optionPersons);
        }

        if (!optionTypes.isEmpty()) {
            query.in("option_type", optionTypes);
        }

        LocalDateTime from = parseTimeBound(optionTimeFrom, "option_time_from");
        LocalDateTime to = parseTimeBound(optionTimeTo, "option_time_to");
        query.ge(from != null, "option_time", from)
             .le(to != null, "option_time", to);

        Page<ElementEditHistory> page = new Page<>(current, pageSize);
        return this.mapper.selectPage(page, query);
    }

    private static LocalDateTime parseTimeBound(String input, String parameter) {
        String value = StringUtils.stripToNull(input);
        if (value == null) {
            return null;
        }

        try {
            // Normalize the legacy compact forms before strict calendar validation.
            String date = COMPACT_DATE.matcher(value).replaceFirst("$1-$2-$3");
            String dateTimeValue = DATE_TIME_SPACE.matcher(date).replaceFirst("$1T");
            dateTimeValue = COMPACT_CLOCK.matcher(dateTimeValue).replaceFirst(match ->
                    match.group(1) + ":" + match.group(2) +
                    (match.group(3) == null ? "" : ":" + match.group(3)));

            // Edit history stores wall-clock timestamps in Hubble's time zone.
            TemporalAccessor dateTime = HISTORY_TIME_FORMAT.parseBest(
                    dateTimeValue, ZonedDateTime::from, LocalDateTime::from);
            if (dateTime instanceof ZonedDateTime zoned) {
                return zoned.withZoneSameInstant(HubbleUtil.TIME_ZONE).toLocalDateTime();
            }
            return LocalDateTime.from(dateTime);
        } catch (DateTimeException e) {
            throw new ExternalException("edit-history.time-bound.invalid", parameter);
        }
    }

    public List<ElementEditHistory> queryByElementId(String graphSpace,
                                                     String graph,
                                                     String elementId) {
        return mapper.queryByElementId(graphSpace, graph, elementId);
    }

    public Map<String, ElementEditHistory> queryByElementIds(String graphSpace,
                                                             String graph,
                                                             List<String> elementIds) {
        if (elementIds.isEmpty()) {
            return Map.of();
        }
        return this.mapper.queryByElementIds(graphSpace, graph, elementIds)
                   .stream()
                   .collect(Collectors.toMap(ElementEditHistory::getElementId,
                                             Function.identity()));
    }

    public IPage<ElementEditHistory> queryByElementId(String graphSpace,
                                                      String graph,
                                                      String elementId,
                                                      int current,
                                                      int pageSize) {
        QueryWrapper<ElementEditHistory> query = Wrappers.query();
        query.eq("graphspace", graphSpace)
             .eq("graph", graph)
             .eq("element_id", elementId)
             .orderByDesc("option_time");
        Page<ElementEditHistory> page = new Page<>(current, pageSize);
        return this.mapper.selectPage(page, query);
    }
}
