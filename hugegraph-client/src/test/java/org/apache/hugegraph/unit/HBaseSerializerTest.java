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

package org.apache.hugegraph.unit;

import java.util.HexFormat;
import java.util.List;

import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.serializer.direct.HBaseSerializer;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.PropertyKey;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Before;
import org.junit.Test;
import org.mockito.Mockito;

public class HBaseSerializerTest extends BaseUnitTest {

    private HBaseSerializer serializer;

    @Before
    public void setup() {
        HugeClient client = Mockito.mock(HugeClient.class);
        SchemaManager schema = Mockito.mock(SchemaManager.class);
        Mockito.when(client.schema()).thenReturn(schema);
        Mockito.when(schema.getVertexLabels()).thenReturn(List.of(
                deserialize("{\"name\":\"person\",\"id\":5}", VertexLabel.class)));
        Mockito.when(schema.getEdgeLabels()).thenReturn(List.of(
                deserialize("{\"name\":\"knows\",\"id\":6}", EdgeLabel.class),
                deserialize("{\"name\":\"visits\",\"id\":7,\"frequency\":\"MULTIPLE\"," +
                            "\"sort_keys\":[\"rank\"]}", EdgeLabel.class)));
        Mockito.when(schema.getPropertyKeys()).thenReturn(List.of(
                propertyKey("rank", 1, "INT"),
                propertyKey("payload", 2, "BLOB"),
                propertyKey("meta", 3, "OBJECT")));
        this.serializer = new HBaseSerializer(client, 1, 1);
    }

    @Test
    public void testOrdinaryKeysAndValuesKeepTheirEncoding() {
        HexFormat hex = HexFormat.of();
        Vertex vertex = vertex().property("rank", 42);
        Edge edge = edge("knows").property("rank", 42);

        Assert.assertArrayEquals(hex.parseHex("00000801"), this.serializer.getKeyBytes(vertex));
        Assert.assertArrayEquals(hex.parseHex("00000801820806000802"),
                                 this.serializer.getKeyBytes(edge));
        Assert.assertArrayEquals(hex.parseHex("080501012a"), this.serializer.getValueBytes(vertex));
        Assert.assertArrayEquals(hex.parseHex("01012a"), this.serializer.getValueBytes(edge));
    }

    @Test
    public void testRejectsBothEdgesOfALabelWithSortKeys() {
        Edge first = edge("visits").property("rank", 2);
        Edge second = edge("visits").property("rank", 9);

        for (Edge edge : List.of(first, second)) {
            Assert.assertThrows(IllegalArgumentException.class, () -> this.serializer.getKeyBytes(edge),
                                e -> Assert.assertContains("visits", e.getMessage()));
        }
    }

    @Test
    public void testRejectsUnsupportedVertexProperty() {
        Vertex blob = vertex().property("payload", new byte[]{1, 2});
        Vertex object = vertex().property("meta", "metadata");
        Assert.assertThrows(IllegalArgumentException.class, () -> this.serializer.getValueBytes(blob),
                            e -> Assert.assertContains("'payload' (BLOB)", e.getMessage()));
        Assert.assertThrows(IllegalArgumentException.class, () -> this.serializer.getValueBytes(object),
                            e -> Assert.assertContains("'meta' (OBJECT)", e.getMessage()));
    }

    @Test
    public void testRejectsUnsupportedEdgeProperty() {
        Edge blob = edge("knows").property("payload", new byte[]{1, 2});
        Edge object = edge("knows").property("meta", "metadata");
        Assert.assertThrows(IllegalArgumentException.class, () -> this.serializer.getValueBytes(blob),
                            e -> Assert.assertContains("'payload' (BLOB)", e.getMessage()));
        Assert.assertThrows(IllegalArgumentException.class, () -> this.serializer.getValueBytes(object),
                            e -> Assert.assertContains("'meta' (OBJECT)", e.getMessage()));
    }

    private static Vertex vertex() {
        Vertex vertex = new Vertex("person");
        vertex.id(1L);
        return vertex;
    }

    private static Edge edge(String label) {
        Edge edge = new Edge(label);
        edge.sourceId(1L);
        edge.targetId(2L);
        return edge;
    }

    private static PropertyKey propertyKey(String name, int id, String type) {
        String json = String.format("{\"name\":\"%s\",\"id\":%d,\"data_type\":\"%s\"}", name, id, type);
        return deserialize(json, PropertyKey.class);
    }
}
