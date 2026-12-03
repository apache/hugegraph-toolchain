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

import java.util.Map;

import org.apache.hugegraph.controller.query.GremlinQueryController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.enums.ExecuteStatus;
import org.apache.hugegraph.entity.query.ExecuteHistory;
import org.apache.hugegraph.entity.query.GremlinQuery;
import org.apache.hugegraph.entity.query.GremlinResult;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.mapper.query.ExecuteHistoryMapper;
import org.apache.hugegraph.service.query.ExecuteHistoryService;
import org.apache.hugegraph.service.query.QueryService;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;
import org.mockito.ArgumentCaptor;
import org.mockito.Mockito;
import org.slf4j.LoggerFactory;
import org.springframework.dao.DataAccessResourceFailureException;
import org.springframework.test.util.ReflectionTestUtils;

import ch.qos.logback.classic.Level;
import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.read.ListAppender;

public class GremlinHistoryFailureTest {

    @Test
    public void testGeneratedMutationIsRejectedBeforeExecutionAndHistory() {
        QueryService queryService = Mockito.mock(QueryService.class);
        ExecuteHistoryService historyService = Mockito.mock(ExecuteHistoryService.class);
        TestController controller = new TestController(Mockito.mock(HugeClient.class));
        ReflectionTestUtils.setField(controller, "queryService", queryService);
        ReflectionTestUtils.setField(controller, "historyService", historyService);

        Assert.assertThrows(ExternalException.class, () -> controller.gremlin(
                "DEFAULT", "hugegraph", new GremlinQuery("g.V().drop()", "Remove vertices", true)));
        Assert.assertThrows(ExternalException.class, () -> controller.gremlin(
                "DEFAULT", "hugegraph", new GremlinQuery("g.V().drop()", "", true)));
        Mockito.verifyNoInteractions(queryService, historyService);
    }

    @Test
    public void testGeneratedReadUsesExistingHistoryWithQuestion() {
        HugeClient client = Mockito.mock(HugeClient.class);
        QueryService queryService = Mockito.mock(QueryService.class);
        ExecuteHistoryService historyService = Mockito.mock(ExecuteHistoryService.class);
        TestController controller = new TestController(client);
        ReflectionTestUtils.setField(controller, "queryService", queryService);
        ReflectionTestUtils.setField(controller, "historyService", historyService);
        GremlinQuery query = new GremlinQuery("g.V().count()", "How many vertices?", true);

        controller.gremlin("DEFAULT", "hugegraph", query);

        Mockito.verify(queryService).executeGremlinQuery(client, query);
        ArgumentCaptor<ExecuteHistory> history = ArgumentCaptor.forClass(ExecuteHistory.class);
        Mockito.verify(historyService).save(history.capture());
        Assert.assertEquals("How many vertices?", history.getValue().getText());
        Assert.assertEquals("g.V().count()", history.getValue().getContent());
    }

    @Test
    public void testOrdinaryGremlinWithDescriptionStillAllowsMutationsWithoutReadOnlyMarker() {
        HugeClient client = Mockito.mock(HugeClient.class);
        QueryService queryService = Mockito.mock(QueryService.class);
        ExecuteHistoryService historyService = Mockito.mock(ExecuteHistoryService.class);
        TestController controller = new TestController(client);
        ReflectionTestUtils.setField(controller, "queryService", queryService);
        ReflectionTestUtils.setField(controller, "historyService", historyService);
        GremlinQuery query = new GremlinQuery("g.V().drop()", "Remove vertices manually");

        controller.gremlin("DEFAULT", "hugegraph", query);

        Mockito.verify(queryService).executeGremlinQuery(client, query);
        Mockito.verify(historyService).save(Mockito.any(ExecuteHistory.class));
    }

