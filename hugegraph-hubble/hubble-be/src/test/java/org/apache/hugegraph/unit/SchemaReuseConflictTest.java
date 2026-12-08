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

import java.util.List;
import java.util.Set;
import java.util.concurrent.atomic.AtomicBoolean;

import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.schema.EdgeLabelController;
import org.apache.hugegraph.controller.schema.VertexLabelController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.schema.ConflictCheckEntity;
import org.apache.hugegraph.entity.schema.ConflictDetail;
import org.apache.hugegraph.entity.schema.ConflictStatus;
import org.apache.hugegraph.entity.schema.EdgeLabelEntity;
import org.apache.hugegraph.entity.schema.Property;
import org.apache.hugegraph.entity.schema.PropertyIndex;
import org.apache.hugegraph.entity.schema.PropertyKeyEntity;
import org.apache.hugegraph.entity.schema.SchemaEntity;
import org.apache.hugegraph.entity.schema.SchemaType;
import org.apache.hugegraph.entity.schema.VertexLabelEntity;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.handler.CustomInterceptor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.HugeClientPoolService;
import org.apache.hugegraph.service.auth.AuthModeService;
import org.apache.hugegraph.service.schema.EdgeLabelService;
import org.apache.hugegraph.service.schema.PropertyIndexService;
import org.apache.hugegraph.service.schema.PropertyKeyService;
import org.apache.hugegraph.service.schema.VertexLabelService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.apache.hugegraph.structure.constant.Cardinality;
import org.apache.hugegraph.structure.constant.DataType;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.constant.IndexType;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.mock.web.MockHttpServletRequest;
import org.springframework.mock.web.MockHttpServletResponse;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.web.context.request.RequestContextHolder;
import org.springframework.web.context.request.ServletRequestAttributes;

public class SchemaReuseConflictTest {

    private static final String SPACE = "fixture_target_space";
    private static final String GRAPH = "fixture_target_graph";
    private static final String TOKEN = "fixture-token";

    @After
    public void clearRequest() {
        RequestContextHolder.resetRequestAttributes();
    }

    @Test
    public void vertexReuseReadsSourceDependenciesAndChecksTheTargetGraph() {
        Fixture fixture = new Fixture(new String(SPACE), "fixture_source_graph", false);
        ConflictCheckEntity entity = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();

        ConflictDetail detail = fixture.vertexController.checkConflicts(
                SPACE, GRAPH, fixture.sourceSpace, fixture.sourceGraph, entity);

        Assert.assertEquals(List.of(fixture.sourceProperty), entity.getPkEntities());
        Assert.assertEquals(ConflictStatus.DUPNAME, detail.getVlConflicts().get(0).getStatus());
        Mockito.verify(fixture.pool).createAuthClient(fixture.sourceSpace, fixture.sourceGraph, TOKEN);
        Mockito.verify(fixture.spaces).requireAccessibleSpace(fixture.target, SPACE);
        Mockito.verify(fixture.spaces).requireAccessibleSpace(fixture.source, fixture.sourceSpace);
        fixture.verifyClientsReleasedByOwners();
    }

    @Test
    public void edgeReuseUsesIndependentClientsForTheSameGraphNameAcrossSpaces() {
        Fixture fixture = new Fixture("fixture_source_space", new String(GRAPH), true);
        ConflictCheckEntity entity = ConflictCheckEntity.builder()
                                   .elEntities(List.of(fixture.sourceEdge))
                                   .build();

        ConflictDetail detail = fixture.edgeController.checkConflict(
                SPACE, GRAPH, fixture.sourceSpace, fixture.sourceGraph, entity);

        Assert.assertEquals(List.of(fixture.sourceVertex), entity.getVlEntities());
        Assert.assertEquals(List.of(fixture.sourceProperty), entity.getPkEntities());
        Assert.assertEquals(ConflictStatus.DUPNAME, detail.getElConflicts().get(0).getStatus());
        Mockito.verify(fixture.pool).createUnauthClient(fixture.sourceSpace, fixture.sourceGraph);
        Mockito.verify(fixture.spaces).requirePublicSpace(fixture.target, SPACE);
        Mockito.verify(fixture.spaces).requirePublicSpace(fixture.source, fixture.sourceSpace);
        fixture.verifyClientsReleasedByOwners();
    }

    @Test
    public void rejectsReuseOfTheSameScopeByValueBeforeReadingSchema() {
        Fixture fixture = new Fixture(new String(SPACE), new String(GRAPH), false);
        ConflictCheckEntity vertex = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();
        ConflictCheckEntity edge = ConflictCheckEntity.builder()
                                 .elEntities(List.of(fixture.sourceEdge))
                                 .build();

        Assert.assertThrows(ExternalException.class, () ->
                fixture.vertexController.checkConflicts(
                        SPACE, GRAPH, fixture.sourceSpace, fixture.sourceGraph, vertex));
        Assert.assertThrows(ExternalException.class, () ->
                fixture.edgeController.checkConflict(SPACE, GRAPH, fixture.sourceSpace, fixture.sourceGraph, edge));
        Mockito.verifyNoInteractions(fixture.pool, fixture.spaces);
    }

