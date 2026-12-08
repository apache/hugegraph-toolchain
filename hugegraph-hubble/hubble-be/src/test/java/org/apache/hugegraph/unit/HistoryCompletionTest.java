/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership. The ASF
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

import java.net.http.HttpTimeoutException;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.controller.query.CypherController;
import org.apache.hugegraph.controller.saas.SaasGraphViewController;
import org.apache.hugegraph.controller.saas.SaasGraphViewController.GraphViewQuery;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.TraverserManager;
import org.apache.hugegraph.entity.algorithm.ShortestPathEntity;
import org.apache.hugegraph.entity.enums.ExecuteStatus;
import org.apache.hugegraph.entity.query.ExecuteHistory;
import org.apache.hugegraph.entity.query.GremlinQuery;
import org.apache.hugegraph.entity.query.GremlinResult;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.mapper.query.ExecuteHistoryMapper;
import org.apache.hugegraph.service.algorithm.OltpAlgoService;
import org.apache.hugegraph.service.graphs.GraphsService;
import org.apache.hugegraph.service.query.ExecuteHistoryService;
import org.apache.hugegraph.service.query.QueryService;
import org.apache.hugegraph.structure.constant.Direction;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Path;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.traverser.PathOfVertices;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Before;
import org.junit.Test;
import org.mockito.ArgumentCaptor;
import org.mockito.Mockito;
import org.springframework.aop.framework.ProxyFactory;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.TransactionStatus;
import org.springframework.transaction.TransactionSystemException;
import org.springframework.transaction.annotation.AnnotationTransactionAttributeSource;
import org.springframework.transaction.interceptor.TransactionInterceptor;

public class HistoryCompletionTest {

    private static final long TASK_ID = 4_294_967_295L;
    private static final String SPACE = "DEFAULT";
    private static final String GRAPH = "hugegraph";
    private static final String CYPHER = "MATCH (n) RETURN n";
    private static final GraphViewQuery SAAS_QUERY = GraphViewQuery.builder()
                                                                 .gremlin("g.V().count()")
                                                                 .userName("fixture")
                                                                 .build();

    private final HugeClient client = Mockito.mock(HugeClient.class);
    private final QueryService queries = Mockito.mock(QueryService.class);
    private final ExecuteHistoryMapper mapper = Mockito.mock(ExecuteHistoryMapper.class);
    private final ExecuteHistoryService history = new ExecuteHistoryService();

    @Before
    public void setUp() {
        ReflectionTestUtils.setField(this.history, "mapper", this.mapper);
        Mockito.when(this.mapper.insert(Mockito.any(ExecuteHistory.class))).thenAnswer(call -> {
            ExecuteHistory row = call.getArgument(0);
            row.setId(41);
            return 1;
        });
        Mockito.when(this.mapper.updateById(Mockito.any(ExecuteHistory.class))).thenReturn(0);
        Mockito.when(this.client.supportsCypher()).thenReturn(true);
        Mockito.when(this.client.getGraphSpaceName()).thenReturn(SPACE);
        Mockito.when(this.client.getGraphName()).thenReturn(GRAPH);
    }

    @Test
    public void testSaasSyncResultSurvivesFinalCommitFailure() {
        PlatformTransactionManager transactionManager = Mockito.mock(PlatformTransactionManager.class);
        TransactionStatus transaction = Mockito.mock(TransactionStatus.class);
        Mockito.when(transactionManager.getTransaction(Mockito.any())).thenReturn(transaction);
        Mockito.doNothing().doThrow(new TransactionSystemException("fixture commit failure"))
               .when(transactionManager).commit(transaction);
        Mockito.when(this.mapper.updateById(Mockito.any(ExecuteHistory.class))).thenReturn(1);

        ProxyFactory proxy = new ProxyFactory(this.history);
        proxy.setProxyTargetClass(true);
        TransactionInterceptor interceptor = new TransactionInterceptor();
        interceptor.setTransactionManager(transactionManager);
        interceptor.setTransactionAttributeSource(new AnnotationTransactionAttributeSource());
        proxy.addAdvice(interceptor);
        GremlinResult expected = GremlinResult.builder().type(GremlinResult.Type.GENERAL).build();
        Mockito.when(this.queries.executeGremlinQuery(Mockito.eq(this.client), Mockito.any())).thenReturn(expected);

        SaasGraphViewController controller = this.saas((ExecuteHistoryService) proxy.getProxy());
        Assert.assertSame(expected, controller.execute(SPACE, GRAPH, SAAS_QUERY));
        Assert.assertEquals(ExecuteStatus.SUCCESS, this.finalHistory().getStatus());
        Mockito.verify(transactionManager, Mockito.times(2)).commit(transaction);
    }

