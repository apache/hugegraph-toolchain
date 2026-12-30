/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

package org.apache.hugegraph.service.query;

import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Timestamp;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;

import javax.sql.DataSource;

import org.apache.ibatis.executor.Executor;
import org.apache.ibatis.mapping.MappedStatement;
import org.apache.ibatis.mapping.SqlCommandType;
import org.apache.ibatis.plugin.Interceptor;
import org.apache.ibatis.plugin.Intercepts;
import org.apache.ibatis.plugin.Invocation;
import org.apache.ibatis.plugin.Signature;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.mybatis.spring.annotation.MapperScan;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.context.annotation.Bean;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.test.context.junit4.SpringRunner;
import org.springframework.transaction.annotation.EnableTransactionManagement;

import org.apache.hugegraph.entity.enums.ExecuteStatus;
import org.apache.hugegraph.entity.enums.ExecuteType;
import org.apache.hugegraph.mapper.query.ExecuteHistoryMapper;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.testutil.Assert;
import org.mockito.Mockito;

@RunWith(SpringRunner.class)
@SpringBootTest(classes = ExecuteHistoryRetentionTest.TestConfiguration.class,
                webEnvironment = SpringBootTest.WebEnvironment.NONE,
                properties = {
                    "spring.datasource.url=jdbc:h2:mem:execute-history-retention;" +
                    "DB_CLOSE_DELAY=-1;LOCK_TIMEOUT=10000",
                    "spring.datasource.driver-class-name=org.h2.Driver",
                    "spring.datasource.username=sa",
                    "spring.datasource.password=",
                    "spring.sql.init.mode=never",
                    "spring.datasource.hikari.maximum-pool-size=4",
                    "spring.autoconfigure.exclude=" +
                    "org.mybatis.spring.boot.autoconfigure.MybatisAutoConfiguration," +
                    "org.springframework.boot.autoconfigure.elasticsearch." +
                    "ElasticsearchClientAutoConfiguration," +
                    "org.springframework.boot.autoconfigure.elasticsearch." +
                    "ElasticsearchRestClientAutoConfiguration",
                    "mybatis-plus.configuration.map-underscore-to-camel-case=true",
                    "mybatis-plus.configuration.use-generated-keys=true",
                    "mybatis-plus.global-config.banner=false"
                })
public class ExecuteHistoryRetentionTest {

    private static final String SPACE = "DEFAULT";

    @Autowired
    private ExecuteHistoryService history;
    @Autowired
    private HugeConfig config;
    @Autowired
    private DataSource dataSource;
    @Autowired
    private RetentionDeleteInterceptor interceptor;

    private JdbcTemplate jdbc;

    @Before
    public void setup() {
        this.jdbc = new JdbcTemplate(this.dataSource);
        this.jdbc.execute("CREATE TABLE IF NOT EXISTS `execute_history` (" +
                          "`id` INT NOT NULL AUTO_INCREMENT, " +
                          "`conn_id` INT, " +
                          "`graphspace` VARCHAR(48) NOT NULL, " +
                          "`graph` VARCHAR(48) NOT NULL, " +
                          "`async_id` BIGINT NOT NULL, " +
                          "`execute_type` TINYINT NOT NULL, " +
                          "`content` VARCHAR(65535) NOT NULL, " +
                          "`text` VARCHAR(65535) NOT NULL, " +
                          "`execute_status` TINYINT NOT NULL, " +
                          "`failure_reason` VARCHAR(64) DEFAULT NULL, " +
                          "`async_status` TINYINT NOT NULL DEFAULT 0, " +
                          "`duration` BIGINT NOT NULL, " +
                          "`create_time` DATETIME(6) NOT NULL, " +
                          "PRIMARY KEY (`id`))");
        this.jdbc.execute("CREATE TABLE IF NOT EXISTS `execute_history_delete_scope` (" +
                          "`graphspace` VARCHAR(48) NOT NULL, `graph` VARCHAR(48) NOT NULL, " +
                          "PRIMARY KEY (`graphspace`, `graph`))");
        this.jdbc.update("DELETE FROM `execute_history`");
        this.jdbc.update("DELETE FROM `execute_history_delete_scope`");
    }

