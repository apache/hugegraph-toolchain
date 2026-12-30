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

package org.apache.hugegraph.unit;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

import java.util.Arrays;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;

import org.junit.Test;

import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.service.schema.GroovySchemaCompatibility;
import org.apache.hugegraph.structure.constant.DataType;
import org.apache.hugegraph.structure.constant.WriteType;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.IndexLabel;
import org.apache.hugegraph.structure.schema.PropertyKey;
import org.apache.hugegraph.structure.schema.VertexLabel;

public class GroovySchemaCompatibilityTest {

    @Test
    public void shouldPreserveLegacyGroovyResponse() {
        SchemaManager schema = mock(SchemaManager.class);
        when(schema.getGroovySchema()).thenReturn("legacy");

        org.junit.Assert.assertEquals("legacy",
                                      GroovySchemaCompatibility.export(schema));
    }

    @Test
    public void shouldRebuildGroovyFromStructuredSchema() {
        SchemaManager schema = mock(SchemaManager.class);
        when(schema.getGroovySchema()).thenReturn("");

        PropertyKey name = new PropertyKey.BuilderImpl("person's name", schema)
                           .asText().valueSet().ifNotExist().build();
        Map<String, Object> nested = new LinkedHashMap<>();
        nested.put("regions", Arrays.asList("east;west", "north\\south"));
        nested.put("empty", Collections.emptyList());
        nested.put("emptyMap", Collections.emptyMap());
        name.userdata().put("constraints", nested);
        name.userdata().put("codes", new int[]{1, 2});
        VertexLabel person = new VertexLabel.BuilderImpl("person", schema)
                             .usePrimaryKeyId()
                             .properties("person's name")
                             .primaryKeys("person's name")
                             .enableLabelIndex(false).ifNotExist().build();
        EdgeLabel knows = new EdgeLabel.BuilderImpl("knows", schema)
                          .link("person", "person")
                          .properties("person's name")
                          .multiTimes().ifNotExist().build();
        IndexLabel byName = new IndexLabel.BuilderImpl("by_name", schema)
                            .onV("person").by("person's name")
                            .secondary().ifNotExist().build();
        when(schema.getPropertyKeys()).thenReturn(Arrays.asList(name));
        when(schema.getVertexLabels()).thenReturn(Arrays.asList(person));
        when(schema.getEdgeLabels()).thenReturn(Arrays.asList(knows));
        when(schema.getIndexLabels()).thenReturn(Arrays.asList(byName));

        String result = GroovySchemaCompatibility.export(schema);

        assertTrue(result.contains("propertyKey('person\\'s name').asText()"));
        assertTrue(result.contains(".valueSet()"));
        assertTrue(result.contains(".userdata('codes', [1, 2])"));
        assertTrue(result.contains("'regions': ['east;west', " +
                                   "'north\\\\south']"));
        assertTrue(result.contains("'empty': []"));
        assertTrue(result.contains("'emptyMap': [:]"));
        assertTrue(result.contains("vertexLabel('person').usePrimaryKeyId()"));
        assertTrue(result.contains(".primaryKeys('person\\'s name')"));
        assertTrue(result.contains("edgeLabel('knows').link('person', 'person')"));
        assertTrue(result.contains(".multiTimes()"));
        assertTrue(result.contains("indexLabel('by_name').onV('person')"));
        assertTrue(result.contains(".by('person\\'s name').secondary()"));
    }

    @Test
    public void shouldExportBaseBeforeSubEdgeAndPreserveEndpoints() {
        SchemaManager schema = mock(SchemaManager.class);
        EdgeLabel base = new EdgeLabel.BuilderImpl("z_base", schema)
                         .asBase().enableLabelIndex(false).build();
        EdgeLabel sub = new EdgeLabel.BuilderImpl("a_sub", schema)
                        .withBase("z_base").link("person", "city")
                        .singleTime().enableLabelIndex(true).build();
        when(schema.getEdgeLabels()).thenReturn(Arrays.asList(sub, base));

        List<String> statements = GroovySchemaCompatibility.export(schema).lines().toList();

        assertEquals(Arrays.asList(
                "graph.schema().edgeLabel('z_base').asBase().enableLabelIndex(false)" +
                ".ifNotExist().create();",
                "graph.schema().edgeLabel('a_sub').withBase('z_base').link('person', 'city')" +
                ".singleTime().enableLabelIndex(true).ifNotExist().create();"
        ), statements);
    }

