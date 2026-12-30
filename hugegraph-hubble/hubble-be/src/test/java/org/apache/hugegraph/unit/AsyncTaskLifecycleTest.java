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

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.delete;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.verifyNoInteractions;
import static org.mockito.Mockito.verifyNoMoreInteractions;
import static org.mockito.Mockito.when;

import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Date;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ConcurrentLinkedQueue;

import javax.sql.DataSource;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.config.MybatisPlusConfig;
import org.apache.hugegraph.controller.query.ExecuteHistoryController;
import org.apache.hugegraph.controller.task.AsyncTaskController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.enums.AsyncTaskStatus;
import org.apache.hugegraph.entity.enums.ExecuteStatus;
import org.apache.hugegraph.entity.enums.ExecuteType;
import org.apache.hugegraph.entity.graphs.GraphStatisticsEntity;
import org.apache.hugegraph.entity.query.ExecuteHistory;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.algorithm.AsyncTaskService;
import org.apache.hugegraph.service.auth.AuthContextService;
import org.apache.hugegraph.service.graphs.GraphsService;
import org.apache.hugegraph.service.query.ExecuteHistoryService;
import org.apache.hugegraph.service.space.DirectVermeerService;
import org.apache.hugegraph.structure.Task;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.mybatis.spring.annotation.MapperScan;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Import;
import org.springframework.core.io.FileSystemResource;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.init.ResourceDatabasePopulator;
import org.springframework.test.context.junit4.SpringRunner;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;
import org.springframework.transaction.annotation.EnableTransactionManagement;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

@RunWith(SpringRunner.class)
@SpringBootTest(classes = AsyncTaskLifecycleTest.TestConfiguration.class,
                webEnvironment = SpringBootTest.WebEnvironment.NONE,
                properties = {
                    "spring.datasource.url=jdbc:h2:mem:async-task-lifecycle;DB_CLOSE_DELAY=-1",
                    "spring.datasource.driver-class-name=org.h2.Driver",
                    "spring.datasource.username=sa",
                    "spring.datasource.password=",
                    "spring.sql.init.mode=never",
                    "spring.autoconfigure.exclude=" +
                    "org.mybatis.spring.boot.autoconfigure.MybatisAutoConfiguration," +
                    "org.springframework.boot.autoconfigure.elasticsearch.ElasticsearchClientAutoConfiguration," +
                    "org.springframework.boot.autoconfigure.elasticsearch.ElasticsearchRestClientAutoConfiguration",
                    "mybatis-plus.configuration.map-underscore-to-camel-case=true",
                    "mybatis-plus.configuration.use-generated-keys=true",
                    "mybatis-plus.global-config.banner=false"
                })
public class AsyncTaskLifecycleTest {

    private static final String SCOPE = "/graphspaces/DEFAULT/graphs/test";
    private static final String TASKS = "/api/v1.3" + SCOPE + "/async-tasks";
    private static final String HISTORY = "/api/v1.3" + SCOPE + "/execute-histories";
    private static final String SERVER_TASKS = SCOPE + "/tasks";
    private static final long LARGE_ID = (long) Integer.MAX_VALUE + 1L;
    private static final int VERMEER_ID = -7;
    private static final String NOT_FOUND = "org.apache.hugegraph.exception.NotFoundException";
    private static final String LEGACY_NOT_FOUND = "com.baidu.hugegraph.exception.NotFoundException";

    @Autowired
    private DataSource dataSource;
    @Autowired
    private ExecuteHistoryService history;
    @Autowired
    private HugeConfig config;

    private final ObjectMapper json = new ObjectMapper();
    private final Map<Long, FixtureResponse> taskDetails = new ConcurrentHashMap<>();
    private final Map<Long, FixtureResponse> taskDeletes = new ConcurrentHashMap<>();
    private final Map<Long, FixtureResponse> detailsAfterDelete = new ConcurrentHashMap<>();
    private final ConcurrentLinkedQueue<String> requests = new ConcurrentLinkedQueue<>();
    private final DirectVermeerService vermeer = mock(DirectVermeerService.class);
    private HttpServer upstream;
    private HugeClient client;
    private JdbcTemplate jdbc;
    private MockMvc mvc;

