/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the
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

package org.apache.hugegraph.controller.graph;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.delete;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.put;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import java.sql.SQLException;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.query.ElementEditHistory;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.mapper.query.EditElementHistoryMapper;
import org.apache.hugegraph.service.graph.GraphService;
import org.apache.hugegraph.service.query.EditElementHistoryService;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.util.JsonUtil;
import org.apache.ibatis.mapping.Environment;
import org.apache.ibatis.session.SqlSession;
import org.apache.ibatis.transaction.jdbc.JdbcTransactionFactory;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.mockito.ArgumentCaptor;
import org.mockito.Mockito;
import org.slf4j.LoggerFactory;
import org.springframework.core.io.FileSystemResource;
import org.springframework.http.MediaType;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.embedded.EmbeddedDatabase;
import org.springframework.jdbc.datasource.embedded.EmbeddedDatabaseBuilder;
import org.springframework.jdbc.datasource.embedded.EmbeddedDatabaseType;
import org.springframework.jdbc.datasource.init.ResourceDatabasePopulator;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.MockHttpServletRequestBuilder;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import com.baomidou.mybatisplus.core.MybatisConfiguration;
import com.baomidou.mybatisplus.core.MybatisSqlSessionFactoryBuilder;

import ch.qos.logback.classic.Level;
import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.read.ListAppender;

public class GraphEditHistoryTest {

    private static final String GRAPH_PATH = "/api/v1.3/graphspaces/DEFAULT/graphs/test";
    private static final String PRIVATE_VALUE = "private-history-test-sentinel";
    private static final String GRAPH_FAILURE = "Graph rejected the second delete";

    private final Logger logger = (Logger) LoggerFactory.getLogger(EditElementHistoryService.class);
    private final ListAppender<ILoggingEvent> events = new ListAppender<>();
    private EmbeddedDatabase database;
    private JdbcTemplate jdbc;
    private SqlSession session;
    private HugeClient client;
    private GraphManager manager;
    private GraphService graphs;
    private MockMvc mvc;

