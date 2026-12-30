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

package org.apache.hugegraph.service.schema;

import java.lang.reflect.Array;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Comparator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.StringJoiner;
import java.util.regex.Pattern;

import org.apache.commons.lang3.StringUtils;

import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.structure.SchemaElement;
import org.apache.hugegraph.structure.constant.AggregateType;
import org.apache.hugegraph.structure.constant.Cardinality;
import org.apache.hugegraph.structure.constant.DataType;
import org.apache.hugegraph.structure.constant.Frequency;
import org.apache.hugegraph.structure.constant.HugeType;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.constant.IndexType;
import org.apache.hugegraph.structure.constant.WriteType;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.IndexLabel;
import org.apache.hugegraph.structure.schema.PropertyKey;
import org.apache.hugegraph.structure.schema.SchemaLabel;
import org.apache.hugegraph.structure.schema.VertexLabel;

/**
 * Keeps Hubble Schema export compatible with Servers which return structured
 * Schema JSON for the historical {@code format=groovy} request.
 */
public final class GroovySchemaCompatibility {

    private static final String PREFIX = "graph.schema()";
    private static final String SERVER_TYPES = "org.apache.hugegraph.type.define.";
    private static final String CLIENT_TYPES =
            "org.apache.hugegraph.structure.constant.";
    private static final Pattern OLAP_WRITE_TYPE = Pattern.compile(
            "\\.writeType\\s*\\([^)]*\\bOLAP_(?:COMMON|RANGE|SECONDARY)\\b");

    private GroovySchemaCompatibility() {
    }

    public static String export(SchemaManager schema) {
        String legacy = schema.getGroovySchema();
        if (StringUtils.isNotEmpty(legacy)) {
            return legacy;
        }

        StringBuilder result = new StringBuilder();
        schema.getPropertyKeys().stream().sorted(GroovySchemaCompatibility::byName)
              .forEach(value -> append(result, property(value)));
        schema.getVertexLabels().stream().sorted(GroovySchemaCompatibility::byName)
              .forEach(value -> append(result, vertex(value)));
        // A sub-label with sort keys registers them on its base. Sub-labels
        // without sort keys must be replayed before that happens.
        schema.getEdgeLabels().stream()
              .sorted(Comparator.comparing(EdgeLabel::sub)
                                .thenComparing(label -> label.sub() &&
                                                         !label.sortKeys().isEmpty())
                                .thenComparing(EdgeLabel::name))
              .forEach(value -> append(result, edge(value)));
        schema.getIndexLabels().stream().sorted(GroovySchemaCompatibility::byName)
              .forEach(value -> append(result, index(value)));
        return result.toString();
    }

    private static void append(StringBuilder result, String line) {
        if (result.length() > 0) {
            result.append('\n');
        }
        result.append(line);
    }

    private static String property(PropertyKey value) {
        StringBuilder line = builder("propertyKey", value.name());
        line.append(dataType(value.dataType()));
        if (value.cardinality() == Cardinality.LIST) {
            line.append(".valueList()");
        } else if (value.cardinality() == Cardinality.SET) {
            line.append(".valueSet()");
        }
        if (value.aggregateType() != null &&
            value.aggregateType() != AggregateType.NONE) {
            line.append(".calc")
                .append(capitalize(value.aggregateType().string())).append("()");
        }
        if (value.writeType() != null && value.writeType() != WriteType.OLTP) {
            line.append(".writeType(").append(SERVER_TYPES).append("WriteType.")
                .append(value.writeType().name()).append(')');
        }
        appendUserdata(line, value);
        return finish(line);
    }