    @Before
    public void setUp() throws IOException {
        Path schema = Path.of("src/main/resources/database/schema.sql");
        new ResourceDatabasePopulator(new FileSystemResource(schema)).execute(this.dataSource);
        this.jdbc = new JdbcTemplate(this.dataSource);
        this.jdbc.update("DELETE FROM execute_history");
        this.upstream = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.upstream.createContext("/", this::respond);
        this.upstream.start();
        this.client = HugeClient.builder("http://127.0.0.1:" +
                                         this.upstream.getAddress().getPort(),
                                         "DEFAULT", "test", true).build();

        AsyncTaskService tasks = new AsyncTaskService();
        ReflectionTestUtils.setField(tasks, "vermeer", this.vermeer);
        AsyncTaskController taskController = new AsyncTaskController(tasks);
        ReflectionTestUtils.setField(taskController, "config", this.config);
        ReflectionTestUtils.setField(taskController, "vermeer", this.vermeer);
        ExecuteHistoryController historyController = new ExecuteHistoryController();
        ReflectionTestUtils.setField(historyController, "config", this.config);
        ReflectionTestUtils.setField(historyController, "authContextService", mock(AuthContextService.class));
        ReflectionTestUtils.setField(historyController, "service", this.history);
        this.mvc = MockMvcBuilders.standaloneSetup(taskController, historyController)
                                 .addFilters((request, response, chain) -> {
                                     request.setAttribute("hugeClient", new HugeClient(this.client, "DEFAULT", "test"));
                                     chain.doFilter(request, response);
                                 })
                                 .setControllerAdvice(new ExceptionAdvisor(), new ResponseAdvisor())
                                 .build();
    }

    @After
    public void tearDown() {
        if (this.client != null) {
            this.client.close();
        }
        if (this.upstream != null) {
            this.upstream.stop(0);
        }
    }

    @Test
    public void acceptsTheListedServerTaskIdForDetailCancelAndDelete() throws Exception {
        for (long id : List.of(LARGE_ID, Long.MAX_VALUE)) {
            String serverPath = SERVER_TASKS + "/" + id;
            this.taskDetails.clear();
            this.requests.clear();
            this.task(id, "running", 0L);
            this.mvc.perform(get(TASKS + "/ids").param("ids", String.valueOf(id)))
                    .andExpect(status().isOk())
                    .andExpect(jsonPath("$.data[0].id").value(id));
            this.mvc.perform(get(TASKS + "/" + id))
                    .andExpect(status().isOk())
                    .andExpect(jsonPath("$.data.id").value(id));
            this.mvc.perform(post(TASKS + "/cancel/" + id))
                    .andExpect(status().isOk())
                    .andExpect(jsonPath("$.data.task_status").value("cancelled"));
            this.mvc.perform(delete(TASKS).param("ids", String.valueOf(id))).andExpect(status().isOk());
            assertEquals(List.of("GET " + SERVER_TASKS + "?ids=" + id,
                                 "GET " + serverPath, "PUT " + serverPath + "?action=cancel",
                                 "GET " + serverPath, "DELETE " + serverPath),
                         new ArrayList<>(this.requests));
        }
        verifyNoInteractions(this.vermeer);
    }

    @Test
    public void retriesBatchDeletionAfterTheFirstTaskWasAlreadyRemoved() throws Exception {
        long later = LARGE_ID + 1L;
        String ids = LARGE_ID + "," + later;
        this.task(LARGE_ID, "success", 1L);
        this.task(later, "success", 1L);
        this.taskDeletes.put(later, new FixtureResponse(503, "{\"message\":\"Server unavailable\"}"));

        this.mvc.perform(delete(TASKS).param("ids", ids)).andExpect(status().isBadRequest());
        assertEquals(List.of("GET " + SERVER_TASKS + "/" + LARGE_ID,
                             "DELETE " + SERVER_TASKS + "/" + LARGE_ID,
                             "GET " + SERVER_TASKS + "/" + later,
                             "DELETE " + SERVER_TASKS + "/" + later), new ArrayList<>(this.requests));

        this.taskDetails.remove(LARGE_ID);
        this.taskDeletes.remove(later);
        this.requests.clear();
        this.mvc.perform(delete(TASKS).param("ids", ids)).andExpect(status().isOk());
        assertEquals(List.of("GET " + SERVER_TASKS + "/" + LARGE_ID, "GET " + SERVER_TASKS + "/" + later,
                             "DELETE " + SERVER_TASKS + "/" + later), new ArrayList<>(this.requests));
    }