    @Test
    public void directReuseRejectsEmptySpaceAliasForTheSameGraph() {
        Fixture fixture = new Fixture("", GRAPH, false);
        fixture.useDirectConnection();
        ConflictCheckEntity vertex = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();
        ConflictCheckEntity edge = ConflictCheckEntity.builder()
                                 .elEntities(List.of(fixture.sourceEdge))
                                 .build();

        Assert.assertThrows(ExternalException.class, () ->
                fixture.vertexController.checkConflicts("DEFAULT", GRAPH, "", GRAPH, vertex));
        Assert.assertThrows(ExternalException.class, () ->
                fixture.edgeController.checkConflict("DEFAULT", GRAPH, "", GRAPH, edge));
        Mockito.verifyNoInteractions(fixture.pool, fixture.spaces);
    }

    @Test
    public void directReuseKeepsEmptySpaceForADifferentSourceGraph() {
        Fixture fixture = new Fixture("", "fixture_source_graph", false);
        fixture.useDirectConnection();
        ConflictCheckEntity entity = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();

        ConflictDetail detail = fixture.vertexController.checkConflicts(
                "DEFAULT", GRAPH, "", fixture.sourceGraph, entity);

        Assert.assertEquals(ConflictStatus.DUPNAME, detail.getVlConflicts().get(0).getStatus());
        Mockito.verify(fixture.pool).createAuthClient("", fixture.sourceGraph, TOKEN);
        Mockito.verifyNoInteractions(fixture.spaces);
        fixture.verifyClientsReleasedByOwners();
    }

    @Test
    public void pdReuseRejectsMissingSourceSpaceBeforeConnecting() {
        Fixture fixture = new Fixture("", "fixture_source_graph", false);
        ConflictCheckEntity vertex = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();
        ConflictCheckEntity edge = ConflictCheckEntity.builder()
                                 .elEntities(List.of(fixture.sourceEdge))
                                 .build();

        Assert.assertThrows(ExternalException.class, () ->
                fixture.vertexController.checkConflicts(SPACE, GRAPH, "", fixture.sourceGraph, vertex));
        Assert.assertThrows(ExternalException.class, () ->
                fixture.edgeController.checkConflict(SPACE, GRAPH, " ", fixture.sourceGraph, edge));
        Mockito.verifyNoInteractions(fixture.pool, fixture.spaces);
    }

    @Test
    public void reuseRejectsMissingSourceGraphBeforeConnecting() {
        Fixture fixture = new Fixture("", "", false);
        fixture.useDirectConnection();
        ConflictCheckEntity vertex = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();
        ConflictCheckEntity edge = ConflictCheckEntity.builder()
                                 .elEntities(List.of(fixture.sourceEdge))
                                 .build();

        Assert.assertThrows(ExternalException.class, () ->
                fixture.vertexController.checkConflicts("DEFAULT", GRAPH, "", "", vertex));
        Assert.assertThrows(ExternalException.class, () ->
                fixture.edgeController.checkConflict("DEFAULT", GRAPH, "", " ", edge));
        Mockito.verifyNoInteractions(fixture.pool, fixture.spaces);
    }

    @Test
    public void aFailedSourceReadClosesTheSourceAndPreservesTheRequestClient() {
        Fixture fixture = new Fixture("fixture_source_space", "fixture_source_graph", false);
        ConflictCheckEntity entity = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();
        ExternalException failure = new ExternalException("fixture schema read failed");
        Mockito.when(fixture.properties.list(Set.of("first", "second"), fixture.source, false))
               .thenThrow(failure);

        Assert.assertSame(failure, Assert.assertThrows(ExternalException.class, () ->
                fixture.vertexController.checkConflicts(
                        SPACE, GRAPH, fixture.sourceSpace, fixture.sourceGraph, entity)));
        fixture.verifyClientsReleasedByOwners();
    }

    @Test
    public void sourceAuthorizationFailureClosesTheSourceBeforeSchemaRead() {
        Fixture fixture = new Fixture("fixture_source_space", "fixture_source_graph", false);
        ConflictCheckEntity entity = ConflictCheckEntity.builder()
                                   .vlEntities(List.of(fixture.sourceVertex))
                                   .build();
        ExternalException failure = new ExternalException("fixture source read rejected");
        Mockito.when(fixture.spaces.requireAccessibleSpace(fixture.source, fixture.sourceSpace))
               .thenThrow(failure);

        Assert.assertSame(failure, Assert.assertThrows(ExternalException.class, () ->
                fixture.vertexController.checkConflicts(
                        SPACE, GRAPH, fixture.sourceSpace, fixture.sourceGraph, entity)));
        Mockito.verifyNoInteractions(fixture.properties);
        fixture.verifyClientsReleasedByOwners();
    }

