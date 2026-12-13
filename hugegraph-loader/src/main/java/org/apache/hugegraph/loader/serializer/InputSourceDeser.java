/*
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

package org.apache.hugegraph.loader.serializer;

import java.io.IOException;
import java.util.Arrays;
import java.util.Locale;

import org.apache.hugegraph.loader.source.InputSource;
import org.apache.hugegraph.loader.source.SourceType;
import org.apache.hugegraph.loader.source.file.FileSource;
import org.apache.hugegraph.loader.source.graph.GraphSource;
import org.apache.hugegraph.loader.source.hdfs.HDFSSource;
import org.apache.hugegraph.loader.source.jdbc.JDBCSource;
import org.apache.hugegraph.loader.source.jdbc.JDBCVendor;
import org.apache.hugegraph.loader.source.kafka.KafkaSource;
import org.apache.hugegraph.loader.util.JsonUtil;

import com.fasterxml.jackson.core.JsonParser;
import com.fasterxml.jackson.databind.DeserializationContext;
import com.fasterxml.jackson.databind.JsonDeserializer;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.JsonNodeType;
import com.fasterxml.jackson.databind.node.ObjectNode;
import com.fasterxml.jackson.databind.node.TextNode;

public class InputSourceDeser extends JsonDeserializer<InputSource> {

    private static final String FIELD_TYPE = "type";
    private static final String FIELD_VENDOR = "vendor";

    @Override
    public InputSource deserialize(JsonParser parser,
                                   DeserializationContext context) throws IOException {
        JsonNode node = parser.getCodec().readTree(parser);
        return readInputSource(node);
    }

    private static InputSource readInputSource(JsonNode node) {
        JsonNode typeNode = getNode(node, FIELD_TYPE, JsonNodeType.STRING);
        SourceType sourceType = enumValue(typeNode, FIELD_TYPE, SourceType.class);
        assert node instanceof ObjectNode;
        ObjectNode objectNode = (ObjectNode) node;
        // The node 'type' doesn't participate in deserialization
        objectNode.remove(FIELD_TYPE);
        switch (sourceType) {
            case FILE:
                return convert(node, sourceType, FileSource.class);
            case HDFS:
                return convert(node, sourceType, HDFSSource.class);
            case JDBC:
                JsonNode vendorNode = getNode(node, FIELD_VENDOR,
                                              JsonNodeType.STRING);
                JDBCVendor vendor = enumValue(vendorNode, FIELD_VENDOR, JDBCVendor.class);
                objectNode.replace(FIELD_VENDOR, TextNode.valueOf(vendor.name()));
                return convert(node, sourceType, JDBCSource.class);
            case KAFKA:
                return convert(node, sourceType, KafkaSource.class);
            case GRAPH:
                return convert(node, sourceType, GraphSource.class);
            default:
                throw new AssertionError(String.format("Unsupported input source '%s'", sourceType));
        }
    }

    private static <T> T convert(JsonNode node, SourceType type, Class<T> clazz) {
        try {
            return JsonUtil.convert(node, clazz);
        } catch (IllegalArgumentException e) {
            throw new DeserializeException("Invalid options for %s input%s", type, JsonUtil.mappingFieldPath(e.getCause()));
        }
    }

    private static <T extends Enum<T>> T enumValue(JsonNode node, String name, Class<T> clazz) {
        try {
            return Enum.valueOf(clazz, node.asText().toUpperCase(Locale.ROOT));
        } catch (IllegalArgumentException e) {
            throw new DeserializeException("Invalid input '%s', expected one of %s",
                                           name, Arrays.toString(clazz.getEnumConstants()));
        }
    }

    private static JsonNode getNode(JsonNode node, String name,
                                    JsonNodeType nodeType) {
        JsonNode subNode = node.get(name);
        if (subNode == null || subNode.getNodeType() != nodeType) {
            throw DeserializeException.expectTypes(name, nodeType);
        }
        return subNode;
    }
}