    @Test
    public void distinguishesVanishedTaskFromOtherDeleteFailures() throws Exception {
        long later = LARGE_ID + 1L;
        String ids = LARGE_ID + "," + later;
        this.task(LARGE_ID, "success", 1L);
        this.task(later, "success", 1L);

        this.taskDeletes.put(LARGE_ID, new FixtureResponse(404,
                "{\"exception\":\"" + NOT_FOUND + "\",\"message\":\"Graph 'test' does not exist\"}"));
        this.mvc.perform(delete(TASKS).param("ids", ids)).andExpect(status().isBadRequest());
        assertEquals(List.of("GET " + SERVER_TASKS + "/" + LARGE_ID, "DELETE " + SERVER_TASKS + "/" + LARGE_ID),
                     new ArrayList<>(this.requests));

        this.taskDeletes.put(LARGE_ID, missing(LARGE_ID, LEGACY_NOT_FOUND));
        this.requests.clear();
        this.mvc.perform(delete(TASKS).param("ids", ids)).andExpect(status().isOk());
        assertEquals(List.of("GET " + SERVER_TASKS + "/" + LARGE_ID,
                             "DELETE " + SERVER_TASKS + "/" + LARGE_ID,
                             "GET " + SERVER_TASKS + "/" + later,
                             "DELETE " + SERVER_TASKS + "/" + later), new ArrayList<>(this.requests));
    }

    @Test
    public void retriesBatchDeletionWhenLegacyTaskIsDeletingOrAlreadyGone() throws Exception {
        long later = LARGE_ID + 1L;
        String path = SERVER_TASKS + "/" + LARGE_ID;
        String laterPath = SERVER_TASKS + "/" + later;
        String ids = LARGE_ID + "," + later;
        this.taskDeletes.put(LARGE_ID, legacyDeleteError(LARGE_ID));

        for (FixtureResponse confirmed : List.of(
                new FixtureResponse(200, taskBody(LARGE_ID, "deleting", 1000L, 7000L)), missing(LARGE_ID))) {
            this.task(LARGE_ID, "deleting", 6000L);
            this.task(later, "success", 1000L);
            this.detailsAfterDelete.put(LARGE_ID, confirmed);
            this.requests.clear();

            this.mvc.perform(delete(TASKS).param("ids", ids)).andExpect(status().isOk());
            assertEquals(List.of("GET " + path, "DELETE " + path, "GET " + path,
                                 "GET " + laterPath, "DELETE " + laterPath), new ArrayList<>(this.requests));
        }
    }

    @Test
    public void rejectsLegacyBatchDeleteWithoutExactConfirmation() throws Exception {
        long later = LARGE_ID + 1L;
        String path = SERVER_TASKS + "/" + LARGE_ID;
        String ids = LARGE_ID + "," + later;
        FixtureResponse legacy = legacyDeleteError(LARGE_ID);
        this.task(later, "success", 1000L);

        for (FixtureResponse unrelated : List.of(
                legacyDeleteError(later),
                new FixtureResponse(400, legacy.body().replace("IllegalArgumentException", "IllegalStateException")),
                new FixtureResponse(503, legacy.body()))) {
            this.task(LARGE_ID, "success", 6000L);
            this.taskDeletes.put(LARGE_ID, unrelated);
            this.requests.clear();

            this.mvc.perform(delete(TASKS).param("ids", ids)).andExpect(status().isBadRequest());
            assertEquals(List.of("GET " + path, "DELETE " + path), new ArrayList<>(this.requests));
        }

        this.taskDeletes.put(LARGE_ID, legacy);
        for (FixtureResponse unconfirmed : List.of(
                new FixtureResponse(200, taskBody(LARGE_ID, "running", 1000L, 0L)),
                new FixtureResponse(200, taskBody(later, "deleting", 1000L, 7000L)),
                new FixtureResponse(200, "null"),
                missing(later),
                new FixtureResponse(503, "{\"message\":\"Server unavailable\"}"))) {
            this.task(LARGE_ID, "success", 6000L);
            this.detailsAfterDelete.put(LARGE_ID, unconfirmed);
            this.requests.clear();

            this.mvc.perform(delete(TASKS).param("ids", ids)).andExpect(status().isBadRequest());
            assertEquals(List.of("GET " + path, "DELETE " + path, "GET " + path),
                         new ArrayList<>(this.requests));
        }
    }

