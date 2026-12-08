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

import java.util.Iterator;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.rest.SerializeException;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Path;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.gremlin.Response;
import org.apache.hugegraph.structure.gremlin.Result;
import org.apache.hugegraph.structure.gremlin.ResultSet;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.Test;
import org.mockito.Mockito;

public class ResultSetTest {

    @Test
    public void testNumericTypeRemainsAnOrdinaryProjection() {
        assertProjections("""
                          [{"type":42,"labels":[["projected"]],"objects":["value"]},
                           {"type":0.5,"value":"fraction"}]
                          """);
    }

    @Test
    public void testBooleanAndCollectionTypesRemainOrdinaryProjections() {
        assertProjections("""
                          [{"type":false,"value":"boolean"},
                           {"type":["vertex","edge"],"value":"list"},
                           {"type":{"name":"vertex"},"value":"map"}]
                          """);
    }

    @Test
    public void testOtherProjectionTypesRemainUnchanged() {
        assertProjections("""
                          [{"type":"Vertex","labels":[["projected"]],"objects":["value"]},
                           {"type":null,"value":"null type"},
                           {"value":"absent type"}]
                          """);
    }

    @Test
    public void testGraphElementsAndPathsKeepTheirTypes() {
        ResultSet results = readResults("""
                                        [{"type":"vertex","id":"v1","label":"person"},
                                         {"type":"edge","id":"e1","label":"knows","outV":"v1","inV":"v2"},
                                         {"labels":[["start"]],"objects":["v1"]},
                                         {"type":null,"labels":[["end"]],"objects":["v2"]}]
                                        """);
        Iterator<Result> iterator = results.iterator();

        Vertex vertex = iterator.next().getVertex();
        Assert.assertEquals("v1", vertex.id());
        Assert.assertEquals("person", vertex.label());
        Edge edge = iterator.next().getEdge();
        Assert.assertEquals("e1", edge.id());
        Assert.assertEquals("v1", edge.sourceId());
        Assert.assertEquals("v2", edge.targetId());
        Path path = iterator.next().getPath();
        Assert.assertEquals(List.of(List.of("start")), path.labels());
        Assert.assertEquals(List.of("v1"), path.objects());
        Path pathWithNullType = iterator.next().getPath();
        Assert.assertEquals(List.of(List.of("end")), pathWithNullType.labels());
        Assert.assertEquals(List.of("v2"), pathWithNullType.objects());
        Assert.assertFalse(iterator.hasNext());
    }

    @Test
    public void testPathObjectsPreserveOrdinaryProjectionTypes() {
        ResultSet results = readResults("""
                                        [{"labels":[["start"]],"objects":[
                                          {"type":42,"value":"number"},
                                          {"type":false,"value":"boolean"},
                                          {"type":["vertex","edge"],"value":"list"},
                                          {"type":{"name":"vertex"},"value":"map"},
                                          {"type":null,"value":"null"},
                                          {"type":"Vertex","value":"nonentity"},
                                          {"value":"absent"}]}]
                                        """);
        Map<?, ?> rawPath = (Map<?, ?>) results.data().get(0);
        Iterator<Result> iterator = results.iterator();
        Path path = iterator.next().getPath();
        Assert.assertEquals(rawPath.get("objects"), path.objects());
        Assert.assertEquals(List.of(List.of("start")), path.labels());
        Assert.assertFalse(iterator.hasNext());
    }

    @Test
    public void testPathObjectsDecodeAndAttachGraphElements() {
        GraphManager graphManager = Mockito.mock(GraphManager.class);
        ResultSet results = readResults("""
                                        [{"labels":[],"objects":[
                                          {"type":"vertex","id":"v1","label":"person","properties":{"name":"Lee"}},
                                          {"type":"edge","id":"e1","label":"knows","outV":"v1","inV":"v2",
                                           "properties":{"weight":1}}]}]
                                        """, graphManager);
        Path path = results.get(0).getPath();
        Vertex vertex = (Vertex) path.objects().get(0);
        Edge edge = (Edge) path.objects().get(1);
        Assert.assertEquals("v1", vertex.id());
        Assert.assertEquals("e1", edge.id());
        Assert.assertEquals("v1", edge.sourceId());
        Assert.assertEquals("v2", edge.targetId());

        vertex.removeProperty("name");
        edge.removeProperty("weight");
        Mockito.verify(graphManager).eliminateVertexProperty(Mockito.argThat(
                updated -> "v1".equals(updated.id()) && "Lee".equals(updated.property("name"))));
        Mockito.verify(graphManager).eliminateEdgeProperty(Mockito.argThat(
                updated -> "e1".equals(updated.id()) && Integer.valueOf(1).equals(updated.property("weight"))));
    }

    @Test
    public void testPathObjectsRejectMalformedRecognizedGraphElements() {
        for (String type : List.of("vertex", "edge")) {
            ResultSet results = readResults("""
                                            [{"labels":[],"objects":[{"type":"%s","label":[]}]}]
                                            """.formatted(type));
            Assert.assertThrows(SerializeException.class, () -> results.iterator().next());
        }
    }

    private static void assertProjections(String rows) {
        ResultSet results = readResults(rows);
        Iterator<Result> iterator = results.iterator();
        for (Object row : results.data()) {
            Assert.assertEquals(row, iterator.next().getObject());
        }
        Assert.assertFalse(iterator.hasNext());
    }

    private static ResultSet readResults(String rows) {
        return readResults(rows, Mockito.mock(GraphManager.class));
    }

    private static ResultSet readResults(String rows, GraphManager graphManager) {
        Response response = JsonUtil.fromJson("{\"result\":{\"data\":" + rows + ",\"meta\":{}}}", Response.class);
        response.graphManager(graphManager);
        return response.result();
    }
}