    @Test
    public void testSaasAsyncReturnsTaskIdWhenFinalRowIsMissing() {
        Mockito.when(this.queries.executeGremlinAsyncTask(Mockito.eq(this.client), Mockito.any())).thenReturn(TASK_ID);

        Assert.assertEquals(Map.of("task_id", TASK_ID, "execute_status", ExecuteStatus.ASYNC_TASK_SUCCESS),
                            this.saas(this.history).executeAsyncTask(SPACE, GRAPH, SAAS_QUERY));
        Assert.assertEquals(Long.valueOf(TASK_ID), this.finalHistory().getAsyncId());
    }

    @Test
    public void testCypherPostReturnsItsResultWhenFinalRowIsMissing() {
        GremlinResult expected = GremlinResult.builder().type(GremlinResult.Type.GENERAL).build();
        Mockito.when(this.queries.executeCypherQuery(this.client, CYPHER, true)).thenReturn(expected);
        GremlinQuery query = new GremlinQuery(CYPHER);
        query.setPreview(true);

        Assert.assertSame(expected, this.cypher().execute(SPACE, GRAPH, query));
        Assert.assertEquals(ExecuteStatus.SUCCESS, this.finalHistory().getStatus());
    }

    @Test
    public void testCypherAsyncReturnsTaskIdWhenFinalRowIsMissing() {
        Mockito.when(this.queries.executeCypherAsyncTask(this.client, CYPHER)).thenReturn(TASK_ID);

        Assert.assertEquals(Map.of("task_id", TASK_ID, "execute_status", ExecuteStatus.ASYNC_TASK_SUCCESS),
                            this.cypher().executeAsyncTask(SPACE, GRAPH, new GremlinQuery(CYPHER)));
        Assert.assertEquals(Long.valueOf(TASK_ID), this.finalHistory().getAsyncId());
    }

    @Test
    public void testCypherAsyncKeepsTimeoutClassificationWhenFinalRowIsMissing() {
        RuntimeException original = new IllegalStateException(new HttpTimeoutException("fixture timeout"));
        Mockito.when(this.queries.executeCypherAsyncTask(this.client, CYPHER)).thenThrow(original);

        ExternalException failure = (ExternalException) Assert.assertThrows(ExternalException.class,
                () -> this.cypher().executeAsyncTask(SPACE, GRAPH, new GremlinQuery(CYPHER)));
        Assert.assertEquals(504, failure.status());
        Assert.assertSame(original, failure.getCause());
        Assert.assertEquals(ExecuteStatus.ASYNC_TASK_FAILED, this.finalHistory().getStatus());
    }

    @Test
    public void testOltpReturnsShortestPathWhenFinalRowIsMissing() {
        OltpAlgoService service = new OltpAlgoService();
        ReflectionTestUtils.setField(service, "historyService", this.history);
        TraverserManager traverser = Mockito.mock(TraverserManager.class);
        Mockito.when(this.client.traverser()).thenReturn(traverser);
        ShortestPathEntity query = new ShortestPathEntity();
        query.setSource("start");
        query.setTarget("end");
        query.setDirection(Direction.OUT);
        PathOfVertices path = Mockito.mock(PathOfVertices.class);
        Vertex start = new Vertex("person");
        start.id("start");
        Vertex end = new Vertex("person");
        end.id("end");
        Edge edge = new Edge("knows");
        edge.id("fixture-edge");
        edge.sourceId(start.id());
        edge.targetId(end.id());
        Mockito.when(path.getPath()).thenReturn(new Path(List.of(start, edge, end)));
        Mockito.when(traverser.shortestPath(
                query.getSource(), query.getTarget(), query.getDirection(), query.getLabel(),
                query.getMaxDepth(), query.getMaxDegree(), query.getSkipDegree(), query.getCapacity()))
               .thenReturn(path);

        GremlinResult result = service.shortestPath(this.client, query);
        Assert.assertEquals(2, result.getGraphView().getVertices().size());
        Assert.assertEquals(1, result.getGraphView().getEdges().size());
        Assert.assertEquals(ExecuteStatus.SUCCESS, this.finalHistory().getStatus());
    }

