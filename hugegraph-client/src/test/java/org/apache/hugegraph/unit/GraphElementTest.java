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

import java.util.Date;
import java.util.List;
import java.util.UUID;

import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.exception.InvalidOperationException;
import org.apache.hugegraph.structure.GraphElement;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;
import org.mockito.ArgumentCaptor;
import org.mockito.Mockito;

import com.google.common.collect.ImmutableList;
import com.google.common.collect.ImmutableMap;
import com.google.common.collect.ImmutableSet;

public class GraphElementTest extends BaseUnitTest {

    @Test
    public void testVertexPropertyAcceptsSupportedTypes() {
        Vertex vertex = new Vertex("person");
        UUID uuid = UUID.randomUUID();
        Date date = new Date();

        vertex.property("name", "marko")
              .property("age", 29)
              .property("score", 1.5D)
              .property("alive", true)
              .property("uuid", uuid)
              .property("birth", date)
              .property("blob", new byte[]{1, 2})
              .property("tags", ImmutableList.of("a", "b"))
              .property("cities", ImmutableSet.of("x"));

        Assert.assertEquals(9, vertex.sizeOfProperties());
        Assert.assertEquals("marko", vertex.property("name"));
        Assert.assertEquals(uuid, vertex.property("uuid"));
        Assert.assertEquals(date, vertex.property("birth"));
    }

    @Test
    public void testVertexPropertyRejectsInvalidValues() {
        Vertex vertex = new Vertex("person");

        Assert.assertThrows(NullPointerException.class, () -> {
            vertex.property(null, "marko");
        });
        Assert.assertThrows(NullPointerException.class, () -> {
            vertex.property("name", null);
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            vertex.property("map", ImmutableMap.of("k", "v"));
        }, e -> {
            Assert.assertContains("Invalid property value type", e.getMessage());
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            vertex.property("object", new Object());
        });
        Assert.assertEquals(0, vertex.sizeOfProperties());
    }

    @Test
    public void testEdgePropertyRejectsInvalidValues() {
        Edge edge = new Edge("knows");

        edge.property("weight", 0.5D);
        Assert.assertEquals(0.5D, edge.property("weight"));

        Assert.assertThrows(NullPointerException.class, () -> {
            edge.property("date", null);
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            edge.property("object", new Object());
        });
        Assert.assertEquals(1, edge.sizeOfProperties());
    }

    @Test
    public void testRemoveMissingProperty() {
        Vertex vertex = new Vertex("person");
        vertex.id("1:marko");
        Assert.assertThrows(InvalidOperationException.class, () -> {
            vertex.removeProperty("missing");
        }, e -> {
            Assert.assertContains("doesn't have the property 'missing'", e.getMessage());
        });

        Edge edge = new Edge("knows");
        Assert.assertThrows(InvalidOperationException.class, () -> {
            edge.removeProperty("missing");
        });
    }

    @Test
    public void testRemoveLocalVertexProperty() {
        Vertex vertex = new Vertex("person");
        vertex.property("name", "marko").property("age", 29);

        Assert.assertSame(vertex, vertex.removeProperty("age"));
        Assert.assertEquals(ImmutableMap.of("name", "marko"), vertex.properties());
    }

    @Test
    public void testRemoveLocalEdgePropertyWithoutEndpoints() {
        GraphElement edge = new Edge("knows");
        edge.property("weight", 0.5D).property("year", 2026);

        Assert.assertSame(edge, edge.removeProperty("weight"));
        Assert.assertEquals(ImmutableMap.of("year", 2026), edge.properties());
    }

    @Test
    public void testRemoveLocalNullValuedProperty() {
        String json = "{\"label\":\"local\",\"properties\":{\"nullable\":null,\"keep\":7}}";
        Vertex vertex = deserialize(json, Vertex.class);
        Edge edge = deserialize(json, Edge.class);

        for (GraphElement element : List.of(vertex, edge)) {
            Assert.assertTrue(element.properties().containsKey("nullable"));
            Assert.assertNull(element.property("nullable"));
            Assert.assertSame(element, element.removeProperty("nullable"));
            Assert.assertEquals(ImmutableMap.of("keep", 7), element.properties());
        }
    }