    private static String vertex(VertexLabel value) {
        StringBuilder line = builder("vertexLabel", value.name());
        IdStrategy strategy = value.idStrategy();
        if (strategy == IdStrategy.AUTOMATIC) {
            line.append(".useAutomaticId()");
        } else if (strategy == IdStrategy.PRIMARY_KEY) {
            line.append(".usePrimaryKeyId()");
        } else if (strategy == IdStrategy.CUSTOMIZE_STRING) {
            line.append(".useCustomizeStringId()");
        } else if (strategy == IdStrategy.CUSTOMIZE_NUMBER) {
            line.append(".useCustomizeNumberId()");
        } else if (strategy == IdStrategy.CUSTOMIZE_UUID) {
            line.append(".useCustomizeUuidId()");
        }
        appendStrings(line, "properties", value.properties());
        appendStrings(line, "primaryKeys", value.primaryKeys());
        appendStrings(line, "nullableKeys", value.nullableKeys());
        appendTtl(line, value.ttl(), value.ttlStartTime());
        appendLabelIndex(line, value);
        appendUserdata(line, value);
        return finish(line);
    }

    private static String edge(EdgeLabel value) {
        StringBuilder line = builder("edgeLabel", value.name());
        if (value.parent()) {
            line.append(".asBase()");
        } else {
            if (value.sub()) {
                line.append(".withBase(").append(quote(value.parentLabel())).append(")");
            } else if (value.general()) {
                line.append(".asGeneral()");
            }
            value.links().forEach(link -> link.forEach((source, target) ->
                    line.append(".link(").append(quote(source)).append(", ")
                        .append(quote(target)).append(")")));
        }
        appendStrings(line, "properties", value.properties());
        appendStrings(line, "sortKeys", value.sortKeys());
        appendStrings(line, "nullableKeys", value.nullableKeys());
        if (value.frequency() == Frequency.SINGLE) {
            line.append(".singleTime()");
        } else if (value.frequency() == Frequency.MULTIPLE) {
            line.append(".multiTimes()");
        }
        appendTtl(line, value.ttl(), value.ttlStartTime());
        appendLabelIndex(line, value);
        appendUserdata(line, value);
        return finish(line);
    }

    private static String index(IndexLabel value) {
        StringBuilder line = builder("indexLabel", value.name());
        if (value.baseType() == HugeType.VERTEX_LABEL) {
            line.append(".onV(").append(quote(value.baseValue())).append(")");
        } else {
            line.append(".onE(").append(quote(value.baseValue())).append(")");
        }
        appendStrings(line, "by", value.indexFields());
        IndexType type = value.indexType();
        if (type != null) {
            line.append('.').append(type.string()).append("()");
        }
        if (!value.rebuild()) {
            line.append(".rebuild(false)");
        }
        appendUserdata(line, value);
        return finish(line);
    }

    private static StringBuilder builder(String type, String name) {
        return new StringBuilder(PREFIX).append('.').append(type).append('(')
                                        .append(quote(name)).append(')');
    }

    private static String finish(StringBuilder line) {
        return line.append(".ifNotExist().create();").toString();
    }

    private static void appendStrings(StringBuilder line, String method,
                                      Collection<String> values) {
        if (values == null || values.isEmpty()) {
            return;
        }
        StringJoiner args = new StringJoiner(", ");
        values.forEach(value -> args.add(quote(value)));
        line.append('.').append(method).append('(').append(args).append(')');
    }

    private static void appendTtl(StringBuilder line, long ttl,
                                  String ttlStartTime) {
        if (ttl > 0L) {
            line.append(".ttl(").append(ttl).append(')');
        }
        if (StringUtils.isNotEmpty(ttlStartTime)) {
            line.append(".ttlStartTime(").append(quote(ttlStartTime)).append(')');
        }
    }

    private static void appendLabelIndex(StringBuilder line,
                                         SchemaLabel value) {
        boolean enabled;
        try {
            enabled = value.enableLabelIndex();
        } catch (NullPointerException ignored) {
            // The Client unboxes an optional field. Keep the Server's default
            // when the response omits the option, including for base edges.
            return;
        }
        line.append(".enableLabelIndex(").append(enabled).append(')');
    }

    private static void appendUserdata(StringBuilder line,
                                       SchemaElement value) {
        value.userdata().entrySet().stream()
             .sorted(Map.Entry.comparingByKey()).forEach(entry -> {
                 line.append(".userdata(").append(quote(entry.getKey()))
                     .append(", ").append(literal(entry.getValue())).append(')');
             });
    }

