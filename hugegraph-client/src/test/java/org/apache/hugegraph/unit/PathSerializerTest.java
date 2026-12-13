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

import java.lang.management.ManagementFactory;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.Iterator;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.exception.InvalidResponseException;
import org.apache.hugegraph.serializer.PathDeserializer;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Path;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Assume;
import org.junit.Test;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.module.SimpleModule;
import com.google.common.collect.ImmutableList;
import com.sun.management.ThreadMXBean;

public class PathSerializerTest extends BaseUnitTest {

    private final ObjectMapper mapper = new ObjectMapper().registerModule(
            new SimpleModule().addDeserializer(Path.class, new PathDeserializer()));

    @Test
    public void testSerializeAndDeserializePathWithVertexAndEdge() throws JsonProcessingException {
        Vertex vertex = new Vertex("person");
        vertex.id("person:marko");
        vertex.property("name", "marko");
        vertex.property("age", 29);
        vertex.property("city", "Beijing");

        Edge edge = new Edge("knows");
        edge.id("person:marko>knows>>person:vadas");
        edge.sourceId("person:marko");
        edge.sourceLabel("person");
        edge.targetId("person:vadas");
        edge.targetLabel("person");
        edge.property("date", "2016-01-10");
        edge.property("weight", 0.5);

        Vertex target = new Vertex("person");
        target.id("person:vadas");
        target.property("name", "vadas");

        Path path = new Path();
        path.labels(List.of("start"), List.of(), List.of("end"));
        path.objects(vertex, edge, target);
        path.crosspoint(vertex.id());

        String json = serialize(path);
        Path pathCopy = this.mapper.readValue(json, Path.class);

        Assert.assertEquals(path.labels(), pathCopy.labels());
        Assert.assertEquals(path.crosspoint(), pathCopy.crosspoint());
        List<Object> objects = pathCopy.objects();
        Assert.assertEquals(3, objects.size());
        assertVertex(vertex, (Vertex) objects.get(0));
        Edge decoded = (Edge) objects.get(1);
        Assert.assertEquals(edge.id(), decoded.id());
        Assert.assertEquals(edge.label(), decoded.label());
        Assert.assertEquals(edge.sourceId(), decoded.sourceId());
        Assert.assertEquals(edge.sourceLabel(), decoded.sourceLabel());
        Assert.assertEquals(edge.targetId(), decoded.targetId());
        Assert.assertEquals(edge.targetLabel(), decoded.targetLabel());
        Assert.assertEquals(edge.properties(), decoded.properties());
        assertVertex(target, (Vertex) objects.get(2));
    }

    @Test
    public void testDeserializePathWithSimpleType() throws JsonProcessingException {
        String json = "{"
                      + "\"labels\":["
                      + "[],"
                      + "[]"
                      + "],"
                      + "\"objects\":["
                      + "\"marko\","
                      + "\"lop\""
                      + "]"
                      + "}";

        Path path = this.mapper.readValue(json, Path.class);

        Assert.assertEquals(2, path.labels().size());
        Assert.assertEquals(ImmutableList.of(), path.labels().get(0));
        Assert.assertEquals(ImmutableList.of(), path.labels().get(1));

        Assert.assertEquals(2, path.objects().size());
        Assert.assertArrayEquals(new Object[]{"marko", "lop"},
                                 path.objects().toArray());

        json = "{"
               + "\"labels\":["
               + "[],"
               + "[]"
               + "],"
               + "\"objects\":["
               + "29,"
               + "32"
               + "]"
               + "}";

        path = this.mapper.readValue(json, Path.class);

        Assert.assertEquals(2, path.objects().size());
        Assert.assertArrayEquals(new Object[]{29, 32},
                                 path.objects().toArray());
    }

    @Test
    public void testDeserializePathWithListType() throws JsonProcessingException {
        String json = "{"
                      + "\"labels\":["
                      + "[],"
                      + "[]"
                      + "],"
                      + "\"objects\":["
                      + "[\"Beijing\", \"Beijing\"],"
                      + "[\"Wuhan\", \"Hongkong\"]"
                      + "]"
                      + "}";

        Path path = this.mapper.readValue(json, Path.class);

        Assert.assertEquals(2, path.labels().size());
        Assert.assertEquals(ImmutableList.of(), path.labels().get(0));
        Assert.assertEquals(ImmutableList.of(), path.labels().get(1));

        Assert.assertEquals(2, path.objects().size());
        Assert.assertArrayEquals(new Object[]{ImmutableList.of("Beijing", "Beijing"),
                                              ImmutableList.of("Wuhan", "Hongkong")},
                                 path.objects().toArray());
    }

