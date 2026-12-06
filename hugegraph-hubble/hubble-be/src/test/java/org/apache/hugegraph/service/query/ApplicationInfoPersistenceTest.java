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

package org.apache.hugegraph.service.query;

import java.sql.Connection;
import java.sql.PreparedStatement;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.query.ApplicationInfoController;
import org.apache.hugegraph.entity.query.ApplicationInfo;
import org.apache.hugegraph.mapper.query.ApplicationInfoMapper;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.ibatis.executor.Executor;
import org.apache.ibatis.mapping.Environment;
import org.apache.ibatis.mapping.MappedStatement;
import org.apache.ibatis.plugin.Interceptor;
import org.apache.ibatis.plugin.Intercepts;
import org.apache.ibatis.plugin.Invocation;
import org.apache.ibatis.plugin.Signature;
import org.apache.ibatis.session.RowBounds;
import org.apache.ibatis.session.ResultHandler;
import org.apache.ibatis.session.SqlSessionFactory;
import org.apache.ibatis.transaction.jdbc.JdbcTransactionFactory;
import org.h2.jdbcx.JdbcDataSource;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.mybatis.spring.SqlSessionTemplate;
import org.mockito.Mockito;
import org.springframework.core.io.FileSystemResource;
import org.springframework.http.MediaType;
import org.springframework.jdbc.datasource.init.ResourceDatabasePopulator;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import com.baomidou.mybatisplus.core.MybatisConfiguration;
import com.baomidou.mybatisplus.core.MybatisSqlSessionFactoryBuilder;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

public class ApplicationInfoPersistenceTest {

    private static final String ENDPOINT = "/api/v1.3/graphspaces/{space}/graphs/{graph}/applications";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private final JdbcDataSource dataSource = new JdbcDataSource();

    private Connection database;

    @Before
    public void createMetadataDatabase() throws Exception {
        this.dataSource.setURL("jdbc:h2:file:" + this.temporary.getRoot().toPath().resolve("metadata") +
                               ";DB_CLOSE_ON_EXIT=FALSE");
        this.dataSource.setUser("sa");
        this.database = this.dataSource.getConnection();
        new ResourceDatabasePopulator(new FileSystemResource("src/main/resources/database/schema.sql"))
                .execute(this.dataSource);
    }

    @After
    public void closeMetadataDatabase() throws Exception {
        if (this.database != null) {
            this.database.close();
        }
    }

    @Test
    public void persistsDescriptionAndKeepsIndependentCompositeKeys() throws Exception {
        ApplicationInfoService service = this.service(null);
        MockMvc mvc = applicationApi(service);
        mvc.perform(post(ENDPOINT, "DEFAULT", "graph-a")
                    .contentType(MediaType.APPLICATION_JSON)
                    .content(payload("GENERAL", "\"First description\"", 1)))
           .andExpect(status().isOk())
           .andExpect(jsonPath("$.description").value("First description"));
        mvc.perform(get(ENDPOINT + "/consumer/GENERAL", "DEFAULT", "graph-a"))
           .andExpect(status().isOk())
           .andExpect(jsonPath("$.description").value("First description"));
        mvc.perform(post(ENDPOINT, "DEFAULT", "graph-a")
                    .contentType(MediaType.APPLICATION_JSON)
                    .content("""
                             {"app_name":"consumer","app_type":"GENERAL","count_query":"legacy-count",
                              "distribution_query":"legacy-distribution"}
                             """))
           .andExpect(status().isOk())
           .andExpect(jsonPath("$.description").value("First description"));
        this.database.close();
        this.database = this.dataSource.getConnection();
        mvc.perform(get(ENDPOINT + "/consumer/GENERAL", "DEFAULT", "graph-a"))
           .andExpect(status().isOk())
           .andExpect(jsonPath("$.description").value("First description"))
           .andExpect(jsonPath("$.count_query").value("legacy-count"));
        for (String graph : List.of("graph-a", "graph-b")) {
            mvc.perform(post(ENDPOINT, "DEFAULT", graph)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content(payload("CUSTOMIZED", "\"Adjacent setting\"", 2)))
               .andExpect(status().isOk());
        }

        mvc.perform(post(ENDPOINT, "DEFAULT", "graph-a")
                    .contentType(MediaType.APPLICATION_JSON)
                    .content(payload("GENERAL", "\"\"", 3)))
           .andExpect(status().isOk());
        mvc.perform(get(ENDPOINT + "/consumer/GENERAL", "DEFAULT", "graph-a"))
           .andExpect(status().isOk())
           .andExpect(jsonPath("$.description").value(""))
           .andExpect(jsonPath("$.count_query").value("count-3"))
           .andExpect(jsonPath("$.distribution_query").value("distribution-3"));

        mvc.perform(post(ENDPOINT, "DEFAULT", "graph-a")
                    .contentType(MediaType.APPLICATION_JSON)
                    .content(payload("GENERAL", "null", 4)))
           .andExpect(status().isOk());
        assertNull(service.query("test-DEFAULT-graph-a", "consumer", "GENERAL").get(0).getDescription());
        assertEquals("Adjacent setting",
                     service.query("test-DEFAULT-graph-a", "consumer", "CUSTOMIZED").get(0).getDescription());
        assertEquals("Adjacent setting",
                     service.query("test-DEFAULT-graph-b", "consumer", "CUSTOMIZED").get(0).getDescription());
    }

