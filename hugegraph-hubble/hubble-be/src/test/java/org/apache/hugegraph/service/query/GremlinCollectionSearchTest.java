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

import java.net.URISyntaxException;
import java.net.URL;
import java.nio.file.Path;
import java.sql.Connection;
import java.sql.SQLException;
import java.util.Date;
import java.util.List;
import java.util.UUID;

import org.apache.hugegraph.config.MybatisPlusConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.query.GremlinCollection;
import org.apache.hugegraph.mapper.query.GremlinCollectionMapper;
import org.apache.ibatis.mapping.Environment;
import org.apache.ibatis.session.SqlSession;
import org.apache.ibatis.transaction.jdbc.JdbcTransactionFactory;
import org.h2.jdbcx.JdbcDataSource;
import org.junit.Assert;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.core.io.FileSystemResource;
import org.springframework.jdbc.datasource.init.ScriptUtils;
import org.springframework.test.util.ReflectionTestUtils;

import com.baomidou.mybatisplus.core.MybatisConfiguration;
import com.baomidou.mybatisplus.core.MybatisSqlSessionFactoryBuilder;
import com.baomidou.mybatisplus.core.metadata.IPage;

public class GremlinCollectionSearchTest {

    private static final String SPACE = "space";
    private static final String GRAPH = "graph";
    private static final String GREMLIN = "GREMLIN";
    private static final String QUERY = "rate%_!\\clip";

    @Test
    public void testLiteralSearchWithDefaultEscape() throws SQLException, URISyntaxException {
        this.verifySearch("");
    }

    @Test
    public void testLiteralSearchWithCustomDatabaseEscape()
           throws SQLException, URISyntaxException {
        this.verifySearch(";DEFAULT_ESCAPE=@");
    }

    private void verifySearch(String jdbcOptions) throws SQLException, URISyntaxException {
        JdbcDataSource dataSource = new JdbcDataSource();
        dataSource.setURL("jdbc:h2:mem:favorite-search-" + UUID.randomUUID() + jdbcOptions);
        try (Connection connection = dataSource.getConnection()) {
            ScriptUtils.executeSqlScript(connection, currentSchema());
            MybatisConfiguration configuration = new MybatisConfiguration();
            configuration.setEnvironment(new Environment("memory", new JdbcTransactionFactory(), dataSource));
            configuration.setMapUnderscoreToCamelCase(true);
            configuration.addInterceptor(new MybatisPlusConfig().paginationInterceptor());
            configuration.addMapper(GremlinCollectionMapper.class);

            try (SqlSession session = new MybatisSqlSessionFactoryBuilder().build(configuration).openSession(true)) {
                GremlinCollectionService service = new GremlinCollectionService();
                ReflectionTestUtils.setField(service, "mapper", session.getMapper(GremlinCollectionMapper.class));
                HugeClient client = Mockito.mock(HugeClient.class);
                Mockito.when(client.getGraphSpaceName()).thenReturn(SPACE);
                Mockito.when(client.getGraphName()).thenReturn(GRAPH);

                int content = save(service, SPACE, GRAPH, GREMLIN, "A content hit", "prefix " + QUERY, 2);
                int both = save(service, SPACE, GRAPH, GREMLIN, "B " + QUERY, QUERY + " suffix", 1);
                int name = save(service, SPACE, GRAPH, GREMLIN, "C " + QUERY, "ordinary text", 3);
                int decoy = save(service, SPACE, GRAPH, GREMLIN, "D rateXY!clip", "ordinary data", 4);
                save(service, SPACE, GRAPH, GREMLIN, "E RATE%_!\\clip", "ordinary text", 5);
                save(service, "another-space", GRAPH, GREMLIN, QUERY, QUERY, 6);
                save(service, SPACE, "another-graph", GREMLIN, QUERY, QUERY, 7);
                int cypher = save(service, SPACE, GRAPH, "CYPHER", QUERY, QUERY, 8);

                assertPage(service.list(client, QUERY, GREMLIN, null, null, 1, 2), 3, both, name);
                assertPage(service.list(client, QUERY, GREMLIN, null, null, 2, 2), 3, content);
                assertPage(service.list(client, QUERY, GREMLIN, true, null, 1, 2), 3, content, both);
                assertPage(service.list(client, QUERY, GREMLIN, false, null, 1, 2), 3, name, both);
                assertPage(service.list(client, QUERY, GREMLIN, null, true, 1, 2), 3, both, content);
                assertPage(service.list(client, QUERY, GREMLIN, null, false, 1, 2), 3, name, content);

                assertPage(service.list(client, "rate%", GREMLIN, null, null, 1, 3), 3, both, name, content);
                assertPage(service.list(client, "rate%_", GREMLIN, null, null, 1, 3), 3, both, name, content);
                assertPage(service.list(client, "rateXY", GREMLIN, null, null, 1, 3), 1, decoy);
                assertPage(service.list(client, QUERY, "CYPHER", null, null, 1, 3), 1, cypher);
            }
        }
    }

    private static FileSystemResource currentSchema() throws URISyntaxException {
        // Resolve from the main output so the legacy test schema cannot shadow it.
        URL classes = GremlinCollectionService.class.getProtectionDomain().getCodeSource().getLocation();
        return new FileSystemResource(Path.of(classes.toURI()).resolve("database/schema.sql"));
    }

    private static int save(GremlinCollectionService service, String graphSpace, String graph, String type,
                            String name, String content, int seconds) {
        GremlinCollection collection = GremlinCollection.builder()
                .graphSpace(graphSpace).graph(graph).type(type).name(name)
                .content(content).createTime(new Date(seconds * 1000L)).build();
        service.save(collection);
        return collection.getId();
    }

    private static void assertPage(IPage<GremlinCollection> page, long total, Integer... ids) {
        Assert.assertEquals(total, page.getTotal());
        Assert.assertEquals(List.of(ids), page.getRecords().stream().map(GremlinCollection::getId).toList());
    }
}