    @Test
    public void routesNegativeVermeerIdsAndRejectsUnsupportedSources() throws Exception {
        Task running = this.json.readValue(taskBody(VERMEER_ID, "running", 1L, 0L), Task.class);
        Task cancelled = this.json.readValue(taskBody(VERMEER_ID, "cancelled", 1L, 2L), Task.class);
        when(this.vermeer.task(any(HugeClient.class), eq(VERMEER_ID), eq(true))).thenReturn(running);
        when(this.vermeer.task(any(HugeClient.class), eq(VERMEER_ID), eq(false))).thenReturn(running);
        when(this.vermeer.cancel(any(HugeClient.class), eq(VERMEER_ID))).thenReturn(cancelled);

        this.mvc.perform(get(TASKS + "/ids").param("ids", String.valueOf(VERMEER_ID)))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.data[0].id").value(VERMEER_ID));
        this.mvc.perform(get(TASKS + "/" + VERMEER_ID))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.data.id").value(VERMEER_ID));
        this.mvc.perform(post(TASKS + "/cancel/" + VERMEER_ID))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.data.task_status").value("cancelled"));
        this.mvc.perform(get(TASKS + "/" + Long.MIN_VALUE))
                .andExpect(status().isBadRequest());
        this.mvc.perform(get(TASKS + "/ids").param("ids", LARGE_ID + "," + Long.MIN_VALUE))
                .andExpect(status().isBadRequest());
        this.mvc.perform(get(TASKS + "/" + LARGE_ID + "/values"))
                .andExpect(status().isBadRequest());
        this.mvc.perform(get(TASKS + "/" + LARGE_ID + "/preview-edges"))
                .andExpect(status().isBadRequest());
        this.mvc.perform(delete(TASKS).param("ids", LARGE_ID + "," + VERMEER_ID))
                .andExpect(status().isBadRequest());

        verify(this.vermeer).task(any(HugeClient.class), eq(VERMEER_ID), eq(false));
        verify(this.vermeer).task(any(HugeClient.class), eq(VERMEER_ID), eq(true));
        verify(this.vermeer).cancel(any(HugeClient.class), eq(VERMEER_ID));
        verifyNoMoreInteractions(this.vermeer);
        assertEquals(List.of(), new ArrayList<>(this.requests));
    }

    @Test
    public void reportsTheSameHistoryStatusAndDurationForBothQueryLanguages() throws Exception {
        this.task(LARGE_ID, "success", 7250L);
        for (ExecuteType type : List.of(ExecuteType.GREMLIN_ASYNC, ExecuteType.CYPHER_ASYNC)) {
            int row = this.save(type, LARGE_ID);
            this.mvc.perform(get(HISTORY).param("type", type.getValue().toString()))
                    .andExpect(status().isOk())
                    .andExpect(jsonPath("$.data.records[0].async_status").value("SUCCESS"))
                    .andExpect(jsonPath("$.data.records[0].duration").value("7.25s"));
            this.mvc.perform(get(HISTORY + "/" + row))
                    .andExpect(status().isOk())
                    .andExpect(jsonPath("$.data.async_status").value("SUCCESS"))
                    .andExpect(jsonPath("$.data.duration").value("7.25s"));
        }
    }

    @Test
    public void runningHistoryUsesElapsedMillisecondsForBothQueryLanguages() throws Exception {
        long createdAt = System.currentTimeMillis() - 5000L;
        for (ExecuteType type : List.of(ExecuteType.GREMLIN_ASYNC, ExecuteType.CYPHER_ASYNC)) {
            int running = this.save(type, LARGE_ID);
            for (long update : List.of(0L, createdAt + 1000L)) {
                this.taskDetails.put(LARGE_ID, new FixtureResponse(
                        200, taskBody(LARGE_ID, "running", createdAt, update)));
                long sentAt = System.currentTimeMillis();
                String list = this.mvc.perform(get(HISTORY).param("type", type.getValue().toString()))
                                      .andExpect(status().isOk())
                                      .andExpect(jsonPath("$.data.records[0].async_status").value("RUNNING"))
                                      .andReturn().getResponse().getContentAsString();
                this.assertElapsed(this.json.readTree(list).at("/data/records/0"), createdAt, sentAt);
                String response = this.mvc.perform(get(HISTORY + "/" + running))
                                          .andExpect(status().isOk())
                                          .andExpect(jsonPath("$.data.async_status").value("RUNNING"))
                                          .andReturn().getResponse().getContentAsString();
                this.assertElapsed(this.json.readTree(response).get("data"), createdAt, sentAt);
            }
        }
    }

    @Test
    public void missingRemoteTaskUsesUnknownInListAndDetailForBothLanguages() throws Exception {
        for (ExecuteType type : List.of(ExecuteType.GREMLIN_ASYNC, ExecuteType.CYPHER_ASYNC)) {
            ExecuteHistory row = this.saveHistory(type, LARGE_ID, ExecuteStatus.SUCCESS, AsyncTaskStatus.SUCCESS);
            this.assertHistoryReads(row, AsyncTaskStatus.UNKNOWN, "0s");
        }
    }

