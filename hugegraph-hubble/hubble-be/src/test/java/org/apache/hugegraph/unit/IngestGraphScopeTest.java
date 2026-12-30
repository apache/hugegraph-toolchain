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

package org.apache.hugegraph.unit;

import java.util.List;

import org.apache.hugegraph.entity.enums.LoadStatus;
import org.apache.hugegraph.entity.load.JobManager;
import org.apache.hugegraph.entity.load.LoadTask;
import org.apache.hugegraph.mapper.load.JobManagerMapper;
import org.apache.hugegraph.mapper.load.LoadTaskMapper;
import org.apache.hugegraph.service.load.JobManagerService;
import org.apache.hugegraph.service.load.LoadTaskService;
import org.apache.ibatis.mapping.Environment;
import org.apache.ibatis.session.SqlSession;
import org.apache.ibatis.session.SqlSessionFactory;
import org.apache.ibatis.transaction.jdbc.JdbcTransactionFactory;
import org.junit.After;
import org.junit.Assert;
import org.junit.Before;
import org.junit.Test;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.embedded.EmbeddedDatabase;
import org.springframework.jdbc.datasource.embedded.EmbeddedDatabaseBuilder;
import org.springframework.jdbc.datasource.embedded.EmbeddedDatabaseType;
import org.springframework.test.util.ReflectionTestUtils;

import com.baomidou.mybatisplus.core.MybatisConfiguration;
import com.baomidou.mybatisplus.core.MybatisSqlSessionFactoryBuilder;

public class IngestGraphScopeTest {

    private EmbeddedDatabase database;
    private JdbcTemplate jdbc;
    private SqlSessionFactory sessions;

    @Before
    public void setup() {
        this.database = new EmbeddedDatabaseBuilder().generateUniqueName(true)
                                                     .setType(EmbeddedDatabaseType.H2)
                                                     .addScript("database/ingest-transaction-schema.sql")
                                                     .build();
        this.jdbc = new JdbcTemplate(this.database);
        Environment environment = new Environment("ingest-scope", new JdbcTransactionFactory(),
                                                  this.database);
        MybatisConfiguration configuration = new MybatisConfiguration(environment);
        configuration.setMapUnderscoreToCamelCase(true);
        configuration.addMapper(JobManagerMapper.class);
        configuration.addMapper(LoadTaskMapper.class);
        this.sessions = new MybatisSqlSessionFactoryBuilder().build(configuration);
    }

    @After
    public void teardown() {
        if (this.database != null) {
            this.database.shutdown();
        }
    }

    @Test
    public void testListJobsFiltersByGraphSpaceGraphAndJobIds() {
        this.insertJob(11, "space-a", "graph-a");
        this.insertJob(12, "space-a", "graph-a");
        this.insertJob(13, "space-a", "graph-b");
        this.insertJob(14, "space-b", "graph-a");
        this.insertJob(15, "space-a", "graph-a");

        try (SqlSession session = this.sessions.openSession()) {
            JobManagerService service = new JobManagerService();
            ReflectionTestUtils.setField(service, "mapper", session.getMapper(JobManagerMapper.class));
            List<JobManager> jobs = service.list("space-a", "graph-a", List.of(11, 12, 13, 14));

            Assert.assertEquals(List.of(11, 12), jobs.stream().map(JobManager::getId).sorted().toList());
        }
    }

    @Test
    public void testListLoadTasksFiltersByGraphSpaceGraphJobAndTaskIds() {
        this.insertTask(21, "space-a", "graph-a", 11);
        this.insertTask(22, "space-a", "graph-a", 11);
        // Reuse the job ID across scopes to exercise both graph predicates independently.
        this.insertTask(23, "space-a", "graph-b", 11);
        this.insertTask(24, "space-b", "graph-a", 11);
        this.insertTask(25, "space-a", "graph-a", 12);
        this.insertTask(26, "space-a", "graph-a", 11);

        try (SqlSession session = this.sessions.openSession()) {
            LoadTaskService service = new LoadTaskService();
            ReflectionTestUtils.setField(service, "mapper", session.getMapper(LoadTaskMapper.class));
            List<LoadTask> tasks = service.list("space-a", "graph-a", 11, List.of(21, 22, 23, 24, 25));

            Assert.assertEquals(List.of(21, 22), tasks.stream().map(LoadTask::getId).sorted().toList());
        }
    }

    private void insertJob(int id, String graphSpace, String graph) {
        this.jdbc.update("INSERT INTO job_manager (id, graphspace, graph, job_name, update_time, create_time) " +
                         "VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)",
                         id, graphSpace, graph, "job-" + id);
    }

    private void insertTask(int id, String graphSpace, String graph, int jobId) {
        this.jdbc.update("INSERT INTO load_task " +
                         "(id, graphspace, graph, job_id, file_id, file_name, options, vertices, edges, " +
                         "file_total_lines, load_status, file_read_lines, last_duration, curr_duration, create_time) " +
                         "VALUES (?, ?, ?, ?, ?, 'sample', '{}', '[]', '[]', 0, ?, 0, 0, 0, CURRENT_TIMESTAMP)",
                         id, graphSpace, graph, jobId, id, LoadStatus.SUCCEED.getValue());
    }
}