    @Test
    public void orderedVertexPrimaryKeysMustMatch() {
        List<String> fields = List.of("first", "second");
        Assert.assertEquals(ConflictStatus.EXISTED, SchemaEntity.compare(vertex(fields), vertex(fields)));
        Assert.assertEquals(ConflictStatus.DUPNAME,
                            SchemaEntity.compare(vertex(fields), vertex(List.of("second", "first"))));
    }

    @Test
    public void orderedEdgeSortKeysMustMatch() {
        List<String> fields = List.of("first", "second");
        Assert.assertEquals(ConflictStatus.EXISTED, SchemaEntity.compare(edge(fields), edge(fields)));
        Assert.assertEquals(ConflictStatus.DUPNAME,
                            SchemaEntity.compare(edge(fields), edge(List.of("second", "first"))));
    }

    @Test
    public void orderedIndexFieldsMustMatch() {
        PropertyIndex index = index("by_fields", SchemaType.VERTEX_LABEL, List.of("first", "second"));
        PropertyIndex reverse = index("by_fields", SchemaType.VERTEX_LABEL, List.of("second", "first"));
        Assert.assertEquals(ConflictStatus.DUPNAME, SchemaEntity.compare(index, reverse));
    }

    @Test
    public void propertyIndexOwnerTypeMustMatch() {
        List<String> fields = List.of("first", "second");
        PropertyIndex vertex = index("by_fields", SchemaType.VERTEX_LABEL, fields);
        PropertyIndex edge = index("by_fields", SchemaType.EDGE_LABEL, fields);
        Assert.assertEquals(ConflictStatus.DUPNAME, SchemaEntity.compare(vertex, edge));
    }

    @Test
    public void equivalentIndexesCanAppearInAnyOrder() {
        List<String> fields = List.of("first", "second");
        PropertyIndex vertex = index("by_fields", SchemaType.VERTEX_LABEL, fields);
        PropertyIndex equivalent = index("by_fields", SchemaType.VERTEX_LABEL, fields);
        PropertyIndex extra = index("by_first", SchemaType.VERTEX_LABEL, List.of("first"));
        Assert.assertEquals(ConflictStatus.EXISTED, SchemaEntity.compare(vertex, equivalent));

        VertexLabelEntity left = vertex(fields);
        VertexLabelEntity right = vertex(fields);
        left.setPropertyIndexes(List.of(vertex, extra));
        right.setPropertyIndexes(List.of(extra, equivalent));
        Assert.assertEquals(ConflictStatus.EXISTED, SchemaEntity.compare(left, right));
    }

    private static VertexLabelEntity vertex(List<String> keys) {
        return VertexLabelEntity.builder()
                                .name("fixture_label")
                                .idStrategy(IdStrategy.PRIMARY_KEY)
                                .primaryKeys(keys)
                                .properties(Set.of(Property.builder().name("first").build(),
                                                   Property.builder().name("second").build()))
                                .build();
    }

    private static EdgeLabelEntity edge(List<String> keys) {
        return EdgeLabelEntity.builder()
                              .name("fixture_edge")
                              .edgeLabelType("NORMAL")
                              .sourceLabel("fixture_label")
                              .targetLabel("fixture_label")
                              .linkMultiTimes(true)
                              .sortKeys(keys)
                              .build();
    }

    private static PropertyIndex index(String name, SchemaType ownerType, List<String> fields) {
        return PropertyIndex.builder().name(name).owner("fixture_label").ownerType(ownerType)
                            .type(IndexType.SECONDARY).fields(fields).build();
    }

    private static class Fixture {
        private final String sourceSpace;
        private final String sourceGraph;
        private final MockHttpServletRequest request = new MockHttpServletRequest();
        private final HugeClient target = Mockito.mock(HugeClient.class);
        private final HugeClient source = Mockito.mock(HugeClient.class);
        private final HugeClientPoolService pool = Mockito.mock(HugeClientPoolService.class);
        private final HugeConfig config = Mockito.mock(HugeConfig.class);
        private final GraphSpaceService spaces = Mockito.mock(GraphSpaceService.class);
        private final PropertyKeyService properties = Mockito.mock(PropertyKeyService.class);
        private final PropertyIndexService indexes = Mockito.mock(PropertyIndexService.class);
        private final VertexLabelService vertices = Mockito.spy(new VertexLabelService());
        private final EdgeLabelService edges = Mockito.spy(new EdgeLabelService());
        private final VertexLabelController vertexController = new VertexLabelController();
        private final EdgeLabelController edgeController = new EdgeLabelController();
        private final VertexLabelEntity sourceVertex = vertex(List.of("first", "second"));
        private final EdgeLabelEntity sourceEdge = edge(List.of("first", "second"));
        private final PropertyKeyEntity sourceProperty = PropertyKeyEntity.builder()
                .name("first").dataType(DataType.TEXT).cardinality(Cardinality.SINGLE).build();