    private static String dataType(DataType type) {
        if (type == null) {
            return "";
        }
        switch (type) {
            case TEXT: return ".asText()";
            case INT: return ".asInt()";
            case DATE: return ".asDate()";
            case UUID: return ".asUUID()";
            case BOOLEAN: return ".asBoolean()";
            case BYTE: return ".asByte()";
            case BLOB: return ".asBlob()";
            case DOUBLE: return ".asDouble()";
            case FLOAT: return ".asFloat()";
            case LONG: return ".asLong()";
            default:
                return ".dataType(" + SERVER_TYPES + "DataType." + type.name() + ")";
        }
    }

    private static String literal(Object value) {
        if (value == null) {
            return "null";
        }
        if (value instanceof Number || value instanceof Boolean) {
            return value.toString();
        }
        if (value instanceof Collection<?>) {
            StringJoiner values = new StringJoiner(", ", "[", "]");
            ((Collection<?>) value).forEach(item -> values.add(literal(item)));
            return values.toString();
        }
        if (value instanceof Map<?, ?>) {
            if (((Map<?, ?>) value).isEmpty()) {
                return "[:]";
            }
            StringJoiner values = new StringJoiner(", ", "[", "]");
            ((Map<?, ?>) value).forEach((key, item) ->
                    values.add(quote(String.valueOf(key)) + ": " +
                               literal(item)));
            return values.toString();
        }
        if (value.getClass().isArray()) {
            StringJoiner values = new StringJoiner(", ", "[", "]");
            for (int index = 0; index < Array.getLength(value); index++) {
                values.add(literal(Array.get(value, index)));
            }
            return values.toString();
        }
        if (value instanceof CharSequence || value instanceof Character ||
            value instanceof Enum<?>) {
            return quote(value.toString());
        }
        throw new IllegalArgumentException("Unsupported userdata type: " +
                                           value.getClass().getName());
    }

    public static List<String> splitStatements(String content) {
        List<String> statements = new ArrayList<>();
        StringBuilder current = new StringBuilder();
        char quote = 0;
        boolean escaped = false;
        for (int index = 0; index < content.length(); index++) {
            char value = content.charAt(index);
            if (quote != 0) {
                current.append(value);
                if (escaped) {
                    escaped = false;
                } else if (value == '\\') {
                    escaped = true;
                } else if (value == quote) {
                    quote = 0;
                }
                continue;
            }
            if (value == '\'' || value == '"') {
                quote = value;
                current.append(value);
            } else if (value == ';' || value == '\n' || value == '\r') {
                addStatement(statements, current);
            } else {
                current.append(value);
            }
        }
        if (quote != 0 || escaped) {
            throw new IllegalArgumentException("Unterminated Groovy string");
        }
        addStatement(statements, current);
        return statements;
    }

    private static void addStatement(List<String> statements,
                                     StringBuilder current) {
        if (current.length() > 0) {
            statements.add(current.toString());
            current.setLength(0);
        }
    }

    private static String quote(String value) {
        if (value == null) {
            return "null";
        }
        return "'" + value.replace("\\", "\\\\")
                            .replace("'", "\\'")
                            .replace("\r", "\\r")
                            .replace("\n", "\\n") + "'";
    }

    private static String capitalize(String value) {
        return Character.toUpperCase(value.charAt(0)) + value.substring(1);
    }

    public static Optional<PropertyKey> parseOlapPropertyKey(
            String statement, SchemaManager schema) {
        String trimmed = statement == null ? "" : statement.trim();
        while (trimmed.endsWith(";")) {
            trimmed = trimmed.substring(0, trimmed.length() - 1).trim();
        }
        String start = PREFIX + ".propertyKey(";
        if (!trimmed.startsWith(start)) {
            return Optional.empty();
        }
        boolean declaresOlap = containsOlapWriteType(trimmed);
        PropertyKeySpec spec;
        try {
            spec = new StatementParser(trimmed, start.length()).parse();
        } catch (IllegalArgumentException e) {
            if (declaresOlap) {
                throw e;
            }
            return Optional.empty();
        }
        if (spec.writeType == null || !spec.writeType.olap()) {
            return Optional.empty();
        }
        PropertyKey.Builder builder = schema.propertyKey(spec.name);
        if (spec.dataType != null) {
            builder.dataType(spec.dataType);
        }
        if (spec.cardinality != null) {
            builder.cardinality(spec.cardinality);
        }
        if (spec.aggregateType != null) {
            builder.aggregateType(spec.aggregateType);
        }
        builder.writeType(spec.writeType);
        spec.userdata.forEach(builder::userdata);
        if (spec.ifNotExist) {
            builder.ifNotExist();
        }
        return Optional.of(builder.build());
    }

