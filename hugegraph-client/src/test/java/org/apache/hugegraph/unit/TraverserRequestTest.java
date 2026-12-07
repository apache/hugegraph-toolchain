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

import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.function.Supplier;

import org.apache.hugegraph.api.traverser.CustomizedPathsAPI;
import org.apache.hugegraph.api.traverser.NeighborRankAPI;
import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.rest.RestResult;
import org.apache.hugegraph.structure.constant.Direction;
import org.apache.hugegraph.structure.traverser.CountRequest;
import org.apache.hugegraph.structure.traverser.CrosspointsRequest;
import org.apache.hugegraph.structure.traverser.CustomizedPathsRequest;
import org.apache.hugegraph.structure.traverser.EdgeStep;
import org.apache.hugegraph.structure.traverser.KneighborRequest;
import org.apache.hugegraph.structure.traverser.KoutRequest;
import org.apache.hugegraph.structure.traverser.RepeatEdgeStep;
import org.apache.hugegraph.structure.traverser.SameNeighborsBatchRequest;
import org.apache.hugegraph.structure.traverser.TemplatePathsRequest;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.Test;
import org.mockito.Mockito;

import com.fasterxml.jackson.databind.JsonNode;

public class TraverserRequestTest {

    @Test
    public void testCustomizedPathsSkipDegreeOnBuilder() {
        CustomizedPathsRequest.Builder builder = CustomizedPathsRequest.builder();
        builder.sources().ids("1:marko");
        builder.steps().degree(137);
        Assert.assertFalse(JsonUtil.toJson(builder.build()).contains("skip_degree"));

        Assert.assertFalse(JsonUtil.toJson(customizedPathsWithSkip(137, 0).build())
                                   .contains("skip_degree"));
        Assert.assertContains("\"skip_degree\":150",
                              JsonUtil.toJson(customizedPathsWithSkip(137, 150).build()));
        for (long skipDegree : List.of(900_000L, 10_000_000L)) {
            Assert.assertEquals(skipDegree, json(customizedPathsWithSkip(137, skipDegree).build())
                                            .at("/steps/0/skip_degree").asLong());
        }
        Assert.assertThrows(IllegalArgumentException.class, customizedPathsWithSkip(137, -1)::build);
        Assert.assertThrows(IllegalArgumentException.class, customizedPathsWithSkip(137, 136)::build);
        Assert.assertThrows(IllegalArgumentException.class, customizedPathsWithSkip(-1, 150)::build);
        Assert.assertThrows(IllegalArgumentException.class,
                            customizedPathsWithSkip(137, 10_000_001)::build);
    }

    @Test
    public void testCustomizedPathsSkipDegreeOnDeserializedRequest() {
        RestClient client = Mockito.mock(RestClient.class);
        CustomizedPathsAPI api = new CustomizedPathsAPI(client, "DEFAULT", "hugegraph");
        String body = "{\"sources\":{\"ids\":[\"1:marko\"]},\"steps\":[" +
                      "{\"degree\":137},{\"degree\":137,\"skip_degree\":%d}]}";
        CustomizedPathsRequest accepted = JsonUtil.fromJson(String.format(body, 900_000),
                                                            CustomizedPathsRequest.class);
        RestResult response = Mockito.mock(RestResult.class);
        Mockito.when(client.post(api.path(), accepted)).thenReturn(response);
        api.post(accepted);
        Mockito.verify(client).post(api.path(), accepted);

        CustomizedPathsRequest rejected = JsonUtil.fromJson(String.format(body, 10_000_001),
                                                            CustomizedPathsRequest.class);
        Assert.assertThrows(IllegalArgumentException.class, () -> api.post(rejected));
        Mockito.verifyNoMoreInteractions(client);
    }

    private static CustomizedPathsRequest.Builder customizedPathsWithSkip(long degree, long skip) {
        CustomizedPathsRequest.Builder builder = CustomizedPathsRequest.builder();
        builder.sources().ids("1:marko");
        builder.steps().skipDegree(skip).degree(degree).sample(100);
        return builder;
    }