    @Before
    public void setUp() {
        this.events.start();
        this.logger.addAppender(this.events);
        this.database = new EmbeddedDatabaseBuilder().generateUniqueName(true)
                                                    .setType(EmbeddedDatabaseType.H2)
                                                    .build();
        new ResourceDatabasePopulator(new FileSystemResource("src/main/resources/database/schema.sql"))
                .execute(this.database);
        this.jdbc = new JdbcTemplate(this.database);
        Environment environment = new Environment("history", new JdbcTransactionFactory(), this.database);
        MybatisConfiguration configuration = new MybatisConfiguration(environment);
        configuration.addMapper(EditElementHistoryMapper.class);
        this.session = new MybatisSqlSessionFactoryBuilder().build(configuration).openSession(true);
        EditElementHistoryService history = new EditElementHistoryService();
        ReflectionTestUtils.setField(history, "mapper", this.session.getMapper(EditElementHistoryMapper.class));

        this.client = Mockito.mock(HugeClient.class);
        this.manager = Mockito.mock(GraphManager.class);
        Mockito.when(this.client.graph()).thenReturn(this.manager);
        this.graphs = Mockito.mock(GraphService.class);
        GraphController controller = new GraphController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return GraphEditHistoryTest.this.client;
            }
        };
        ReflectionTestUtils.setField(controller, "graphService", this.graphs);
        ReflectionTestUtils.setField(controller, "editEleHisService", history);

        ExceptionAdvisor errors = new ExceptionAdvisor();
        ReflectionTestUtils.setField(errors, "messageSourceHandler", new MessageSourceHandler() {
            @Override
            public String getMessage(String message, Object... args) {
                return message;
            }
        });
        this.mvc = MockMvcBuilders.standaloneSetup(controller)
                                  .setControllerAdvice(errors, new ResponseAdvisor())
                                  .build();
    }

    @After
    public void tearDown() {
        this.logger.detachAppender(this.events);
        this.events.stop();
        if (this.session != null) {
            this.session.close();
        }
        if (this.database != null) {
            this.database.shutdown();
        }
    }

    @Test
    public void testSingleWriteFailureKeepsSuccessfulGraphResponse() throws Exception {
        rejectLongHistoryLabels();
        updateVertex(PRIVATE_VALUE);

        assertHistoryFailure(1);
        assertEquals(List.of(), storedElementIds());
    }

    @Test
    public void testBatchWriteFailureKeepsSuccessfulGraphResponse() throws Exception {
        rejectLongHistoryLabels();
        setBatchLabel(PRIVATE_VALUE);
        this.mvc.perform(deleteBatch()).andExpect(status().isOk());
        Mockito.verify(this.graphs, Mockito.times(2)).deleteVertex(Mockito.eq(this.client), Mockito.any());

        assertHistoryFailure(2);
        assertEquals(List.of(), storedElementIds());
    }

    @Test
    public void testBothFailuresKeepGraphErrorAndCountAppliedEdits() throws Exception {
        rejectLongHistoryLabels();
        setBatchLabel(PRIVATE_VALUE);
        failSecondDelete();
        this.mvc.perform(deleteBatch())
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.message").value(GRAPH_FAILURE));

        assertHistoryFailure(1);
        assertEquals(List.of(), storedElementIds());
    }

    @Test
    public void testHealthyHistoryPersistsSingleAndBatchEdits() throws Exception {
        updateVertex("person");
        setBatchLabel("person");
        this.mvc.perform(deleteBatch()).andExpect(status().isOk());

        assertEquals(List.of("a", "b", "updated"), storedElementIds());
        assertEquals(2, this.jdbc.queryForObject("SELECT COUNT(*) FROM edit_history WHERE option_type = 'DELETE'",
                                                 Integer.class).intValue());
        assertFalse(this.events.list.stream().anyMatch(event -> event.getLevel().isGreaterOrEqual(Level.WARN)));
    }

    @Test
    public void testHealthyHistoryRecordsOnlyAppliedEditsAfterPartialGraphFailure() throws Exception {
        setBatchLabel("person");
        failSecondDelete();
        this.mvc.perform(deleteBatch())
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.message").value(GRAPH_FAILURE));

        ArgumentCaptor<Object> deleted = ArgumentCaptor.forClass(Object.class);
        Mockito.verify(this.graphs, Mockito.times(2)).deleteVertex(Mockito.eq(this.client), deleted.capture());
        assertEquals(List.of(deleted.getAllValues().get(0)), storedElementIds());
        assertFalse(this.events.list.stream().anyMatch(event -> event.getLevel().isGreaterOrEqual(Level.WARN)));
    }

    @Test
    public void testIncompleteWriteLogsRequestedAndWrittenRows() {
        EditElementHistoryMapper mapper = Mockito.mock(EditElementHistoryMapper.class);
        List<ElementEditHistory> edits = List.of(ElementEditHistory.builder().label(PRIVATE_VALUE).build(),
                                                  ElementEditHistory.builder().label("person").build());
        Mockito.when(mapper.insertBatch(edits)).thenReturn(1);
        EditElementHistoryService history = new EditElementHistoryService();
        ReflectionTestUtils.setField(history, "mapper", mapper);

        assertEquals(1, history.add(edits));
        List<ILoggingEvent> warnings = this.events.list.stream().filter(event -> event.getLevel() == Level.WARN)
                                                   .toList();
        assertEquals(1, warnings.size());
        assertEquals("Incomplete edit history for applied graph edits: requestedRows=2, writtenRows=1",
                     warnings.get(0).getFormattedMessage());
    }

    @Test
    public void testWriteFailureDiscardsNonstandardSqlState() {
        EditElementHistoryMapper mapper = Mockito.mock(EditElementHistoryMapper.class);
        List<ElementEditHistory> edits = List.of(ElementEditHistory.builder().label("person").build());
        SQLException sql = new SQLException(PRIVATE_VALUE, PRIVATE_VALUE, 17,
                                              new IllegalArgumentException(PRIVATE_VALUE));
        Mockito.when(mapper.insertBatch(edits)).thenThrow(new IllegalStateException(PRIVATE_VALUE, sql));
        EditElementHistoryService history = new EditElementHistoryService();
        ReflectionTestUtils.setField(history, "mapper", mapper);

        assertEquals(0, history.add(edits));
        assertEquals(1, this.events.list.size());
        ILoggingEvent failure = this.events.list.get(0);
        assertNull(failure.getThrowableProxy());
        assertEquals("Failed to persist edit history for applied graph edits: " +
                     "requestedRows=1, rootError=IllegalArgumentException, sqlState=null, errorCode=17",
                     failure.getFormattedMessage());
    }

    private void updateVertex(String label) throws Exception {
        Vertex result = new Vertex("person");
        result.id("updated");
        Mockito.when(this.graphs.updateVertex(Mockito.eq(this.client), Mockito.eq("updated"), Mockito.any()))
               .thenReturn(result);
        this.mvc.perform(put(GRAPH_PATH + "/vertex/updated").contentType(MediaType.APPLICATION_JSON)
                         .sessionAttr(Constant.USERNAME_KEY, "test-user")
                         .content(JsonUtil.toJson(Map.of("id", "updated", "label", label))))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.data.id").value("updated"));
    }

    private static MockHttpServletRequestBuilder deleteBatch() {
        return delete(GRAPH_PATH + "/element/batch").param("type", "VERTEX").param("ids", "a", "b")
                                                   .sessionAttr(Constant.USERNAME_KEY, "test-user");
    }

    private void setBatchLabel(String label) {
        Mockito.when(this.manager.getVertex("a")).thenReturn(new Vertex(label));
        Mockito.when(this.manager.getVertex("b")).thenReturn(new Vertex(label));
    }

    private void failSecondDelete() {
        Mockito.doNothing().doThrow(new ExternalException(409, GRAPH_FAILURE))
               .when(this.graphs).deleteVertex(Mockito.eq(this.client), Mockito.any());
    }

    private void rejectLongHistoryLabels() {
        this.jdbc.execute("ALTER TABLE edit_history ALTER COLUMN label VARCHAR(16)");
    }

    private List<String> storedElementIds() {
        return this.jdbc.queryForList("SELECT element_id FROM edit_history ORDER BY element_id", String.class);
    }

    private void assertHistoryFailure(int attempted) {
        List<ILoggingEvent> failures = this.events.list.stream().filter(event -> event.getLevel() == Level.ERROR)
                                                   .toList();
        assertEquals(1, failures.size());
        ILoggingEvent failure = failures.get(0);
        assertFalse(failure.getFormattedMessage().contains(PRIVATE_VALUE));
        assertNull(failure.getThrowableProxy());
        assertEquals("Failed to persist edit history for applied graph edits: requestedRows=" + attempted +
                     ", rootError=JdbcSQLDataException, sqlState=22001, errorCode=22001",
                     failure.getFormattedMessage());
    }
}