    @Test
    public void testSyncFailurePersistsOnlyControlledReasonCode() {
        HugeClient client = Mockito.mock(HugeClient.class);
        QueryService queryService = Mockito.mock(QueryService.class);
        ExecuteHistoryService historyService =
                Mockito.mock(ExecuteHistoryService.class);
        RuntimeException unsafe = new RuntimeException(
                "No signature of method: secret.Groovy.stack()");
        Mockito.when(queryService.executeGremlinQuery(
                     Mockito.eq(client), Mockito.any(GremlinQuery.class)))
               .thenThrow(unsafe);

        TestController controller = new TestController(client);
        ReflectionTestUtils.setField(controller, "queryService", queryService);
        ReflectionTestUtils.setField(controller, "historyService", historyService);

        Assert.assertThrows(RuntimeException.class,
                            () -> controller.gremlin("DEFAULT", "hugegraph",
                                                     new GremlinQuery("g.bad()")));

        ArgumentCaptor<ExecuteHistory> saved =
                ArgumentCaptor.forClass(ExecuteHistory.class);
        Mockito.verify(historyService).update(saved.capture());
        Assert.assertEquals("GREMLIN_EXECUTION_FAILED",
                            saved.getValue().getFailureReason());
        Assert.assertFalse(saved.getValue().getFailureReason()
                                .contains("signature"));
    }

    @Test
    public void testSyncResultSurvivesHistoryUpdateFailureWithoutLoggingQuery() {
        HistoryFixture fixture = new HistoryFixture();
        GremlinQuery query = new GremlinQuery("g.inject('private-query')", "private-description");
        GremlinResult expected = GremlinResult.builder().type(GremlinResult.Type.GENERAL).build();
        Mockito.when(fixture.queryService.executeGremlinQuery(fixture.client, query)).thenReturn(expected);
        fixture.failUpdate();
        Logger logger = (Logger) LoggerFactory.getLogger(GremlinQueryController.class);
        ListAppender<ILoggingEvent> appender = new ListAppender<>();
        appender.start();
        logger.addAppender(appender);
        try {
            Assert.assertSame(expected, fixture.controller.gremlin("DEFAULT", "hugegraph", query));

            ExecuteHistory updated = fixture.updatedHistory();
            Assert.assertEquals(ExecuteStatus.SUCCESS, updated.getStatus());
            Assert.assertTrue(updated.getDuration() >= 0L);
            Assert.assertEquals(1, appender.list.size());
            ILoggingEvent event = appender.list.get(0);
            Assert.assertEquals(Level.WARN, event.getLevel());
            Assert.assertNull(event.getThrowableProxy());
            String message = event.getFormattedMessage();
            Assert.assertTrue(message.contains("historyId=41"));
            Assert.assertTrue(message.contains("DataAccessResourceFailureException"));
            Assert.assertFalse(message.contains("private-query"));
            Assert.assertFalse(message.contains("private-description"));
            Assert.assertFalse(message.contains("private-db-details"));
        } finally {
            logger.detachAppender(appender);
            appender.stop();
        }
    }

    @Test
    public void testAsyncTaskIdSurvivesMissingHistoryRow() {
        HistoryFixture fixture = new HistoryFixture();
        GremlinQuery query = new GremlinQuery("g.V().count()");
        long taskId = 4_294_967_295L;
        Mockito.when(fixture.queryService.executeGremlinAsyncTask(fixture.client, query)).thenReturn(taskId);
        Mockito.when(fixture.mapper.updateById(Mockito.any(ExecuteHistory.class))).thenReturn(0);

        Map<String, Object> result = fixture.controller.executeAsyncTask("DEFAULT", "hugegraph", query);

        Assert.assertEquals(Map.of("task_id", taskId, "execute_status", ExecuteStatus.ASYNC_TASK_SUCCESS),
                            result);
        Mockito.verify(fixture.queryService).executeGremlinAsyncTask(fixture.client, query);
        ExecuteHistory updated = fixture.updatedHistory();
        Assert.assertEquals(ExecuteStatus.ASYNC_TASK_SUCCESS, updated.getStatus());
        Assert.assertEquals(Long.valueOf(taskId), updated.getAsyncId());
    }