    @Test
    public void shouldExportSubEdgesWithoutSortKeysBeforeKeyedSiblings() {
        SchemaManager schema = mock(SchemaManager.class);
        EdgeLabel base = new EdgeLabel.BuilderImpl("relation", schema)
                         .asBase().build();
        EdgeLabel keyed = new EdgeLabel.BuilderImpl("buys", schema)
                          .withBase("relation").link("person", "city")
                          .multiTimes().properties("date").sortKeys("date").build();
        EdgeLabel unkeyed = new EdgeLabel.BuilderImpl("follows", schema)
                            .withBase("relation").link("person", "person")
                            .singleTime().build();
        when(schema.getEdgeLabels()).thenReturn(List.of(keyed, unkeyed, base));

        List<String> statements = GroovySchemaCompatibility.export(schema).lines().toList();

        assertEquals(3, statements.size());
        assertTrue(statements.get(0).contains("edgeLabel('relation').asBase()"));
        assertTrue(statements.get(1).contains("edgeLabel('follows').withBase('relation')"));
        assertTrue(statements.get(2).contains("edgeLabel('buys').withBase('relation')"));
        assertTrue(statements.get(2).contains(".sortKeys('date')"));
    }

    @Test
    public void shouldOmitAbsentLabelIndexWithoutBreakingStatements() {
        SchemaManager schema = mock(SchemaManager.class);
        VertexLabel city = new VertexLabel.BuilderImpl("city", schema)
                           .useAutomaticId().build();
        EdgeLabel near = new EdgeLabel.BuilderImpl("near", schema)
                         .link("city", "city").singleTime().build();
        when(schema.getVertexLabels()).thenReturn(Collections.singletonList(city));
        when(schema.getEdgeLabels()).thenReturn(Collections.singletonList(near));

        List<String> statements = GroovySchemaCompatibility.export(schema).lines().toList();

        assertEquals(Arrays.asList(
                "graph.schema().vertexLabel('city').useAutomaticId().ifNotExist().create();",
                "graph.schema().edgeLabel('near').link('city', 'city').singleTime()" +
                ".ifNotExist().create();"
        ), statements);
    }

    @Test
    public void shouldExportObjectDataTypeForServerGroovyBuilder() {
        SchemaManager schema = mock(SchemaManager.class);
        PropertyKey metadata = new PropertyKey.BuilderImpl("metadata", schema)
                               .dataType(DataType.OBJECT).build();
        when(schema.getPropertyKeys()).thenReturn(List.of(metadata));

        assertEquals("graph.schema().propertyKey('metadata')" +
                     ".dataType(org.apache.hugegraph.type.define.DataType.OBJECT)" +
                     ".ifNotExist().create();",
                     GroovySchemaCompatibility.export(schema));
    }

    @Test
    public void shouldExportOlapWriteTypesForServerGroovyBuilder() {
        SchemaManager schema = mock(SchemaManager.class);
        PropertyKey common = new PropertyKey.BuilderImpl("common", schema)
                             .asInt().writeType(WriteType.OLAP_COMMON).build();
        PropertyKey range = new PropertyKey.BuilderImpl("range", schema)
                            .asInt().writeType(WriteType.OLAP_RANGE).build();
        PropertyKey secondary = new PropertyKey.BuilderImpl("secondary", schema)
                                .asInt().writeType(WriteType.OLAP_SECONDARY).build();
        when(schema.getPropertyKeys()).thenReturn(List.of(secondary, range, common));

        List<String> statements = GroovySchemaCompatibility.export(schema).lines().toList();

        assertEquals(List.of(
                "graph.schema().propertyKey('common').asInt()" +
                ".writeType(org.apache.hugegraph.type.define.WriteType.OLAP_COMMON).ifNotExist().create();",
                "graph.schema().propertyKey('range').asInt()" +
                ".writeType(org.apache.hugegraph.type.define.WriteType.OLAP_RANGE).ifNotExist().create();",
                "graph.schema().propertyKey('secondary').asInt()" +
                ".writeType(org.apache.hugegraph.type.define.WriteType.OLAP_SECONDARY).ifNotExist().create();"
        ), statements);
    }