    @Test
    public void concurrentFirstSavesCommitACompleteSettingWithOneRow() throws Exception {
        int writers = 6;
        CountDownLatch enteredWrites = new CountDownLatch(writers);
        ApplicationInfoService service = this.service(new WriteBarrier(enteredWrites));
        MockMvc mvc = applicationApi(service);
        ExecutorService executor = Executors.newFixedThreadPool(writers);
        List<Future<?>> requests = new ArrayList<>();
        try (Connection first = this.dataSource.getConnection()) {
            // Hold the first insertion open so every HTTP save reaches its write against an uncommitted key.
            first.setAutoCommit(false);
            try (PreparedStatement insert = first.prepareStatement(
                    "INSERT INTO app_info (graph_name, app_name, app_type) VALUES (?, ?, ?)")) {
                insert.setString(1, "test-DEFAULT-graph-a");
                insert.setString(2, "consumer");
                insert.setString(3, "GENERAL");
                assertEquals(1, insert.executeUpdate());
            }
            for (int writer = 0; writer < writers; writer++) {
                int version = writer;
                requests.add(executor.submit(() -> {
                    mvc.perform(post(ENDPOINT, "DEFAULT", "graph-a")
                                .contentType(MediaType.APPLICATION_JSON)
                                .content(payload("GENERAL", "\"description-" + version + "\"", version)))
                       .andExpect(status().isOk())
                       .andExpect(jsonPath("$.count_query").value("count-" + version))
                       .andExpect(jsonPath("$.description").value("description-" + version));
                    return null;
                }));
            }
            assertTrue("Concurrent saves reached their writes", enteredWrites.await(10, TimeUnit.SECONDS));
            first.commit();
            for (Future<?> request : requests) {
                request.get(10, TimeUnit.SECONDS);
            }
        } finally {
            executor.shutdownNow();
        }

        List<ApplicationInfo> stored = service.query("test-DEFAULT-graph-a", "consumer", "GENERAL");
        assertEquals(1, stored.size());
        ApplicationInfo row = stored.get(0);
        String version = row.getCountQuery().substring("count-".length());
        assertEquals("distribution-" + version, row.getDistributionQuery());
        assertEquals("description-" + version, row.getDescription());
    }

    private ApplicationInfoService service(Interceptor interceptor) {
        MybatisConfiguration configuration = new MybatisConfiguration(new Environment(
                "app-info-test", new JdbcTransactionFactory(), this.dataSource));
        configuration.setMapUnderscoreToCamelCase(true);
        configuration.addMapper(ApplicationInfoMapper.class);
        if (interceptor != null) {
            configuration.addInterceptor(interceptor);
        }
        SqlSessionFactory factory = new MybatisSqlSessionFactoryBuilder().build(configuration);
        ApplicationInfoService service = new ApplicationInfoService();
        service.mapper = new SqlSessionTemplate(factory).getMapper(ApplicationInfoMapper.class);
        return service;
    }

    private static MockMvc applicationApi(ApplicationInfoService service) {
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.IDC)).thenReturn("test");
        ApplicationInfoController controller = new ApplicationInfoController();
        ReflectionTestUtils.setField(controller, "appInfoService", service);
        ReflectionTestUtils.setField(controller, "config", config);
        return MockMvcBuilders.standaloneSetup(controller).build();
    }

    private static String payload(String type, String description, int version) {
        return """
                {"app_name":"consumer","app_type":"%s","description":%s,
                 "count_query":"count-%d","distribution_query":"distribution-%d"}
                """.formatted(type, description, version, version);
    }

    @Intercepts({
        @Signature(type = Executor.class, method = "update", args = {MappedStatement.class, Object.class}),
        @Signature(type = Executor.class, method = "query",
                   args = {MappedStatement.class, Object.class, RowBounds.class, ResultHandler.class})
    })
    private record WriteBarrier(CountDownLatch enteredWrites) implements Interceptor {

        @Override
        public Object intercept(Invocation invocation) throws Throwable {
            MappedStatement statement = (MappedStatement) invocation.getArgs()[0];
            if (statement.getId().endsWith(".insertOrUpdateAppInfo") ||
                "update".equals(invocation.getMethod().getName())) {
                this.enteredWrites.countDown();
            }
            return invocation.proceed();
        }
    }
}