    @Test
    public void testDeserializeLongPathPreservesOrderAndViews() throws JsonProcessingException {
        List<Object> labels = new ArrayList<>();
        List<Object> objects = new ArrayList<>();
        for (int i = 0; i < 4096; i++) {
            labels.add(List.of("step-" + i));
            objects.add(i);
        }
        labels.add(null);
        objects.add(null);
        String json = serialize(Map.of("labels", labels, "objects", objects));

        Path path = this.mapper.readValue(json, Path.class);
        List<Object> labelView = path.labels();
        List<Object> objectView = path.objects();
        Assert.assertEquals(labels, labelView);
        Assert.assertEquals(objects, objectView);
        Assert.assertThrows(UnsupportedOperationException.class, () -> labelView.add("invalid"));
        Assert.assertThrows(UnsupportedOperationException.class, () -> objectView.add("invalid"));

        Iterator<Object> labelSnapshot = labelView.iterator();
        Iterator<Object> objectSnapshot = objectView.iterator();
        path.labels("last");
        path.objects(4096);
        Assert.assertEquals("last", labelView.get(labels.size()));
        Assert.assertEquals(4096, objectView.get(objects.size()));
        List<Object> originalLabels = new ArrayList<>();
        List<Object> originalObjects = new ArrayList<>();
        labelSnapshot.forEachRemaining(originalLabels::add);
        objectSnapshot.forEachRemaining(originalObjects::add);
        Assert.assertEquals(labels, originalLabels);
        Assert.assertEquals(objects, originalObjects);
    }

    @Test
    public void testPathDecodeAllocationGrowsWithPathSize() throws JsonProcessingException {
        java.lang.management.ThreadMXBean threadBean = ManagementFactory.getThreadMXBean();
        Assume.assumeTrue("Per-thread allocation tracking is unavailable",
                          threadBean instanceof ThreadMXBean);
        ThreadMXBean allocations = (ThreadMXBean) threadBean;
        Assume.assumeTrue("Per-thread allocation tracking is disabled",
                          allocations.isThreadAllocatedMemorySupported() &&
                          allocations.isThreadAllocatedMemoryEnabled());

        int shortSize = 1024;
        int longSize = 4 * shortSize;
        String shortJson = uniformPathJson(shortSize);
        String longJson = uniformPathJson(longSize);
        for (int i = 0; i < 3; i++) {
            this.mapper.readValue(shortJson, Path.class);
            this.mapper.readValue(longJson, Path.class);
        }

        long[] shortSamples = new long[5];
        long[] longSamples = new long[5];
        for (int i = 0; i < shortSamples.length; i++) {
            shortSamples[i] = this.decodeAllocatedBytes(allocations, shortJson, shortSize);
            longSamples[i] = this.decodeAllocatedBytes(allocations, longJson, longSize);
        }
        Arrays.sort(shortSamples);
        Arrays.sort(longSamples);
        long shortBytes = shortSamples[shortSamples.length / 2];
        long longBytes = longSamples[longSamples.length / 2];
        // Four times as many steps should allocate roughly four times as much.
        // Leave room for JVM variation while detecting repeated array copies.
        Assert.assertTrue("Expected bounded allocation growth, short path used " +
                          shortBytes + " bytes, long path used " + longBytes + " bytes",
                          shortBytes > 0 && longBytes <= 6 * shortBytes);
    }

    @Test
    public void testDeserializePathWithoutOptionalFields() throws JsonProcessingException {
        Path path = this.mapper.readValue("{\"objects\":[]}", Path.class);
        Assert.assertTrue(path.labels().isEmpty());
        Assert.assertTrue(path.objects().isEmpty());
        Assert.assertNull(path.crosspoint());
    }

    @Test
    public void testMalformedPathDiagnostics() {
        this.assertInvalidPath("{\"labels\":{},\"objects\":[]}", "labels");
        this.assertInvalidPath("{}", "objects");
        this.assertInvalidPath("{\"objects\":null}", "objects");
        this.assertInvalidPath("{\"objects\":[{\"type\":\"unknown\"}]}",
                               "vertex/edge");
    }

    private void assertInvalidPath(String json, String field) {
        Assert.assertThrows(InvalidResponseException.class,
                            () -> this.mapper.readValue(json, Path.class), error -> {
                                Assert.assertTrue(error.getMessage().contains("expect '" + field + "'"));
                            });
    }

    private static String uniformPathJson(int size) {
        return serialize(Map.of("labels", Collections.nCopies(size, List.of("step")),
                                "objects", Collections.nCopies(size, "value")));
    }

    private long decodeAllocatedBytes(ThreadMXBean allocations, String json,
                                      int size) throws JsonProcessingException {
        long before = allocations.getCurrentThreadAllocatedBytes();
        Path path = this.mapper.readValue(json, Path.class);
        long bytes = allocations.getCurrentThreadAllocatedBytes() - before;
        Assert.assertEquals(size, path.size());
        return bytes;
    }

    private static void assertVertex(Vertex expected, Vertex actual) {
        Assert.assertEquals(expected.id(), actual.id());
        Assert.assertEquals(expected.label(), actual.label());
        Assert.assertEquals(expected.properties(), actual.properties());
    }
}