    @Test
    public void testKoutCountOnlyRejectsVertexMessage() {
        KoutRequest.Builder builder = KoutRequest.builder();
        builder.source("1:marko").maxDepth(2).countOnly(true).withVertex(true);
        builder.steps();
        Assert.assertThrows(IllegalArgumentException.class, builder::build, e -> {
            Assert.assertEquals("Can't return vertex or path or edge " +
                                "when count only is true", e.getMessage());
        });
    }

    @Test
    public void testKoutToString() {
        KoutRequest.Builder builder = KoutRequest.builder();
        builder.source("1:marko").maxDepth(2);
        builder.steps();
        String str = builder.build().toString();
        Assert.assertTrue(str, str.startsWith("KoutRequest{source=1:marko,"));
        Assert.assertContains(",maxDepth=2,nearest=true,", str);
        Assert.assertTrue(str, str.endsWith("}"));
    }

    @Test
    public void testKneighborToString() {
        KneighborRequest.Builder builder = KneighborRequest.builder();
        builder.source("1:marko").maxDepth(3);
        builder.steps();
        String str = builder.build().toString();
        Assert.assertTrue(str, str.startsWith("KneighborRequest{source=1:marko,"));
        Assert.assertContains(",maxDepth=3,countOnly=false,", str);
        Assert.assertTrue(str, str.endsWith("}"));
    }

    @Test
    public void testCountToString() {
        CountRequest.Builder builder = CountRequest.builder();
        builder.source("1:marko").dedupSize(10L);
        builder.steps();
        String str = builder.build().toString();
        Assert.assertTrue(str, str.startsWith("CountRequest{source=1:marko,"));
        Assert.assertTrue(str, str.endsWith("containsTraversed=false,dedupSize=10}"));
    }

    @Test
    public void testNeighborRankBuildSnapshots() {
        NeighborRankAPI.Request.Builder builder = NeighborRankAPI.Request.builder();
        builder.source("v1");
        NeighborRankAPI.Request.Step.Builder step = builder.steps().direction(Direction.OUT).labels("first");
        builder.steps().direction(Direction.IN).labels("second");
        NeighborRankAPI.Request first = checkRepeatedBuild(builder::build);
        JsonNode before = json(first);
        Assert.assertEquals(List.of("first", "second"), stepLabels(before));

        builder.source("v2").alpha(0.3);
        step.labels("added").top(5);
        JsonNode updated = json(builder.build());
        Assert.assertEquals(before, json(first));
        Assert.assertEquals("v2", updated.path("source").asText());
        Assert.assertEquals(0.3, updated.path("alpha").asDouble(), 0.0);
        Assert.assertEquals(List.of("first", "second"), stepLabels(updated));
        Assert.assertEquals("added", updated.path("steps").path(0).path("labels").path(1).asText());
        Assert.assertEquals(5, updated.path("steps").path(0).path("top").asInt());
    }

    @Test
    public void testCountBuildSnapshots() {
        CountRequest.Builder builder = CountRequest.builder().source("v1");
        EdgeStep.Builder step = builder.steps().direction(Direction.OUT).labels("first");
        builder.steps().direction(Direction.IN).labels("second");
        CountRequest first = checkRepeatedBuild(builder::build);
        JsonNode before = json(first);
        Assert.assertEquals(List.of("first", "second"), stepLabels(before));

        step.properties("weight", 7);
        builder.source("v2").dedupSize(20);
        JsonNode updated = json(builder.build());
        Assert.assertEquals(before, json(first));
        Assert.assertEquals("v2", updated.path("source").asText());
        Assert.assertEquals(20, updated.path("dedup_size").asInt());
        Assert.assertEquals(7, updated.path("steps").path(0).path("properties").path("weight").asInt());

        first.containsTraversed = true;
        Assert.assertTrue(json(first).path("contains_traversed").asBoolean());
        Assert.assertFalse(json(builder.build()).path("contains_traversed").asBoolean());
    }