    @Test
    public void remoteReadUnavailableUsesUnknownInBothViewsAndRecovers() throws Exception {
        for (ExecuteType type : List.of(ExecuteType.GREMLIN_ASYNC, ExecuteType.CYPHER_ASYNC)) {
            ExecuteHistory row = this.saveHistory(type, LARGE_ID, ExecuteStatus.SUCCESS, AsyncTaskStatus.SUCCESS);
            this.taskDetails.put(LARGE_ID, new FixtureResponse(503, "{\"message\":\"Server unavailable\"}"));
            this.assertHistoryReads(row, AsyncTaskStatus.UNKNOWN, "0s");
            assertEquals(AsyncTaskStatus.SUCCESS.getValue(), this.jdbc.queryForObject(
                    "SELECT async_status FROM execute_history WHERE id = ?", Byte.class, row.getId()));
            assertEquals(Long.valueOf(500L), this.jdbc.queryForObject(
                    "SELECT duration FROM execute_history WHERE id = ?", Long.class, row.getId()));

            this.task(LARGE_ID, "success", 7250L);
            this.assertHistoryReads(row, AsyncTaskStatus.SUCCESS, "7.25s");
        }
    }

    private void assertHistoryReads(ExecuteHistory row, AsyncTaskStatus taskStatus,
                                    String duration) throws Exception {
        this.requests.clear();
        this.mvc.perform(get(HISTORY).param("type", row.getType().getValue().toString()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.data.records.length()").value(1))
                .andExpect(jsonPath("$.data.records[0].id").value(row.getId()))
                .andExpect(jsonPath("$.data.records[0].async_id").value(row.getAsyncId()))
                .andExpect(jsonPath("$.data.records[0].async_status").value(taskStatus.name()))
                .andExpect(jsonPath("$.data.records[0].duration").value(duration));
        this.mvc.perform(get(HISTORY + "/" + row.getId()))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.data.id").value(row.getId()))
                .andExpect(jsonPath("$.data.async_id").value(row.getAsyncId()))
                .andExpect(jsonPath("$.data.async_status").value(taskStatus.name()))
                .andExpect(jsonPath("$.data.duration").value(duration));
        String remoteRead = "GET " + SERVER_TASKS + "/" + row.getAsyncId();
        assertEquals(List.of(remoteRead, remoteRead), new ArrayList<>(this.requests));
    }

    private void assertElapsed(JsonNode data, long createdAt, long sentAt) {
        String duration = data.get("duration").asText();
        long elapsed = Duration.parse("PT" + duration.toUpperCase(Locale.ROOT)).toMillis();
        assertTrue(elapsed >= sentAt - createdAt);
        assertTrue(elapsed <= System.currentTimeMillis() - createdAt);
    }

    @Test
    public void deletesRemoteCypherOrGremlinBeforeRemovingLocalHistory() throws Exception {
        this.task(LARGE_ID, "success", 7000L);
        for (ExecuteType type : List.of(ExecuteType.GREMLIN_ASYNC, ExecuteType.CYPHER_ASYNC)) {
            int row = this.save(type, LARGE_ID);
            this.requests.clear();
            this.mvc.perform(delete(HISTORY + "/" + row)).andExpect(status().isOk());
            assertEquals(List.of("GET " + SERVER_TASKS + "/" + LARGE_ID,
                                 "DELETE " + SERVER_TASKS + "/" + LARGE_ID),
                         new ArrayList<>(this.requests));
            assertFalse(this.hasHistory(row));
        }
    }

    @Test
    public void pendingAsyncHistorySurvivesDeleteUntilSubmissionCommits() throws Exception {
        for (ExecuteType type : List.of(ExecuteType.GREMLIN_ASYNC, ExecuteType.CYPHER_ASYNC)) {
            ExecuteHistory pending = this.saveHistory(type, 0L, ExecuteStatus.ASYNC_TASK_RUNNING);
            String historyPath = HISTORY + "/" + pending.getId();
            this.requests.clear();

            this.mvc.perform(delete(historyPath)).andExpect(status().isConflict());
            assertTrue(this.hasHistory(pending.getId()));
            assertTrue(this.requests.isEmpty());

            this.task(LARGE_ID, "success", 7000L);
            pending.setAsyncId(LARGE_ID);
            pending.setStatus(ExecuteStatus.ASYNC_TASK_SUCCESS);
            this.history.update(pending);
            this.mvc.perform(delete(historyPath)).andExpect(status().isOk());
            assertEquals(List.of("GET " + SERVER_TASKS + "/" + LARGE_ID,
                                 "DELETE " + SERVER_TASKS + "/" + LARGE_ID),
                         new ArrayList<>(this.requests));
            assertFalse(this.hasHistory(pending.getId()));
        }
    }

    @Test
    public void expiredPendingHistoryCanBeDeletedWithoutRemoteCall() throws Exception {
        long expiredMillis = System.currentTimeMillis() - 61_000L;
        for (ExecuteType type : List.of(ExecuteType.GREMLIN_ASYNC, ExecuteType.CYPHER_ASYNC)) {
            ExecuteHistory pending = this.saveHistory(type, 0L, ExecuteStatus.ASYNC_TASK_RUNNING);
            String historyPath = HISTORY + "/" + pending.getId();
            this.jdbc.update("UPDATE execute_history SET create_time = ? WHERE id = ?",
                             new Date(expiredMillis), pending.getId());
            this.requests.clear();

            this.mvc.perform(delete(historyPath)).andExpect(status().isOk());
            assertTrue(this.requests.isEmpty());
            assertFalse(this.hasHistory(pending.getId()));
        }
    }

    @Test
    public void updateCacheFromTaskPreservesLargeTaskIds() {
        HugeClient client = mock(HugeClient.class);
        AsyncTaskService taskService = mock(AsyncTaskService.class);
        Task taskV = mock(Task.class);
        when(taskV.id()).thenReturn(LARGE_ID);
        when(taskV.result()).thenReturn("[{\"person\":2}]");
        Task taskE = mock(Task.class);
        when(taskE.id()).thenReturn(LARGE_ID + 1L);
        when(taskE.result()).thenReturn("[{\"knows\":3}]");
        when(taskService.get(client, LARGE_ID)).thenReturn(taskV);
        when(taskService.get(client, LARGE_ID + 1L)).thenReturn(taskE);

        GraphsService graphsService = new GraphsService();
        ReflectionTestUtils.setField(graphsService, "asyncTaskService", taskService);

        GraphStatisticsEntity result = graphsService.updateCacheFromTask(client, taskV, taskE);
        verify(taskService).get(client, LARGE_ID);
        verify(taskService).get(client, LARGE_ID + 1L);
        assertEquals("2", result.getVertexCount());
        assertEquals("3", result.getEdgeCount());
    }

    @Test
    public void missingTasksCanBeDeletedButUpstreamFailuresPreserveHistory() throws Exception {
        int missing = this.save(ExecuteType.CYPHER_ASYNC, LARGE_ID);
        this.mvc.perform(delete(HISTORY + "/" + missing)).andExpect(status().isOk());
        assertFalse(this.hasHistory(missing));
        assertEquals(List.of("GET " + SERVER_TASKS + "/" + LARGE_ID), new ArrayList<>(this.requests));

        this.task(LARGE_ID, "success", 7000L);
        int retained = this.save(ExecuteType.CYPHER_ASYNC, LARGE_ID);
        for (FixtureResponse response : List.of(
                new FixtureResponse(503, "{\"exception\":\"Unavailable\",\"message\":\"Try again\"}"),
                new FixtureResponse(404,
                        "{\"exception\":\"" + NOT_FOUND + "\",\"message\":\"Can't find graph\"}"))) {
            this.taskDeletes.put(LARGE_ID, response);
            this.mvc.perform(delete(HISTORY + "/" + retained)).andExpect(status().isBadRequest());
            assertTrue(this.hasHistory(retained));
        }
        this.taskDeletes.remove(LARGE_ID);
        this.mvc.perform(delete(HISTORY + "/" + retained)).andExpect(status().isOk());
        assertFalse(this.hasHistory(retained));
    }

    @Test
    public void deletesHistoryWhenLegacyServerAlreadyLostTask() throws Exception {
        String path = SERVER_TASKS + "/" + LARGE_ID;
        FixtureResponse gone = missing(LARGE_ID, "class " + LEGACY_NOT_FOUND);
        this.taskDetails.put(LARGE_ID, gone);
        this.taskDeletes.put(LARGE_ID, gone);
        int row = this.save(ExecuteType.CYPHER_ASYNC, LARGE_ID);

        this.mvc.perform(delete(HISTORY + "/" + row)).andExpect(status().isOk());
        assertEquals(List.of("GET " + path), new ArrayList<>(this.requests));
        assertFalse(this.hasHistory(row));
    }

    @Test
    public void deletesHistoryWhenLegacyTaskDisappearsDuringDelete() throws Exception {
        String path = SERVER_TASKS + "/" + LARGE_ID;
        this.task(LARGE_ID, "success", 7000L);
        this.taskDeletes.put(LARGE_ID, missing(LARGE_ID, LEGACY_NOT_FOUND));
        int row = this.save(ExecuteType.GREMLIN_ASYNC, LARGE_ID);

        this.mvc.perform(delete(HISTORY + "/" + row)).andExpect(status().isOk());
        assertEquals(List.of("GET " + path, "DELETE " + path), new ArrayList<>(this.requests));
        assertFalse(this.hasHistory(row));
    }

    @Test
    public void retainsHistoryForUnrelatedLegacyErrors() throws Exception {
        String path = SERVER_TASKS + "/" + LARGE_ID;
        String exception = "class " + LEGACY_NOT_FOUND;
        this.task(LARGE_ID, "success", 7000L);
        int row = this.save(ExecuteType.CYPHER_ASYNC, LARGE_ID);
        for (FixtureResponse response : List.of(
                missing(LARGE_ID + 1L, exception),
                new FixtureResponse(404,
                        "{\"exception\":\"" + exception + "\",\"message\":\"Can't find graph\"}"),
                new FixtureResponse(503, missing(LARGE_ID, exception).body()),
                missing(LARGE_ID, "other.exception.NotFoundException"))) {
            this.taskDeletes.put(LARGE_ID, response);
            this.requests.clear();
            this.mvc.perform(delete(HISTORY + "/" + row)).andExpect(status().isBadRequest());
            assertEquals(List.of("GET " + path, "DELETE " + path), new ArrayList<>(this.requests));
            assertTrue(this.hasHistory(row));
        }
    }

    @Test
    public void confirmsLegacyDeleteOnlyWithDeletingStatusOrExactAbsence() throws Exception {
        String path = SERVER_TASKS + "/" + LARGE_ID;
        this.taskDeletes.put(LARGE_ID, legacyDeleteError(LARGE_ID));
        for (FixtureResponse confirmed : List.of(
                new FixtureResponse(200, taskBody(LARGE_ID, "deleting", 1000L, 7000L)), missing(LARGE_ID))) {
            this.task(LARGE_ID, "success", 6000L);
            this.detailsAfterDelete.put(LARGE_ID, confirmed);
            int row = this.save(ExecuteType.CYPHER_ASYNC, LARGE_ID);
            this.requests.clear();
            this.mvc.perform(delete(HISTORY + "/" + row)).andExpect(status().isOk());
            assertFalse(this.hasHistory(row));
            assertEquals(List.of("GET " + path, "DELETE " + path, "GET " + path),
                         new ArrayList<>(this.requests));
        }

        int retained = this.save(ExecuteType.CYPHER_ASYNC, LARGE_ID);
        for (FixtureResponse unconfirmed : List.of(
                new FixtureResponse(200, taskBody(LARGE_ID, "running", 1000L, 0L)),
                new FixtureResponse(503, "{\"exception\":\"Unavailable\",\"message\":\"Try again\"}"),
                missing(LARGE_ID + 1L))) {
            this.task(LARGE_ID, "success", 6000L);
            this.detailsAfterDelete.put(LARGE_ID, unconfirmed);
            this.mvc.perform(delete(HISTORY + "/" + retained)).andExpect(status().isBadRequest());
            assertTrue(this.hasHistory(retained));
        }
        this.task(LARGE_ID, "success", 6000L);
        this.taskDeletes.put(LARGE_ID, legacyDeleteError(LARGE_ID + 1L));
        this.requests.clear();
        this.mvc.perform(delete(HISTORY + "/" + retained)).andExpect(status().isBadRequest());
        assertEquals(List.of("GET " + path, "DELETE " + path), new ArrayList<>(this.requests));
        assertTrue(this.hasHistory(retained));
    }

    @Test
    public void synchronousAndUnsubmittedHistoryDoesNotTouchTheServer() throws Exception {
        for (int row : List.of(this.save(ExecuteType.GREMLIN, LARGE_ID),
                               this.save(ExecuteType.CYPHER, LARGE_ID),
                               this.saveHistory(ExecuteType.CYPHER, 0L, ExecuteStatus.RUNNING).getId(),
                               this.saveHistory(ExecuteType.GREMLIN_ASYNC, 0L,
                                                ExecuteStatus.ASYNC_TASK_FAILED).getId(),
                               this.saveHistory(ExecuteType.CYPHER_ASYNC, 0L,
                                                ExecuteStatus.ASYNC_TASK_FAILED).getId(),
                               this.save(ExecuteType.GREMLIN_ASYNC, 0L),
                               this.save(ExecuteType.CYPHER_ASYNC, 0L))) {
            this.mvc.perform(get(HISTORY + "/" + row)).andExpect(status().isOk());
            this.mvc.perform(delete(HISTORY + "/" + row)).andExpect(status().isOk());
            assertFalse(this.hasHistory(row));
        }
        assertEquals(List.of(), new ArrayList<>(this.requests));
    }

    private int save(ExecuteType type, long asyncId) {
        return this.saveHistory(type, asyncId, ExecuteStatus.SUCCESS).getId();
    }

    private ExecuteHistory saveHistory(ExecuteType type, long asyncId, ExecuteStatus status) {
        return this.saveHistory(type, asyncId, status, AsyncTaskStatus.UNKNOWN);
    }

    private ExecuteHistory saveHistory(ExecuteType type, long asyncId, ExecuteStatus status,
                                       AsyncTaskStatus asyncStatus) {
        ExecuteHistory row = new ExecuteHistory(null, "DEFAULT", "test", asyncId, type,
                                                "query", "", status, asyncStatus, 500L, new Date());
        this.history.save(row);
        return row;
    }

    private boolean hasHistory(int id) {
        return this.jdbc.queryForObject("SELECT COUNT(*) FROM execute_history WHERE id = ?",
                                        Integer.class, id) == 1;
    }

    private void task(long id, String status, long duration) {
        this.taskDetails.put(id, new FixtureResponse(200, taskBody(id, status, 1000L, 1000L + duration)));
    }

    private void respond(HttpExchange exchange) throws IOException {
        String path = exchange.getRequestURI().getPath();
        String method = exchange.getRequestMethod();
        FixtureResponse response;
        if ("/versions".equals(path)) {
            response = new FixtureResponse(200, "{\"versions\":{\"api\":\"0.80\",\"core\":\"1.8.0\"}}");
        } else {
            this.requests.add(method + " " + exchange.getRequestURI());
            if (SERVER_TASKS.equals(path)) {
                response = new FixtureResponse(200,
                        "{\"tasks\":[" + String.join(",", this.taskDetails.values().stream()
                                                             .map(FixtureResponse::body).toList()) + "]}");
            } else if (path.startsWith(SERVER_TASKS + "/")) {
                long id = Long.parseLong(path.substring(SERVER_TASKS.length() + 1));
                response = switch (method) {
                    case "PUT" -> new FixtureResponse(200, taskBody(id, "cancelled", 1000L, 2000L));
                    case "DELETE" -> this.deleteTask(id);
                    default -> this.taskDetails.getOrDefault(id, missing(id));
                };
            } else {
                response = new FixtureResponse(404, "{}");
            }
        }
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        byte[] payload = response.body().getBytes(StandardCharsets.UTF_8);
        exchange.sendResponseHeaders(response.status(), response.status() == 204 ? -1 : payload.length);
        try (var output = exchange.getResponseBody()) {
            output.write(payload);
        }
    }

    private FixtureResponse deleteTask(long id) {
        FixtureResponse response = this.taskDeletes.getOrDefault(id,
                this.taskDetails.containsKey(id) ? new FixtureResponse(204, "") : missing(id));
        FixtureResponse after = this.detailsAfterDelete.get(id);
        if (after != null) {
            this.taskDetails.put(id, after);
        }
        return response;
    }

    private static FixtureResponse legacyDeleteError(long id) {
        return new FixtureResponse(400,
                "{\"exception\":\"class java.lang.IllegalArgumentException\",\"message\":\"" +
                "There is no task with id '" + id + "'\"}");
    }

    private static FixtureResponse missing(long id) {
        return missing(id, NOT_FOUND);
    }

    private static FixtureResponse missing(long id, String exception) {
        return new FixtureResponse(404, "{\"exception\":\"" + exception +
                                        "\",\"message\":\"Can't find task with id '" + id + "'\"}");
    }

    private static String taskBody(long id, String status, long create, long update) {
        return "{\"id\":" + id + ",\"task_type\":\"gremlin\",\"task_name\":\"query\"," +
               "\"task_status\":\"" + status + "\",\"task_create\":" + create +
               ",\"task_update\":" + update + "}";
    }

    private record FixtureResponse(int status, String body) {
    }

    @SpringBootConfiguration
    @EnableAutoConfiguration
    @EnableTransactionManagement
    @MapperScan("org.apache.hugegraph.mapper.query")
    @Import({ExecuteHistoryService.class, MybatisPlusConfig.class})
    public static class TestConfiguration {

        @Bean
        public HugeConfig config() {
            HugeConfig config = mock(HugeConfig.class);
            when(config.get(HubbleOptions.EXECUTE_HISTORY_SHOW_LIMIT)).thenReturn(500);
            when(config.get(HubbleOptions.CLIENT_REQUEST_TIMEOUT)).thenReturn(60);
            when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
            return config;
        }
    }
}