    @Test
    public void testKeepsNewestRowsPerGraphAndDeletesTheRest() {
        // A busy graph and a quiet one, interleaved in time
        for (int i = 0; i < 6; i++) {
            this.insert("busy", "busy-" + i, 1000L + (i * 1000L));
        }
        this.insert("quiet", "quiet-0", 1000L);
        this.insert("quiet", "quiet-1", 2000L);

        this.cleanup(2);

        // The quiet graph is untouched, the busy one keeps only the newest 2
        Assert.assertEquals(2, this.count("quiet"));
        Assert.assertEquals(2, this.count("busy"));
        List<String> kept = this.jdbc.queryForList(
                "SELECT `content` FROM `execute_history` " +
                "WHERE `graph` = 'busy' ORDER BY `create_time` DESC",
                String.class);
        Assert.assertEquals(2, kept.size());
        Assert.assertEquals("busy-5", kept.get(0));
        Assert.assertEquals("busy-4", kept.get(1));
    }

    @Test
    public void testKeepsEverythingWhenUnderTheLimit() {
        this.insert("small", "only-0", 1000L);
        this.insert("small", "only-1", 2000L);

        this.cleanup(500);

        Assert.assertEquals(2, this.count("small"));
    }

    @Test
    public void testDeletesExcessRowsInIndependentlyCommittedBatches() {
        for (int i = 0; i < 505; i++) {
            this.insert("busy", "busy-" + i, 1000L + i);
        }

        AtomicInteger remainingAfterFirstBatch = new AtomicInteger(-1);
        this.interceptor.beforeNextDelete.set(() -> this.interceptor.beforeNextDelete.set(
                () -> remainingAfterFirstBatch.set(this.countCommitted("busy"))));
        try {
            this.cleanup(2);
        } finally {
            this.interceptor.beforeNextDelete.set(null);
        }

        Assert.assertEquals(5, remainingAfterFirstBatch.get());
        Assert.assertEquals(List.of("busy-504", "busy-503"), this.kept(SPACE, "busy"));
    }

    @Test
    public void testKeepsNewestIdWithinEachGraphSpaceForEqualTimestamps() {
        this.insert("busy", "default-first", 1000L);
        this.insert("OTHER", "busy", "other-first", 1000L);
        this.insert("OTHER", "busy", "other-last", 1000L);
        this.insert("busy", "default-last", 1000L);

        this.cleanup(1);

        Assert.assertEquals(List.of("default-last"), this.kept(SPACE, "busy"));
        Assert.assertEquals(List.of("other-last"), this.kept("OTHER", "busy"));
    }

    @Test
    public void testZeroLimitPrunesEveryScope() {
        this.insert("busy", "default", 1000L);
        this.insert("OTHER", "busy", "other", 1000L);

        this.cleanup(0);

        Assert.assertTrue(this.kept(SPACE, "busy").isEmpty());
        Assert.assertTrue(this.kept("OTHER", "busy").isEmpty());
    }

    @Test
    public void testPendingSubmissionsNeitherConsumeRetentionSlotsNorGetDeleted() {
        this.insert("busy", "pending-gremlin", 1000L, ExecuteType.GREMLIN_ASYNC,
                    ExecuteStatus.ASYNC_TASK_RUNNING, 0L);
        this.insert("busy", "old", 2000L);
        this.insert("busy", "new", 3000L);
        this.insert("busy", "pending-cypher", 4000L, ExecuteType.CYPHER_ASYNC,
                    ExecuteStatus.ASYNC_TASK_RUNNING, 0L);

        this.cleanup(1);

        Assert.assertEquals(List.of("pending-cypher", "new", "pending-gremlin"),
                            this.kept(SPACE, "busy"));
    }

    @Test
    public void testZeroLimitPrunesOtherRowsAndPreviouslyPendingRowsAfterIdIsSaved() {
        this.insert("busy", "pending", 1000L, ExecuteType.CYPHER_ASYNC,
                    ExecuteStatus.ASYNC_TASK_RUNNING, 0L);
        this.insert("busy", "known-id", 2000L, ExecuteType.GREMLIN_ASYNC,
                    ExecuteStatus.ASYNC_TASK_RUNNING, Integer.MAX_VALUE + 1L);
        this.insert("busy", "failed", 3000L, ExecuteType.CYPHER_ASYNC,
                    ExecuteStatus.ASYNC_TASK_FAILED, 0L);
        this.insert("busy", "non-async", 4000L, ExecuteType.GREMLIN,
                    ExecuteStatus.ASYNC_TASK_RUNNING, 0L);

        this.cleanup(0);

        Assert.assertEquals(List.of("pending"), this.kept(SPACE, "busy"));
        this.jdbc.update("UPDATE `execute_history` SET `async_id` = ? WHERE `content` = ?",
                         Long.MAX_VALUE, "pending");

        this.cleanup(0);

        Assert.assertTrue(this.kept(SPACE, "busy").isEmpty());
    }

