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

package org.apache.hugegraph.entity.query;

import java.lang.management.ManagementFactory;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.stream.Collectors;

import org.apache.hugegraph.entity.graph.VertexQueryEntity;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.junit.Assert;
import org.junit.Assume;
import org.junit.Test;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.management.ThreadMXBean;

public class GraphViewTest {

    private volatile GraphView sampledView;

    @Test
    public void testAdjacencyAndDegreeWithParallelLoopsAndDanglingEdges() {
        List<Vertex> vertices = List.of(vertex("a"), vertex("b"), vertex("c"),
                                        vertex("d"), vertex("isolated"));
        List<Edge> edges = List.of(edge("ab-1", "a", "b"),
                                   edge("ab-2", "a", "b"),
                                   edge("aa", "a", "a"),
                                   edge("cd", "c", "d"),
                                   edge("dx", "d", "missing"));

        GraphView view = new GraphView(vertices, edges);
        Map<Object, Object> neighbors = view.getVertices().stream().collect(
                Collectors.toMap(VertexQueryEntity::id,
                                 vertex -> vertex.getStatistics().get("incidence_vertices")));
        Assert.assertEquals(Map.of("a", Set.of("a", "b"),
                                   "b", Set.of("a"),
                                   "c", Set.of("d"),
                                   "d", Set.of("c"),
                                   "isolated", Set.of()), neighbors);
        Assert.assertEquals(List.of("isolated"), view.getStatistics().get("isolated_vertices"));
        Assert.assertEquals(List.of("cd"), view.getStatistics().get("isolated_edges"));
        Assert.assertEquals(List.of(Map.of("label", "node", "count", 5)),
                            view.getStatistics().get("vertex_label"));
        Assert.assertEquals(List.of(Map.of("label", "rel", "count", 5)),
                            view.getStatistics().get("edge_label"));

        JsonNode result = new ObjectMapper().valueToTree(view);
        Map<String, Integer> degrees = new HashMap<>();
        for (JsonNode vertex : result.path("statistics").path("highest_degree_vertices")) {
            degrees.put(vertex.path("id").asText(), vertex.path("degree").asInt());
        }
        Assert.assertEquals(Map.of("a", 4, "b", 2, "c", 1, "d", 2,
                                   "isolated", 0, "missing", 1), degrees);
        JsonNode isolatedNeighbors = result.path("vertices").get(4).path("statistics")
                                           .path("incidence_vertices");
        Assert.assertTrue(isolatedNeighbors.isArray());
        Assert.assertTrue(isolatedNeighbors.isEmpty());
    }

    @Test
    public void testSparseGraphAllocationGrowsWithGraphSize() {
        java.lang.management.ThreadMXBean platformBean = ManagementFactory.getThreadMXBean();
        Assume.assumeTrue("JVM must expose thread allocation accounting",
                          platformBean instanceof ThreadMXBean);
        ThreadMXBean allocations = (ThreadMXBean) platformBean;
        Assume.assumeTrue("Thread allocation accounting must be enabled",
                          allocations.isThreadAllocatedMemorySupported() &&
                          allocations.isThreadAllocatedMemoryEnabled());

        SparseGraph small = disconnectedPairs(512);
        SparseGraph large = disconnectedPairs(1024);
        for (int i = 0; i < 8; i++) {
            this.sampledView = new GraphView(small.vertices(), small.edges());
            this.sampledView = new GraphView(large.vertices(), large.edges());
        }

        // Every vertex has degree one. Doubling both counts should roughly
        // double allocations, even with some JVM and collection overhead.
        long smallBytes = this.medianGraphAllocation(allocations, small);
        long largeBytes = this.medianGraphAllocation(allocations, large);
        Assert.assertEquals(large.vertices().size(), this.sampledView.getVertices().size());
        Assert.assertTrue("Allocated " + smallBytes + " then " + largeBytes + " bytes",
                          smallBytes > 0 && largeBytes > 0 && largeBytes < 2.6 * smallBytes);
    }

    private long medianGraphAllocation(ThreadMXBean allocations, SparseGraph graph) {
        long[] samples = new long[7];
        for (int i = 0; i < samples.length; i++) {
            long before = allocations.getCurrentThreadAllocatedBytes();
            this.sampledView = new GraphView(graph.vertices(), graph.edges());
            samples[i] = allocations.getCurrentThreadAllocatedBytes() - before;
        }
        Arrays.sort(samples);
        return samples[samples.length / 2];
    }

    private static SparseGraph disconnectedPairs(int pairs) {
        List<Vertex> vertices = new ArrayList<>(2 * pairs);
        List<Edge> edges = new ArrayList<>(pairs);
        for (int i = 0; i < pairs; i++) {
            String source = "source-" + i;
            String target = "target-" + i;
            vertices.add(vertex(source));
            vertices.add(vertex(target));
            edges.add(edge("edge-" + i, source, target));
        }
        return new SparseGraph(vertices, edges);
    }

    private static Vertex vertex(String id) {
        Vertex vertex = new Vertex("node");
        vertex.id(id);
        return vertex;
    }

    private static Edge edge(String id, String source, String target) {
        Edge edge = new Edge("rel");
        edge.id(id);
        edge.sourceId(source);
        edge.targetId(target);
        return edge;
    }

    private record SparseGraph(List<Vertex> vertices, List<Edge> edges) {}
}