    @Test
    public void testRemoveAttachedVertexProperty() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        Vertex vertex = new Vertex("person");
        vertex.id("v1");
        vertex.property("name", "marko").property("age", 29);
        vertex.attachManager(manager);

        Assert.assertSame(vertex, vertex.removeProperty("age"));

        ArgumentCaptor<Vertex> payload = ArgumentCaptor.forClass(Vertex.class);
        Mockito.verify(manager).eliminateVertexProperty(payload.capture());
        Mockito.verifyNoMoreInteractions(manager);
        Assert.assertEquals("v1", payload.getValue().id());
        Assert.assertEquals("person", payload.getValue().label());
        Assert.assertEquals(ImmutableMap.of("age", 29), payload.getValue().properties());
        Assert.assertEquals(ImmutableMap.of("name", "marko"), vertex.properties());
    }

    @Test
    public void testRemoveAttachedEdgeProperty() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        Edge edge = identifiedEdge();
        edge.property("weight", 0.5D).property("year", 2026);
        edge.attachManager(manager);

        Assert.assertSame(edge, edge.removeProperty("weight"));

        ArgumentCaptor<Edge> payload = ArgumentCaptor.forClass(Edge.class);
        Mockito.verify(manager).eliminateEdgeProperty(payload.capture());
        Mockito.verifyNoMoreInteractions(manager);
        Assert.assertEquals("e1", payload.getValue().id());
        Assert.assertEquals("knows", payload.getValue().label());
        Assert.assertEquals("v1", payload.getValue().sourceId());
        Assert.assertEquals("v2", payload.getValue().targetId());
        Assert.assertEquals(ImmutableMap.of("weight", 0.5D), payload.getValue().properties());
        Assert.assertEquals(ImmutableMap.of("year", 2026), edge.properties());
    }

    @Test
    public void testRemoveAttachedPropertyKeepsLocalValueWhenManagerFails() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        InvalidOperationException rejection = new InvalidOperationException("synthetic removal rejection");
        Mockito.when(manager.eliminateVertexProperty(Mockito.any(Vertex.class))).thenThrow(rejection);
        Mockito.when(manager.eliminateEdgeProperty(Mockito.any(Edge.class))).thenThrow(rejection);

        Vertex vertex = new Vertex("person");
        vertex.id("v1");
        vertex.property("age", 29);
        vertex.attachManager(manager);
        Edge edge = identifiedEdge();
        edge.property("age", 7);
        edge.attachManager(manager);

        Assert.assertThrows(InvalidOperationException.class, () -> vertex.removeProperty("age"),
                            error -> Assert.assertSame(rejection, error));
        Assert.assertThrows(InvalidOperationException.class, () -> edge.removeProperty("age"),
                            error -> Assert.assertSame(rejection, error));
        Assert.assertEquals(29, vertex.property("age"));
        Assert.assertEquals(7, edge.property("age"));
        Mockito.verify(manager).eliminateVertexProperty(Mockito.any(Vertex.class));
        Mockito.verify(manager).eliminateEdgeProperty(Mockito.any(Edge.class));
        Mockito.verifyNoMoreInteractions(manager);
    }

    @Test
    public void testRemoveAttachedNullValuedPropertyRemainsUnsupported() {
        GraphManager manager = Mockito.mock(GraphManager.class);
        String json = "{\"label\":\"attached\",\"properties\":{\"nullable\":null}}";
        Vertex vertex = deserialize(json, Vertex.class);
        Edge edge = deserialize(json, Edge.class);
        edge.sourceId("v1");
        edge.targetId("v2");

        for (GraphElement element : List.of(vertex, edge)) {
            element.attachManager(manager);
            Assert.assertThrows(NullPointerException.class, () -> element.removeProperty("nullable"));
            Assert.assertTrue(element.properties().containsKey("nullable"));
        }
        Mockito.verifyNoInteractions(manager);
    }

    private static Edge identifiedEdge() {
        Edge edge = new Edge("knows");
        edge.id("e1");
        edge.sourceId("v1");
        edge.targetId("v2");
        return edge;
    }
}