    private static boolean containsOlapWriteType(String statement) {
        StringBuilder unquoted = new StringBuilder(statement.length());
        char quote = 0;
        boolean escaped = false;
        for (int index = 0; index < statement.length(); index++) {
            char value = statement.charAt(index);
            if (quote != 0) {
                if (escaped) {
                    escaped = false;
                } else if (value == '\\') {
                    escaped = true;
                } else if (value == quote) {
                    quote = 0;
                }
                unquoted.append(' ');
                continue;
            }
            if (value == '\'' || value == '"') {
                quote = value;
                unquoted.append(' ');
            } else {
                unquoted.append(value);
            }
        }
        return OLAP_WRITE_TYPE.matcher(unquoted).find();
    }

    private static final class PropertyKeySpec {

        private final String name;
        private DataType dataType;
        private Cardinality cardinality;
        private AggregateType aggregateType;
        private WriteType writeType;
        private boolean ifNotExist;
        private final Map<String, Object> userdata = new LinkedHashMap<>();

        private PropertyKeySpec(String name) {
            this.name = name;
        }
    }

    private static final class StatementParser {

        private final String input;
        private int pos;

        private StatementParser(String input, int start) {
            this.input = input;
            this.pos = start;
        }

        private PropertyKeySpec parse() {
            skipWhitespace();
            String name = parseString();
            skipWhitespace();
            expect(')');
            PropertyKeySpec spec = new PropertyKeySpec(name);
            boolean created = false;
            while (true) {
                skipWhitespace();
                if (this.pos >= this.input.length()) {
                    break;
                }
                if (created) {
                    throw error("Unexpected content after create()");
                }
                expect('.');
                skipWhitespace();
                String method = parseIdentifier();
                skipWhitespace();
                expect('(');
                skipWhitespace();
                created = applyMethod(spec, method);
                skipWhitespace();
                expect(')');
            }
            if (!created) {
                throw error("OLAP propertyKey statement must end with create()");
            }
            return spec;
        }

        private boolean applyMethod(PropertyKeySpec spec, String method) {
            switch (method) {
                case "asText":
                    spec.dataType = DataType.TEXT;
                    return false;
                case "asInt":
                    spec.dataType = DataType.INT;
                    return false;
                case "asDate":
                    spec.dataType = DataType.DATE;
                    return false;
                case "asUUID":
                    spec.dataType = DataType.UUID;
                    return false;
                case "asBoolean":
                    spec.dataType = DataType.BOOLEAN;
                    return false;
                case "asByte":
                    spec.dataType = DataType.BYTE;
                    return false;
                case "asBlob":
                    spec.dataType = DataType.BLOB;
                    return false;
                case "asDouble":
                    spec.dataType = DataType.DOUBLE;
                    return false;
                case "asFloat":
                    spec.dataType = DataType.FLOAT;
                    return false;
                case "asLong":
                    spec.dataType = DataType.LONG;
                    return false;
                case "dataType":
                    spec.dataType = parseEnum(DataType.class, "DataType");
                    return false;
                case "valueSingle":
                    spec.cardinality = Cardinality.SINGLE;
                    return false;
                case "valueList":
                    spec.cardinality = Cardinality.LIST;
                    return false;
                case "valueSet":
                    spec.cardinality = Cardinality.SET;
                    return false;
                case "cardinality":
                    spec.cardinality = parseEnum(Cardinality.class, "Cardinality");
                    return false;
                case "calcSum":
                    spec.aggregateType = AggregateType.SUM;
                    return false;
                case "calcMax":
                    spec.aggregateType = AggregateType.MAX;
                    return false;
                case "calcMin":
                    spec.aggregateType = AggregateType.MIN;
                    return false;
                case "calcOld":
                    spec.aggregateType = AggregateType.OLD;
                    return false;
                case "aggregateType":
                    spec.aggregateType = parseEnum(AggregateType.class,
                                                   "AggregateType");
                    return false;
                case "writeType":
                    spec.writeType = parseEnum(WriteType.class, "WriteType");
                    return false;
                case "userdata":
                    String key = parseString();
                    skipWhitespace();
                    expect(',');
                    skipWhitespace();
                    Object val = parseLiteral();
                    if (val == null) {
                        throw error("userdata value cannot be null");
                    }
                    spec.userdata.put(key, val);
                    return false;
                case "ifNotExist":
                    spec.ifNotExist = true;
                    return false;
                case "create":
                    return true;
                default:
                    throw error("Unsupported propertyKey method: " + method);
            }
        }