    @Test
    public void testStatisticsQueuesBothTaskIdsWhenFinalRowsAreMissing() {
        GraphsService service = new GraphsService();
        ReflectionTestUtils.setField(service, "historyService", this.history);
        ReflectionTestUtils.setField(service, "queryService", this.queries);
        RestClient pd = Mockito.mock(RestClient.class, Mockito.RETURNS_DEEP_STUBS);
        Mockito.when(pd.get("v1/graph/DEFAULT/hugegraph/g").readObject(Map.class))
               .thenReturn(Map.of("data", Map.of("dataSize", 2_097_153)));
        Mockito.when(this.queries.executeGremlinAsyncTask(Mockito.eq(this.client), Mockito.any(GremlinQuery.class)))
               .thenReturn(TASK_ID, TASK_ID + 1);

        service.postStatistics(pd, this.client, SPACE, GRAPH);

        var history = ArgumentCaptor.forClass(ExecuteHistory.class);
        Mockito.verify(this.mapper, Mockito.times(2)).updateById(history.capture());
        Assert.assertEquals(List.of(TASK_ID, TASK_ID + 1),
                            history.getAllValues().stream().map(ExecuteHistory::getAsyncId).toList());
        var statistics = (Map<?, ?>) ReflectionTestUtils.getField(service, "graphStatistics");
        var graph = (Map<?, ?>) statistics.get(GraphsService.getStatisticsKey(SPACE, GRAPH));
        Assert.assertTrue(graph.containsValue(List.of(TASK_ID + "-" + (TASK_ID + 1))));
    }

    @Test
    public void testFailedInitialInsertPreventsSaasAndCypherExecution() {
        Mockito.when(this.mapper.insert(Mockito.any(ExecuteHistory.class))).thenReturn(0);

        Assert.assertThrows(InternalException.class, () -> this.saas(this.history).execute(SPACE, GRAPH, SAAS_QUERY));
        Assert.assertThrows(InternalException.class, () -> this.saas(this.history).executeAsyncTask(
                SPACE, GRAPH, SAAS_QUERY));
        Assert.assertThrows(InternalException.class, () -> this.cypher().execute(SPACE, GRAPH, CYPHER, false));
        Assert.assertThrows(InternalException.class, () -> this.cypher().executeAsyncTask(
                SPACE, GRAPH, new GremlinQuery(CYPHER)));
        Mockito.verifyNoInteractions(this.queries);
        Mockito.verify(this.mapper, Mockito.never()).updateById(Mockito.any(ExecuteHistory.class));
    }

    private SaasGraphViewController saas(ExecuteHistoryService service) {
        SaasGraphViewController controller = new SaasGraphViewController() {
            @Override
            protected HugeClient authGremlinClient(String graphSpace, String graph) {
                return HistoryCompletionTest.this.client;
            }
        };
        ReflectionTestUtils.setField(controller, "historyService", service);
        ReflectionTestUtils.setField(controller, "queryService", this.queries);
        return controller;
    }

    private CypherController cypher() {
        CypherController controller = new CypherController() {
            @Override
            protected HugeClient authGremlinClient(String graphSpace, String graph) {
                return HistoryCompletionTest.this.client;
            }
        };
        ReflectionTestUtils.setField(controller, "historyService", this.history);
        ReflectionTestUtils.setField(controller, "queryService", this.queries);
        return controller;
    }

    private ExecuteHistory finalHistory() {
        var saved = ArgumentCaptor.forClass(ExecuteHistory.class);
        Mockito.verify(this.mapper).updateById(saved.capture());
        return saved.getValue();
    }
}
