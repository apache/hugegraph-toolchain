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

package org.apache.hugegraph.loader.builder;

import java.util.ArrayList;
import java.util.Collection;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.function.IntConsumer;
import java.util.function.Predicate;

import org.apache.hugegraph.util.E;

import org.apache.hugegraph.loader.constant.LoaderStruct;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.filter.util.ShortIdConfig;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.VertexMapping;
import org.apache.hugegraph.loader.util.DataTypeUtil;
import org.apache.hugegraph.structure.constant.DataType;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.schema.SchemaLabel;
import org.apache.hugegraph.structure.schema.VertexLabel;

public class VertexBuilder extends ElementBuilder<Vertex> {

    private final VertexMapping mapping;
    private final VertexLabel vertexLabel;
    private final Collection<String> nonNullKeys;
    private final ShortIdConfig shortIdConfig;
    private final Set<Object> prefilterIds;

    public VertexBuilder(LoadContext context, InputStruct struct,
                         VertexMapping mapping) {
        super(context, struct);
        this.mapping = mapping;
        this.vertexLabel = this.getVertexLabel(this.mapping.label());
        this.shortIdConfig = context.options().getShortIdConfig(this.mapping.label());
        this.nonNullKeys = this.nonNullableKeys(this.vertexLabel);
        this.prefilterIds = context.options().usePrefilter && !this.verifyOlapVertexBuilder() ?
                            context.prefilteredVertexIds(this.vertexLabel.name()) : null;
        // Ensure the id field is matched with id strategy
        this.checkIdField(context.options().dryRun);
    }

    @Override
    public VertexMapping mapping() {
        return this.mapping;
    }

    @Override
    public List<Vertex> build(String[] names, Object[] values) {
        if (this.prefilterEnabled()) {
            return this.buildPrefiltered(names, values, size -> { }, vertex -> true);
        }
        return this.parseRow(names, values).buildVertices(true);
    }

    // Reuse the endpoint identity path, without properties or the ingestion prefilter.
    public List<Vertex> buildIdentity(String[] names, Object[] values) {
        return this.parseRow(names, values).buildVertices(false);
    }

    public boolean prefilterEnabled() {
        return this.prefilterIds != null;
    }

    public List<Vertex> buildPrefiltered(String[] names, Object[] values,
                                        IntConsumer validateSize, Predicate<Vertex> filter) {
        VertexKVPairs row = this.parseRow(names, values);
        row.collectPrefilterIds();
        List<Vertex> vertices = row.buildVertices(true);
        List<PrefilterCandidate> candidates = new ArrayList<>(vertices.size());
        Set<Object> rowIds = new HashSet<>();
        for (int i = 0; i < vertices.size(); i++) {
            Vertex vertex = vertices.get(i);
            Object id = this.prefilterId(vertex, row.prefilterIds().get(i));
            if (id == null || (rowIds.add(id) && !this.prefilterIds.contains(id))) {
                candidates.add(new PrefilterCandidate(vertex, id));
            }
        }

        validateSize.accept(candidates.size());
        // A later vertex in an unfolded row may still fail validation or ID conversion.
        // Collect the accepted vertices before recording any of their original IDs.
        candidates.removeIf(candidate -> !filter.test(candidate.vertex()));
        List<Vertex> accepted = new ArrayList<>(candidates.size());
        for (PrefilterCandidate candidate : candidates) {
            if (candidate.id() == null || this.prefilterIds.add(candidate.id())) {
                accepted.add(candidate.vertex());
            }
        }
        return accepted;
    }

    private Object prefilterId(Vertex vertex, Object id) {
        if (id != null || this.shortIdConfig == null || this.shortIdConfig.getPrimaryKeyField() == null) {
            return id;
        }

        String field = this.shortIdConfig.getPrimaryKeyField();
        Object value = vertex.property(field);
        if (value == null) {
            return null;
        }
        DataType type = this.shortIdConfig.getIdFieldType();
        if (type.isText()) {
            return value.toString();
        } else if (type.isUUID()) {
            return DataTypeUtil.parseUUID(field, value);
        } else if (type.isNumber()) {
            return DataTypeUtil.parseNumber(field, value);
        }
        return null;
    }

    private VertexKVPairs parseRow(String[] names, Object[] values) {
        VertexKVPairs kvPairs;
        if (this.verifyOlapVertexBuilder()) {
            kvPairs = new VertexOlapKVPairs(this.vertexLabel);
        } else {
            kvPairs = this.newKVPairs(this.vertexLabel, this.mapping.unfold());
        }
        kvPairs.headerCaseSensitive(this.headerCaseSensitive());
        kvPairs.extractFromVertex(names, values);
        return kvPairs;
    }

    private record PrefilterCandidate(Vertex vertex, Object id) {
    }

    @Override
    protected SchemaLabel schemaLabel() {
        return this.vertexLabel;
    }

    @Override
    protected Collection<String> nonNullableKeys() {
        return this.nonNullKeys;
    }

    @Override
    protected boolean isIdField(String fieldName) {
        if (this.headerCaseSensitive()) {
            return fieldName.equals(this.mapping.idField());
        } else {
            return fieldName.equalsIgnoreCase(this.mapping.idField());
        }
    }

    private void checkIdField(boolean dryRun) {
        // OLAP property parsing does not require judgment
        if (this.verifyOlapVertexBuilder()) {
            return;
        }
        String name = this.vertexLabel.name();
        if (this.vertexLabel.idStrategy().isCustomize()) {
            if (dryRun && !this.mapping.skip() &&
                this.mapping.idField() == null && this.shortIdConfig != null &&
                this.shortIdConfig.getPrimaryKeyField() == null) {
                throw new LoadException("Dry run with --short-id requires an explicit 'id' field " +
                                        "in the mapping for vertex label '%s'. " +
                                        "The original key from the schema script is unavailable in preview.", name);
            }
            E.checkState(this.mapping.idField() != null || shortIdConfig != null,
                         "The id field can't be empty or null when " +
                         "id strategy is '%s' for vertex label '%s'",
                         this.vertexLabel.idStrategy(), name);
        } else if (this.vertexLabel.idStrategy().isPrimaryKey()) {
            E.checkState(this.mapping.idField() == null,
                         "The id field must be empty or null when " +
                         "id strategy is '%s' for vertex label '%s'",
                         this.vertexLabel.idStrategy(), name);
        } else {
            // The id strategy is automatic
            throw new IllegalArgumentException(
                    "Unsupported AUTOMATIC id strategy for hugegraph-loader");
        }
    }

    /**
     * Confirm whether it is OLAP property
     * @return
     */
    public boolean verifyOlapVertexBuilder() {
        return LoaderStruct.OLAP_VERTEX_ID.equals(this.mapping.idField());
    }
}