        private <E extends Enum<E>> E parseEnum(Class<E> type, String simple) {
            String token;
            if (peekQuote()) {
                token = parseString();
            } else {
                token = parseQualifiedName();
                String serverPrefix = SERVER_TYPES + simple + ".";
                String clientPrefix = CLIENT_TYPES + simple + ".";
                String shortPrefix = simple + ".";
                if (token.startsWith(serverPrefix)) {
                    token = token.substring(serverPrefix.length());
                } else if (token.startsWith(clientPrefix)) {
                    token = token.substring(clientPrefix.length());
                } else if (token.startsWith(shortPrefix)) {
                    token = token.substring(shortPrefix.length());
                } else {
                    throw error("Unsupported " + simple + " expression: " + token);
                }
            }
            try {
                return Enum.valueOf(type, token);
            } catch (IllegalArgumentException e) {
                throw error("Unknown " + simple + " value: " + token);
            }
        }

        private Object parseLiteral() {
            skipWhitespace();
            if (this.pos >= this.input.length()) {
                throw error("Unexpected end of statement");
            }
            char c = this.input.charAt(this.pos);
            if (c == '\'' || c == '"') {
                return parseString();
            }
            if (c == '[') {
                return parseCollectionOrMap();
            }
            if (c == '-' || Character.isDigit(c)) {
                return parseNumber();
            }
            String word = parseIdentifier();
            if ("true".equals(word)) {
                return Boolean.TRUE;
            }
            if ("false".equals(word)) {
                return Boolean.FALSE;
            }
            if ("null".equals(word)) {
                return null;
            }
            throw error("Unsupported userdata literal: " + word);
        }

        private Object parseCollectionOrMap() {
            expect('[');
            skipWhitespace();
            if (match(']')) {
                return new ArrayList<>();
            }
            if (match(':')) {
                skipWhitespace();
                expect(']');
                return new LinkedHashMap<>();
            }
            Object first = parseLiteral();
            skipWhitespace();
            if (match(':')) {
                Map<String, Object> map = new LinkedHashMap<>();
                skipWhitespace();
                map.put(String.valueOf(first), parseLiteral());
                while (true) {
                    skipWhitespace();
                    if (match(']')) {
                        return map;
                    }
                    expect(',');
                    skipWhitespace();
                    Object key = parseLiteral();
                    skipWhitespace();
                    expect(':');
                    skipWhitespace();
                    map.put(String.valueOf(key), parseLiteral());
                }
            }
            List<Object> list = new ArrayList<>();
            list.add(first);
            while (true) {
                skipWhitespace();
                if (match(']')) {
                    return list;
                }
                expect(',');
                skipWhitespace();
                list.add(parseLiteral());
            }
        }

