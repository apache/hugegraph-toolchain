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

import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.schema.EdgeLabelEntity;
import org.apache.hugegraph.entity.schema.Property;
import org.apache.hugegraph.entity.schema.PropertyKeyEntity;
import org.apache.hugegraph.entity.schema.SchemaLabelEntity;
import org.apache.hugegraph.entity.schema.VertexLabelEntity;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.springframework.stereotype.Service;

import com.fasterxml.jackson.annotation.JsonProperty;
import lombok.AllArgsConstructor;
import lombok.Data;

@Service
public class SchemaService extends SchemaResourceSupport {

    private final PropertyKeyService pkService;
    private final VertexLabelService vlService;
    private final EdgeLabelService elService;

    public SchemaService(PropertyKeyService pkService, VertexLabelService vlService,
                         EdgeLabelService elService) {
        this.pkService = pkService;
        this.vlService = vlService;
        this.elService = elService;
    }

    public SchemaView getSchemaView(HugeClient client) {
        List<PropertyKeyEntity> propertyKeys = this.pkService.list(client);
        List<VertexLabelEntity> vertexLabels = this.vlService.list(client);
        List<EdgeLabelEntity> edgeLabels = this.elService.list(client);

        List<Map<String, Object>> vertices = new ArrayList<>(vertexLabels.size());
        for (VertexLabelEntity entity : vertexLabels) {
            Map<String, Object> vertex = new LinkedHashMap<>();
            vertex.put("id", entity.getName());
            vertex.put("label", entity.getName());
            if (entity.getIdStrategy() == IdStrategy.PRIMARY_KEY) {
                vertex.put("primary_keys", entity.getPrimaryKeys());
            } else {
                vertex.put("primary_keys", new ArrayList<>());
            }
            Map<String, String> properties = new LinkedHashMap<>();
            this.fillProperties(properties, entity, propertyKeys);
            vertex.put("properties", properties);
            vertex.put("~style", entity.getStyle());
            vertices.add(vertex);
        }

        List<Map<String, Object>> edges = new ArrayList<>(edgeLabels.size());
        for (EdgeLabelEntity entity : edgeLabels) {
            Map<String, Object> edge = new LinkedHashMap<>();
            String edgeId = String.format(
                    "%s-%s->%s", entity.getSourceLabel(),
                    entity.getName(), entity.getTargetLabel());
            edge.put("id", edgeId);
            edge.put("label", entity.getName());
            edge.put("source", entity.getSourceLabel());
            edge.put("target", entity.getTargetLabel());
            if (entity.isLinkMultiTimes()) {
                edge.put("sort_keys", entity.getSortKeys());
            } else {
                edge.put("sort_keys", new ArrayList<>());
            }
            Map<String, String> properties = new LinkedHashMap<>();
            this.fillProperties(properties, entity, propertyKeys);
            edge.put("properties", properties);
            edge.put("~style", entity.getStyle());
            edges.add(edge);
        }
        return new SchemaView(vertices, edges);
    }

    @Data
    @AllArgsConstructor
    public static class SchemaView {

        @JsonProperty("vertices")
        private List<Map<String, Object>> vertices;

        @JsonProperty("edges")
        private List<Map<String, Object>> edges;
    }

    private void fillProperties(Map<String, String> properties,
                                SchemaLabelEntity entity,
                                List<PropertyKeyEntity> propertyKeys) {
        for (Property property : entity.getProperties()) {
            String name = property.getName();
            PropertyKeyEntity pkEntity = findPropertyKey(propertyKeys, name);
            properties.put(name, pkEntity.getDataType().string());
        }
    }

    private PropertyKeyEntity findPropertyKey(List<PropertyKeyEntity> entities,
                                              String name) {
        for (PropertyKeyEntity entity : entities) {
            if (entity.getName().equals(name)) {
                return entity;
            }
        }
        throw new InternalException("schema.propertykey.not-exist", name);
    }
}