    @Test
    public void testCleanupRechecksRowsWhenManualDeleteCommitsBeforeTheBatch() throws Exception {
        for (int i = 0; i < 4; i++) {
            this.insert("busy", "busy-" + i, 1000L + i);
        }
        CountDownLatch readyToDelete = new CountDownLatch(1);
        CountDownLatch manuallyDeleted = new CountDownLatch(1);
        this.interceptor.beforeNextGuard.set(() -> {
            readyToDelete.countDown();
            Assert.assertTrue(manuallyDeleted.await(10, TimeUnit.SECONDS));
        });
        ExecutorService worker = Executors.newSingleThreadExecutor();
        try {
            Future<?> cleanup = worker.submit(() -> this.cleanup(2));
            Assert.assertTrue(readyToDelete.await(10, TimeUnit.SECONDS));
            this.manualDelete(SPACE, "busy", "busy-3");
            manuallyDeleted.countDown();
            cleanup.get(10, TimeUnit.SECONDS);
            Assert.assertEquals(List.of("busy-2", "busy-1"), this.kept(SPACE, "busy"));
        } finally {
            manuallyDeleted.countDown();
            this.interceptor.beforeNextGuard.set(null);
            worker.shutdownNow();
            Assert.assertTrue(worker.awaitTermination(10, TimeUnit.SECONDS));
        }
    }

    @Test
    public void testManualDeleteWaitsForSameScopeCleanupBlockedOnAnOldRow() throws Exception {
        for (int i = 0; i < 4; i++) {
            this.insert("busy", "busy-" + i, 1000L + i);
        }
        this.insert("OTHER", "busy", "unrelated", 1000L);
        this.jdbc.update("INSERT INTO `execute_history_delete_scope` VALUES (?, ?)", SPACE, "busy");
        ExecutorService workers = Executors.newFixedThreadPool(2);
        try (Connection oldest = this.dataSource.getConnection()) {
            oldest.setAutoCommit(false);
            try (PreparedStatement hold = oldest.prepareStatement(
                     "SELECT `id` FROM `execute_history` WHERE `content` = ? FOR UPDATE")) {
                hold.setString(1, "busy-0");
                try (ResultSet row = hold.executeQuery()) {
                    Assert.assertTrue(row.next());
                }
            }
            Future<?> scheduled = workers.submit(() -> this.cleanup(2));
            this.awaitBlockedStatement("delete from %execute_history%");
            Future<?> manual = workers.submit(() -> this.manualDelete(SPACE, "busy", "busy-3"));
            this.awaitBlockedStatement("merge into %execute_history_delete_scope%");

            // The retained row is still visible while cleanup waits on the locked oldest row.
            Assert.assertFalse(manual.isDone());
            Assert.assertEquals(4, this.count("busy"));
            this.manualDelete("OTHER", "busy", "unrelated");
            Assert.assertTrue(this.kept("OTHER", "busy").isEmpty());

            oldest.commit();
            scheduled.get(10, TimeUnit.SECONDS);
            manual.get(10, TimeUnit.SECONDS);
            Assert.assertEquals(List.of("busy-2"), this.kept(SPACE, "busy"));
        } finally {
            workers.shutdownNow();
            Assert.assertTrue(workers.awaitTermination(10, TimeUnit.SECONDS));
        }
    }

    private void awaitBlockedStatement(String statementPattern) throws InterruptedException {
        long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(10);
        while (System.nanoTime() < deadline) {
            Integer blocked = this.jdbc.queryForObject(
                    "SELECT COUNT(*) FROM INFORMATION_SCHEMA.SESSIONS " +
                    "WHERE BLOCKER_ID IS NOT NULL AND LOWER(EXECUTING_STATEMENT) LIKE ?",
                    Integer.class, statementPattern);
            if (blocked > 0) {
                return;
            }
            TimeUnit.MILLISECONDS.sleep(10);
        }
        Assert.fail("Statement did not wait for the expected lock: " + statementPattern);
    }

    private void cleanup(int limit) {
        Mockito.when(this.config.get(HubbleOptions.EXECUTE_HISTORY_SHOW_LIMIT)).thenReturn(limit);
        this.history.removeExceedLimit();
    }