        private Number parseNumber() {
            int start = this.pos;
            if (this.input.charAt(this.pos) == '-') {
                this.pos++;
            }
            while (this.pos < this.input.length() &&
                   Character.isDigit(this.input.charAt(this.pos))) {
                this.pos++;
            }
            boolean floating = false;
            if (this.pos < this.input.length() &&
                this.input.charAt(this.pos) == '.') {
                floating = true;
                this.pos++;
                while (this.pos < this.input.length() &&
                       Character.isDigit(this.input.charAt(this.pos))) {
                    this.pos++;
                }
            }
            if (this.pos < this.input.length() &&
                (this.input.charAt(this.pos) == 'e' ||
                 this.input.charAt(this.pos) == 'E')) {
                floating = true;
                this.pos++;
                if (this.pos < this.input.length() &&
                    (this.input.charAt(this.pos) == '+' ||
                     this.input.charAt(this.pos) == '-')) {
                    this.pos++;
                }
                while (this.pos < this.input.length() &&
                       Character.isDigit(this.input.charAt(this.pos))) {
                    this.pos++;
                }
            }
            char suffix = 0;
            if (this.pos < this.input.length()) {
                char next = this.input.charAt(this.pos);
                if (next == 'l' || next == 'L' || next == 'f' || next == 'F' ||
                    next == 'd' || next == 'D') {
                    suffix = next;
                    this.pos++;
                }
            }
            String token = this.input.substring(start, this.pos - (suffix == 0 ? 0 : 1));
            if (floating || suffix == 'd' || suffix == 'D') {
                return Double.valueOf(token);
            }
            if (suffix == 'f' || suffix == 'F') {
                return Float.valueOf(token);
            }
            long value = Long.parseLong(token);
            if (suffix == 'l' || suffix == 'L' ||
                value > Integer.MAX_VALUE || value < Integer.MIN_VALUE) {
                return value;
            }
            return (int) value;
        }

        private String parseString() {
            if (!peekQuote()) {
                throw error("Expected quoted string");
            }
            char quote = this.input.charAt(this.pos++);
            StringBuilder value = new StringBuilder();
            while (this.pos < this.input.length()) {
                char c = this.input.charAt(this.pos++);
                if (c == '\\') {
                    if (this.pos >= this.input.length()) {
                        throw error("Unterminated escape sequence");
                    }
                    char next = this.input.charAt(this.pos++);
                    switch (next) {
                        case 'n':
                            value.append('\n');
                            break;
                        case 'r':
                            value.append('\r');
                            break;
                        case 't':
                            value.append('\t');
                            break;
                        case '\\':
                            value.append('\\');
                            break;
                        case '\'':
                            value.append('\'');
                            break;
                        case '"':
                            value.append('"');
                            break;
                        default:
                            throw error("Unsupported escape sequence: \\" + next);
                    }
                } else if (c == quote) {
                    return value.toString();
                } else {
                    value.append(c);
                }
            }
            throw error("Unterminated string literal");
        }

        private String parseIdentifier() {
            int start = this.pos;
            while (this.pos < this.input.length()) {
                char c = this.input.charAt(this.pos);
                if (Character.isJavaIdentifierPart(c)) {
                    this.pos++;
                } else {
                    break;
                }
            }
            if (this.pos == start) {
                throw error("Expected identifier");
            }
            return this.input.substring(start, this.pos);
        }

        private String parseQualifiedName() {
            int start = this.pos;
            while (this.pos < this.input.length()) {
                char c = this.input.charAt(this.pos);
                if (Character.isJavaIdentifierPart(c) || c == '.') {
                    this.pos++;
                } else {
                    break;
                }
            }
            if (this.pos == start) {
                throw error("Expected qualified name");
            }
            return this.input.substring(start, this.pos);
        }

        private void skipWhitespace() {
            while (this.pos < this.input.length() &&
                   Character.isWhitespace(this.input.charAt(this.pos))) {
                this.pos++;
            }
        }

        private boolean peekQuote() {
            return this.pos < this.input.length() &&
                   (this.input.charAt(this.pos) == '\'' ||
                    this.input.charAt(this.pos) == '"');
        }

        private boolean match(char expected) {
            if (this.pos < this.input.length() &&
                this.input.charAt(this.pos) == expected) {
                this.pos++;
                return true;
            }
            return false;
        }

        private void expect(char expected) {
            if (!match(expected)) {
                throw error("Expected '" + expected + "'");
            }
        }

        private IllegalArgumentException error(String message) {
            return new IllegalArgumentException(
                    message + " at position " + this.pos);
        }
    }

    private static int byName(SchemaElement left, SchemaElement right) {
        return left.name().compareTo(right.name());
    }
}