    @Test
    public void testSyncExecutionFailureSurvivesHistoryUpdateFailure() {
        HistoryFixture fixture = new HistoryFixture();
        GremlinQuery query = new GremlinQuery("g.V().count()");
        RuntimeException expected = new IllegalStateException("original execution failure");
        Mockito.when(fixture.queryService.executeGremlinQuery(fixture.client, query)).thenThrow(expected);
        fixture.failUpdate();

        Throwable failure = Assert.assertThrows(RuntimeException.class,
                () -> fixture.controller.gremlin("DEFAULT", "hugegraph", query));

        Assert.assertSame(expected, failure);
        ExecuteHistory updated = fixture.updatedHistory();
        Assert.assertEquals(ExecuteStatus.FAILED, updated.getStatus());
        Assert.assertEquals("GREMLIN_EXECUTION_FAILED", updated.getFailureReason());
    }

    @Test
    public void testAsyncSubmissionFailureSurvivesHistoryUpdateFailure() {
        HistoryFixture fixture = new HistoryFixture();
        GremlinQuery query = new GremlinQuery("g.V().count()");
        RuntimeException expected = new IllegalStateException("original submission failure");
        Mockito.when(fixture.queryService.executeGremlinAsyncTask(fixture.client, query)).thenThrow(expected);
        fixture.failUpdate();

        Throwable failure = Assert.assertThrows(RuntimeException.class,
                () -> fixture.controller.executeAsyncTask("DEFAULT", "hugegraph", query));

        Assert.assertSame(expected, failure);
        ExecuteHistory updated = fixture.updatedHistory();
        Assert.assertEquals(ExecuteStatus.ASYNC_TASK_FAILED, updated.getStatus());
        Assert.assertEquals(Long.valueOf(0L), updated.getAsyncId());
        Assert.assertNull(updated.getFailureReason());
    }

    @Test
    public void testInitialHistoryInsertFailurePreventsQueryAndTaskSubmission() {
        HistoryFixture fixture = new HistoryFixture();
        GremlinQuery query = new GremlinQuery("g.V().count()");
        Mockito.when(fixture.mapper.insert(Mockito.any(ExecuteHistory.class))).thenReturn(0);

        Assert.assertThrows(InternalException.class,
                            () -> fixture.controller.gremlin("DEFAULT", "hugegraph", query));
        Assert.assertThrows(InternalException.class,
                            () -> fixture.controller.executeAsyncTask("DEFAULT", "hugegraph", query));
        Mockito.verifyNoInteractions(fixture.queryService);
        Mockito.verify(fixture.mapper, Mockito.never()).updateById(Mockito.any(ExecuteHistory.class));
    }

    private static class HistoryFixture {

        private final HugeClient client = Mockito.mock(HugeClient.class);
        private final QueryService queryService = Mockito.mock(QueryService.class);
        private final ExecuteHistoryMapper mapper = Mockito.mock(ExecuteHistoryMapper.class);
        private final TestController controller = new TestController(this.client);

        HistoryFixture() {
            ExecuteHistoryService historyService = new ExecuteHistoryService();
            ReflectionTestUtils.setField(historyService, "mapper", this.mapper);
            ReflectionTestUtils.setField(this.controller, "queryService", this.queryService);
            ReflectionTestUtils.setField(this.controller, "historyService", historyService);
            Mockito.when(this.mapper.insert(Mockito.any(ExecuteHistory.class))).thenAnswer(invocation -> {
                ExecuteHistory history = invocation.getArgument(0);
                history.setId(41);
                return 1;
            });
        }

        void failUpdate() {
            Mockito.when(this.mapper.updateById(Mockito.any(ExecuteHistory.class)))
                   .thenThrow(new DataAccessResourceFailureException("private-db-details"));
        }

        ExecuteHistory updatedHistory() {
            ArgumentCaptor<ExecuteHistory> history = ArgumentCaptor.forClass(ExecuteHistory.class);
            Mockito.verify(this.mapper).updateById(history.capture());
            return history.getValue();
        }
    }

    private static class TestController extends GremlinQueryController {

        private final HugeClient client;

        TestController(HugeClient client) {
            this.client = client;
        }

        @Override
        protected HugeClient authGremlinClient(String graphSpace, String graph) {
            return this.client;
        }
    }
}