    @Test
    public void shouldReturnEmptyForActuallyEmptyStructuredSchema() {
        SchemaManager schema = mock(SchemaManager.class);
        when(schema.getGroovySchema()).thenReturn("");
        when(schema.getPropertyKeys()).thenReturn(Collections.emptyList());
        when(schema.getVertexLabels()).thenReturn(Collections.emptyList());
        when(schema.getEdgeLabels()).thenReturn(Collections.emptyList());
        when(schema.getIndexLabels()).thenReturn(Collections.emptyList());

        org.junit.Assert.assertEquals("",
                                      GroovySchemaCompatibility.export(schema));
    }

    @Test
    public void shouldSplitOnlyOutsideQuotedGroovyStrings() {
        String content = "graph.schema().propertyKey('a;\\'b').userdata(" +
                         "'path', 'c:\\\\tmp;east\\nwest').create();\r\n" +
                         "graph.schema().propertyKey(\"second;key\").create();";

        List<String> statements =
                GroovySchemaCompatibility.splitStatements(content);

        org.junit.Assert.assertEquals(2, statements.size());
        assertTrue(statements.get(0).contains("'a;\\'b'"));
        assertTrue(statements.get(0).contains("c:\\\\tmp;east\\nwest"));
        assertTrue(statements.get(1).contains("\"second;key\""));
    }

    @Test(expected = IllegalArgumentException.class)
    public void shouldRejectUnterminatedGroovyStrings() {
        GroovySchemaCompatibility.splitStatements(
                "graph.schema().propertyKey('unfinished);");
    }

    @Test
    public void shouldParseOlapPropertyKeyAndIgnoreNonOlapStatements() {
        SchemaManager schema = mock(SchemaManager.class);
        when(schema.propertyKey(anyString())).thenAnswer(
                call -> new PropertyKey.BuilderImpl(call.getArgument(0), schema));

        String olap = "graph.schema().propertyKey('score').asInt().valueSet()" +
                      ".calcMax().writeType(org.apache.hugegraph.type.define." +
                      "WriteType.OLAP_SECONDARY).userdata('meta', " +
                      "['tags': ['a', 'b'], 'count': 2, 'ok': true])" +
                      ".ifNotExist().create();";
        Optional<PropertyKey> parsed =
                GroovySchemaCompatibility.parseOlapPropertyKey(olap, schema);
        assertTrue(parsed.isPresent());
        PropertyKey key = parsed.get();
        assertEquals("score", key.name());
        assertEquals(DataType.INT, key.dataType());
        assertEquals(WriteType.OLAP_SECONDARY, key.writeType());
        assertFalse(key.checkExist());
        assertEquals(Map.of("tags", List.of("a", "b"), "count", 2, "ok", true),
                     key.userdata().get("meta"));

        assertTrue(GroovySchemaCompatibility.parseOlapPropertyKey(
                "graph.schema().propertyKey('name').asText().ifNotExist().create();",
                schema).isEmpty());
        assertTrue(GroovySchemaCompatibility.parseOlapPropertyKey(
                "graph.schema().vertexLabel('person').useAutomaticId().create();",
                schema).isEmpty());
    }

    @Test(expected = IllegalArgumentException.class)
    public void shouldRejectUnsupportedOlapPropertyKeyMethod() {
        SchemaManager schema = mock(SchemaManager.class);
        GroovySchemaCompatibility.parseOlapPropertyKey(
                "graph.schema().propertyKey('score').asInt().custom()" +
                ".writeType(org.apache.hugegraph.type.define.WriteType.OLAP_RANGE)" +
                ".ifNotExist().create();", schema);
    }
}