    @Test
    public void testCountBuildRetryDoesNotDuplicateEarlierSteps() {
        CountRequest.Builder builder = CountRequest.builder().source("v1");
        builder.steps().labels("first");
        CountRequest first = builder.build();
        JsonNode before = json(first);

        EdgeStep.Builder second = builder.steps().labels("second").degree(6).skipDegree(8).degree(10);
        Assert.assertThrows(IllegalArgumentException.class, builder::build);
        Assert.assertEquals(before, json(first));

        second.degree(6);
        JsonNode retry = json(checkRepeatedBuild(builder::build));
        Assert.assertEquals(List.of("first", "second"), stepLabels(retry));
        Assert.assertEquals(before, json(first));
    }

    @Test
    public void testCustomizedPathsBuildSnapshots() {
        CustomizedPathsRequest.Builder builder = CustomizedPathsRequest.builder();
        builder.sources().ids("v1").property("city", "London");
        List<String> tags = new ArrayList<>(List.of("original"));
        Map<String, Object> properties = new LinkedHashMap<>();
        properties.put("tags", tags);
        CustomizedPathsRequest.Step.Builder step = builder.steps().labels("first")
                                                          .properties(properties).degree(137).skipDegree(150);
        builder.steps().labels("second").sample(3);
        CustomizedPathsRequest first = checkRepeatedBuild(builder::build);
        JsonNode before = json(first);
        Assert.assertEquals(List.of("first", "second"), stepLabels(before));
        Assert.assertEquals(150, before.path("steps").path(0).path("skip_degree").asInt());

        builder.sources().ids("v2").property("city", "Paris");
        step.properties("weight", 7).labels("added").skipDegree(175);
        properties.put("active", true);
        CustomizedPathsRequest next = builder.build();
        JsonNode updated = json(next);
        Assert.assertEquals(before, json(first));
        Assert.assertEquals(2, updated.path("sources").path("ids").size());
        Assert.assertEquals("Paris", updated.path("sources").path("properties").path("city").asText());
        Assert.assertEquals(175, updated.path("steps").path(0).path("skip_degree").asInt());
        Assert.assertTrue(updated.path("steps").path(0).path("properties").path("active").asBoolean());
        Assert.assertEquals(7, updated.path("steps").path(0).path("properties").path("weight").asInt());

        tags.add("shared business value");
        for (CustomizedPathsRequest request : List.of(first, next)) {
            JsonNode value = json(request).path("steps").path(0).path("properties").path("tags");
            Assert.assertEquals("shared business value", value.path(1).asText());
        }
    }

    @Test
    public void testCrosspointsBuildSnapshots() {
        CrosspointsRequest.Builder builder = CrosspointsRequest.builder();
        builder.sources().ids("v1");
        CrosspointsRequest.PathPattern.Builder path = builder.pathPatterns();
        List<String> labels = new ArrayList<>(List.of("first"));
        CrosspointsRequest.Step.Builder step = path.steps().labels(labels);
        path.steps().labels("second").properties((Map<String, Object>) null);
        builder.pathPatterns().steps().labels("third");
        CrosspointsRequest first = checkRepeatedBuild(builder::build);
        JsonNode before = json(first);
        JsonNode paths = before.path("path_patterns");
        Assert.assertEquals(2, paths.size());
        Assert.assertEquals(List.of("first", "second"), stepLabels(paths.path(0)));
        Assert.assertEquals(List.of("third"), stepLabels(paths.path(1)));
        Assert.assertTrue(paths.path(0).path("steps").path(1).path("properties").isNull());

        labels.add("added");
        step.properties("weight", 7);
        path.steps().labels("fourth");
        builder.sources().ids("v2");
        JsonNode updated = json(builder.build());
        Assert.assertEquals(before, json(first));
        Assert.assertEquals(2, updated.path("sources").path("ids").size());
        JsonNode updatedPath = updated.path("path_patterns").path(0);
        Assert.assertEquals(List.of("first", "second", "fourth"), stepLabels(updatedPath));
        Assert.assertEquals("added", updatedPath.path("steps").path(0).path("labels").path(1).asText());
        Assert.assertEquals(7, updatedPath.path("steps").path(0).path("properties").path("weight").asInt());
    }