    private void manualDelete(String space, String graph, String content) {
        int id = this.jdbc.queryForObject("SELECT `id` FROM `execute_history` WHERE `content` = ?",
                                          Integer.class, content);
        HugeClient client = Mockito.mock(HugeClient.class);
        Mockito.when(client.getGraphSpaceName()).thenReturn(space);
        Mockito.when(client.getGraphName()).thenReturn(graph);
        this.history.remove(client, id);
    }

    private List<String> kept(String space, String graph) {
        return this.jdbc.queryForList("SELECT `content` FROM `execute_history` " +
                                      "WHERE `graphspace` = ? AND `graph` = ? " +
                                      "ORDER BY `create_time` DESC, `id` DESC",
                                      String.class, space, graph);
    }

    private void insert(String graph, String content, long millis) {
        this.insert(SPACE, graph, content, millis);
    }

    private void insert(String space, String graph, String content, long millis) {
        this.insert(space, graph, content, millis, ExecuteType.ALGORITHM,
                    ExecuteStatus.SUCCESS, 0L);
    }

    private void insert(String graph, String content, long millis,
                        ExecuteType type, ExecuteStatus status, long taskId) {
        this.insert(SPACE, graph, content, millis, type, status, taskId);
    }

    private void insert(String space, String graph, String content, long millis,
                        ExecuteType type, ExecuteStatus status, long taskId) {
        this.jdbc.update("INSERT INTO `execute_history` " +
                         "(`graphspace`, `graph`, `async_id`, " +
                         "`execute_type`, `content`, `text`, " +
                         "`execute_status`, `async_status`, `duration`, " +
                         "`create_time`) VALUES (?, ?, ?, ?, ?, '', ?, 0, 0, ?)",
                         space, graph, taskId, type.getValue(), content,
                         status.getValue(), new Timestamp(millis));
    }

    private int count(String graph) {
        return this.jdbc.queryForObject(
                "SELECT COUNT(*) FROM `execute_history` " +
                "WHERE `graphspace` = ? AND `graph` = ?",
                Integer.class, SPACE, graph);
    }

    private int countCommitted(String graph) throws SQLException {
        // A direct connection sees committed rows, independent of Spring's current batch.
        try (Connection connection = this.dataSource.getConnection();
             PreparedStatement query = connection.prepareStatement(
                     "SELECT COUNT(*) FROM `execute_history` " +
                     "WHERE `graphspace` = ? AND `graph` = ?")) {
            query.setString(1, SPACE);
            query.setString(2, graph);
            try (ResultSet result = query.executeQuery()) {
                Assert.assertTrue(result.next());
                return result.getInt(1);
            }
        }
    }

    @SpringBootConfiguration
    @EnableAutoConfiguration
    @EnableTransactionManagement
    @MapperScan("org.apache.hugegraph.mapper.query")
    public static class TestConfiguration {

        @Bean
        public RetentionDeleteInterceptor retentionDeleteInterceptor() {
            return new RetentionDeleteInterceptor();
        }

        @Bean
        public HugeConfig hugeConfig() {
            return Mockito.mock(HugeConfig.class);
        }

        @Bean
        public ExecuteHistoryService executeHistoryService() {
            return new ExecuteHistoryService();
        }
    }

    @Intercepts(@Signature(type = Executor.class, method = "update",
                           args = {MappedStatement.class, Object.class}))
    public static class RetentionDeleteInterceptor implements Interceptor {

        private final AtomicReference<BeforeDelete> beforeNextDelete = new AtomicReference<>();
        private final AtomicReference<BeforeDelete> beforeNextGuard = new AtomicReference<>();

        @Override
        public Object intercept(Invocation invocation) throws Throwable {
            MappedStatement statement = (MappedStatement) invocation.getArgs()[0];
            String mapper = ExecuteHistoryMapper.class.getName() + ".";
            if (statement.getId().equals(mapper + "lockDeleteScope")) {
                this.awaitBefore(invocation, this.beforeNextGuard);
            } else if (statement.getSqlCommandType() == SqlCommandType.DELETE &&
                       statement.getId().startsWith(mapper)) {
                this.awaitBefore(invocation, this.beforeNextDelete);
            }
            return invocation.proceed();
        }

        private void awaitBefore(Invocation invocation, AtomicReference<BeforeDelete> callback)
                                 throws Exception {
            BeforeDelete action = callback.getAndSet(null);
            if (action != null) {
                ((Executor) invocation.getTarget()).getTransaction().getConnection();
                action.run();
            }
        }

        @FunctionalInterface
        private interface BeforeDelete {

            void run() throws Exception;
        }
    }
}