        Fixture(String sourceSpace, String sourceGraph, boolean anonymous) {
            this.sourceSpace = sourceSpace;
            this.sourceGraph = sourceGraph;
            this.request.setAttribute("hugeClient", this.target);
            this.request.getSession().setAttribute(Constant.TOKEN_KEY, TOKEN);
            RequestContextHolder.setRequestAttributes(new ServletRequestAttributes(this.request));

            Mockito.when(this.config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
            AuthModeService mode = Mockito.mock(AuthModeService.class);
            Mockito.when(mode.anonymous()).thenReturn(anonymous);
            Mockito.when(this.pool.createAuthClient(sourceSpace, sourceGraph, TOKEN)).thenReturn(this.source);
            Mockito.when(this.pool.createUnauthClient(sourceSpace, sourceGraph)).thenReturn(this.source);

            for (Object controller : List.of(this.vertexController, this.edgeController)) {
                ReflectionTestUtils.setField(controller, "config", this.config);
                ReflectionTestUtils.setField(controller, "authMode", mode);
                ReflectionTestUtils.setField(controller, "hugeClientPoolService", this.pool);
                ReflectionTestUtils.setField(controller, "graphSpaceAccessService", this.spaces);
                ReflectionTestUtils.setField(controller, "pkService", this.properties);
                ReflectionTestUtils.setField(controller, "piService", this.indexes);
                ReflectionTestUtils.setField(controller, "vlService", this.vertices);
            }
            ReflectionTestUtils.setField(this.edgeController, "elService", this.edges);
            ReflectionTestUtils.setField(this.edges, "vlService", this.vertices);
            for (Object service : List.of(this.vertices, this.edges)) {
                ReflectionTestUtils.setField(service, "pkService", this.properties);
                ReflectionTestUtils.setField(service, "piService", this.indexes);
            }

            // The production client mutates its graph managers on assignGraph.
            // Give the request client different read data after such an assignment.
            AtomicBoolean rebound = new AtomicBoolean();
            Mockito.when(this.target.assignGraph(Mockito.anyString(), Mockito.anyString())).thenAnswer(call -> {
                rebound.set(sourceSpace.equals(call.getArgument(0)) && sourceGraph.equals(call.getArgument(1)));
                return this.target;
            });
            VertexLabelEntity targetVertex = vertex(List.of("first", "second"));
            if (!anonymous) {
                targetVertex.setIdStrategy(IdStrategy.CUSTOMIZE_STRING);
            }
            EdgeLabelEntity targetEdge = edge(List.of("first", "second"));
            targetEdge.setLinkMultiTimes(false);
            Mockito.doAnswer(ignored -> List.of(rebound.get() ? this.sourceVertex : targetVertex))
                   .when(this.vertices).list(this.target);
            Mockito.doAnswer(ignored -> List.of(rebound.get() ? this.sourceEdge : targetEdge))
                   .when(this.edges).list(this.target);
            Mockito.doReturn(List.of(this.sourceVertex))
                   .when(this.vertices).list(Set.of("fixture_label"), this.source, false);
            Mockito.doReturn(List.of(this.sourceVertex))
                   .when(this.vertices).list(Set.of("fixture_label"), this.target, false);
            Mockito.when(this.properties.list(Set.of("first", "second"), this.source, false))
                   .thenReturn(List.of(this.sourceProperty));
            Mockito.when(this.properties.list(Set.of("first", "second"), this.target, false))
                   .thenAnswer(ignored -> rebound.get() ? List.of(this.sourceProperty) : List.of());
        }

        void useDirectConnection() {
            Mockito.when(this.config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        }

        void verifyClientsReleasedByOwners() {
            Assert.assertSame(this.target, this.request.getAttribute("hugeClient"));
            Mockito.verify(this.source).close();
            Mockito.verify(this.target, Mockito.never()).close();
            Mockito.verify(this.target, Mockito.never()).assignGraph(this.sourceSpace, this.sourceGraph);
            new CustomInterceptor().afterCompletion(this.request, new MockHttpServletResponse(), null, null);
            Mockito.verify(this.target).close();
        }
    }
}