    @Test
    public void testTemplatePathsBuildSnapshots() {
        TemplatePathsRequest.Builder builder = TemplatePathsRequest.builder();
        builder.sources().ids("source");
        builder.targets().ids("target").properties(null);
        RepeatEdgeStep.Builder step = builder.steps().labels("first").maxTimes(2);
        builder.steps().labels("second");
        TemplatePathsRequest first = checkRepeatedBuild(builder::build);
        JsonNode before = json(first);
        Assert.assertEquals(List.of("first", "second"), stepLabels(before));
        Assert.assertTrue(before.path("targets").path("properties").isNull());

        builder.targets().ids("another-target");
        step.labels("added").maxTimes(3);
        TemplatePathsRequest next = builder.build();
        JsonNode updated = json(next);
        Assert.assertEquals(before, json(first));
        Assert.assertEquals(2, updated.path("targets").path("ids").size());
        Assert.assertEquals("added", updated.path("steps").path(0).path("labels").path(1).asText());
        Assert.assertEquals(3, updated.path("steps").path(0).path("max_times").asInt());

        first.withVertex = true;
        first.steps.get(0).maxTimes = 4;
        first.steps.remove(1);
        JsonNode changedFirst = json(first);
        Assert.assertTrue(changedFirst.path("with_vertex").asBoolean());
        Assert.assertEquals(List.of("first"), stepLabels(changedFirst));
        Assert.assertEquals(4, changedFirst.path("steps").path(0).path("max_times").asInt());
        Assert.assertEquals(updated, json(next));
        Assert.assertEquals(updated, json(builder.build()));
    }

    @Test
    public void testStandaloneBuildersKeepTheirLiveValues() {
        EdgeStep.Builder edgeBuilder = EdgeStep.builder().labels("before");
        EdgeStep edge = edgeBuilder.build();
        edgeBuilder.labels("after");
        Assert.assertSame(edge, edgeBuilder.build());
        Assert.assertEquals("after", json(edge).path("labels").path(1).asText());

        RepeatEdgeStep.Builder repeatBuilder = RepeatEdgeStep.repeatStepBuilder().maxTimes(2);
        RepeatEdgeStep repeat = repeatBuilder.build();
        repeat.maxTimes = 4;
        Assert.assertSame(repeat, repeatBuilder.build());
        Assert.assertEquals(4, json(repeatBuilder.build()).path("max_times").asInt());

        SameNeighborsBatchRequest.Builder neighbors = SameNeighborsBatchRequest.builder().vertex("v1", "v2");
        SameNeighborsBatchRequest request = neighbors.build();
        neighbors.direction(Direction.OUT);
        Assert.assertSame(request, neighbors.build());
        Assert.assertEquals(Direction.OUT.toString(), json(request).path("direction").asText());
        Assert.assertEquals(1, json(request).path("vertex_list").size());
    }

    private static <T> T checkRepeatedBuild(Supplier<T> build) {
        T first = build.get();
        JsonNode before = json(first);
        T repeated = build.get();
        Assert.assertEquals(before, json(first));
        Assert.assertEquals(before, json(repeated));
        Assert.assertNotSame(first, repeated);
        return first;
    }

    private static List<String> stepLabels(JsonNode value) {
        List<String> labels = new ArrayList<>();
        value.path("steps").forEach(step -> labels.add(step.path("labels").path(0).asText()));
        return labels;
    }

    private static JsonNode json(Object value) {
        return JsonUtil.fromJson(JsonUtil.toJson(value), JsonNode.class);
    }
}
