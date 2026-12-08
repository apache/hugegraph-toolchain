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

package org.apache.hugegraph.loader.test.unit;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.lang.reflect.InvocationHandler;
import java.lang.reflect.Proxy;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.sql.Connection;
import java.sql.Driver;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.ResultSetMetaData;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.Properties;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.atomic.AtomicBoolean;

import org.apache.commons.lang3.exception.ExceptionUtils;
import org.apache.hadoop.conf.Configuration;
import org.apache.hadoop.fs.FSDataInputStream;
import org.apache.hadoop.fs.FileStatus;
import org.apache.hadoop.fs.FileSystem;
import org.apache.hadoop.fs.FilterFileSystem;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.loader.HugeGraphLoader;
import org.apache.hugegraph.loader.builder.SchemaCache;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.LoadMapping;
import org.apache.hugegraph.loader.reader.Readable;
import org.apache.hugegraph.loader.reader.file.FileLineFetcher;
import org.apache.hugegraph.loader.reader.hdfs.HDFSFileReader;
import org.apache.hugegraph.loader.reader.jdbc.Fetcher;
import org.apache.hugegraph.loader.reader.jdbc.JDBCFetcher;
import org.apache.hugegraph.loader.reader.jdbc.JDBCReader;
import org.apache.hugegraph.loader.source.SourceEndpoint;
import org.apache.hugegraph.loader.source.graph.GraphSource;
import org.apache.hugegraph.loader.source.hdfs.HDFSSource;
import org.apache.hugegraph.loader.source.jdbc.JDBCSource;
import org.apache.hugegraph.loader.source.kafka.KafkaSource;
import org.apache.hugegraph.loader.util.JsonUtil;
import org.apache.hugegraph.loader.util.LoadUtil;
import org.apache.hugegraph.loader.util.MappingUtil;
import org.apache.hugegraph.testutil.Assert;
import org.apache.log4j.AppenderSkeleton;
import org.apache.log4j.Logger;
import org.apache.log4j.spi.LoggingEvent;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.sun.net.httpserver.HttpServer;

public class SourceDiagnosticsTest {

    private static final String USER = "fixture-account-marker";
    private static final String SECRET = "fixture-credential-marker";
    private static final String FILTER = "fixture-query-marker";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    @Test
    public void testGraphSourceLogAndReplayUseSafeDescriptions() throws Exception {
        String peers = "http://" + USER + ":" + SECRET + "@pd.invalid:8686/path?token=" +
                       FILTER + "," + SECRET + ":8687";
        String graphInput = "{\"type\":\"graph\",\"graph\":\"people\",\"graphspace\":\"imports\"," +
                            "\"pd-peers\":\"" + peers + "\"," +
                            "\"username\":\"" + USER + "\",\"password\":\"" + SECRET + "\"," +
                            "\"selected_vertices\":[{\"label\":\"person\",\"query\":{\"name\":\"" + FILTER + "\"}}]}";
        LoadMapping mapping = MappingUtil.parse(mapping(graphInput));
        InputStruct struct = mapping.structs().get(0);
        GraphSource source = (GraphSource) struct.input();
        Assert.assertEquals(USER, source.getUsername());
        Assert.assertEquals(SECRET, source.getPassword());
        Assert.assertEquals(peers, source.getPdPeers());
        assertSafe(source.toString());
        Assert.assertContains("input-1", struct.toString());
        Assert.assertContains("graph=people", struct.toString());
        Assert.assertContains("pd=unavailable", struct.toString());
        assertSafe(struct.toString());

        LoadOptions options = new LoadOptions();
        options.file = this.temporary.newFile("mapping.json").getAbsolutePath();
        LoadContext context = LoadContext.forOffline(options, new SchemaCache(List.of(), List.of(), List.of()));
        try (CapturedLog log = new CapturedLog(LoadContext.class)) {
            context.failureLogger(struct);
            Assert.assertContains("Create failure logger for mapping", log.text());
            Assert.assertContains("input-1", log.text());
            assertSafe(log.text());
        } finally {
            context.close();
        }
        Path failureFile = Path.of(LoadUtil.getStructDirPrefix(options), "failure-data", "input-1.error");
        Files.createDirectories(failureFile.getParent());
        Files.writeString(failureFile, "local fixture data\n");
        InputStruct replay = mapping.structsForFailure(options).get(0);
        Assert.assertContains("input-1", replay.toString());
        Assert.assertContains("FILE(", replay.toString());
        Assert.assertContains("input-1.error", replay.toString());
        assertSafe(replay.toString());
    }

    @Test
    public void testGraphSourceSchemaReadErrorDoesNotExposeUpstreamDetails() throws Exception {
        assertGraphSchemaError("GET", "/graphs/people/schema/vertexlabels", "read graph source schema",
                               "graph=people", 503);
    }

    @Test
    public void testGraphTargetSchemaReadErrorDoesNotExposeUpstreamDetails() throws Exception {
        assertGraphSchemaError("GET", "/schema/propertykeys", "read graph target schema", null, 503);
    }

    @Test
    public void testGraphTargetSchemaWriteErrorDoesNotExposeUpstreamDetails() throws Exception {
        assertGraphSchemaError("POST", "/schema/vertexlabels", "write graph target schema", null, 409);
    }

    @Test
    public void testGraphSourceConnectionErrorDoesNotExposeUpstreamDetails() throws Exception {
        assertGraphSchemaError(null, null, "connect to graph source", "graph=people", 401);
    }

    @Test
    public void testGraphTargetConnectionErrorDoesNotExposeUpstreamDetails() throws Exception {
        assertGraphSchemaError("GET", "/versions", "connect to graph target", null, 401);
    }

    private void assertGraphSchemaError(String method, String requestPath, String operation, String source,
                                        int failureStatus) throws Exception {
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        AtomicBoolean failureRequested = new AtomicBoolean();
        AtomicBoolean sourceConnected = new AtomicBoolean();
        List<String> requests = new CopyOnWriteArrayList<>();
        server.createContext("/", exchange -> {
            String path = exchange.getRequestURI().getPath();
            String requestMethod = exchange.getRequestMethod();
            requests.add(requestMethod + " " + path);
            int status = 200;
            String response = "{}";
            if (sourceConnected.get() && requestMethod.equals(method) && path.endsWith(requestPath)) {
                failureRequested.set(true);
                status = failureStatus;
                response = JsonUtil.toJson(Map.of("message", USER, "cause", SECRET, "trace", List.of(FILTER)));
            } else if (path.equals("/versions")) {
                response = "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.74\"}}";
            } else if (path.endsWith("/mode")) {
                response = "{\"mode\":\"RESTORING\"}";
            } else if (path.endsWith("/schema/vertexlabels")) {
                response = "{\"vertexlabels\":[{\"id\":1,\"name\":\"person\",\"id_strategy\":\"AUTOMATIC\"}]}";
            } else if (path.endsWith("/schema/propertykeys")) {
                response = "{\"propertykeys\":[]}";
            } else if (!path.endsWith("/schema")) {
                status = 404;
            }
            byte[] body = response.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().add("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, body.length);
            try (exchange) {
                exchange.getResponseBody().write(body);
            }
        });
        server.start();
        try {
            LoadOptions options = new LoadOptions();
            options.host = "127.0.0.1";
            options.port = server.getAddress().getPort();
            options.file = this.temporary.newFile("graph-mapping.json").getAbsolutePath();
            GraphSource graphSource = new GraphSource() {
                @Override
                public HugeClient createHugeClient() {
                    if (method == null) {
                        failureRequested.set(true);
                        ServerException response = new ServerException(USER);
                        response.status(failureStatus);
                        throw new LoadException("Source connection failed " + SECRET, response);
                    }
                    HugeClient client = HugeClient.builder("http://127.0.0.1:" + options.port,
                                                           "DEFAULT", "people").build();
                    sourceConnected.set(true);
                    return client;
                }
            };
            graphSource.setGraph("people");
            graphSource.setGraphSpace("DEFAULT");
            InputStruct struct = new InputStruct(null, null);
            struct.input(graphSource);
            HugeGraphLoader loader = new HugeGraphLoader(options, new LoadMapping(List.of(struct)), false);
            try (CapturedLog log = new CapturedLog(HugeGraphLoader.class)) {
                Throwable error = Assert.assertThrows(LoadException.class, loader::load);
                Assert.assertTrue(error.getMessage() + "; requests: " + requests, failureRequested.get());
                assertSafe(log.text());
                assertSafe(ExceptionUtils.getStackTrace(error));
                Assert.assertContains(operation, error.getMessage());
                if (source != null) {
                    Assert.assertContains(source, error.getMessage());
                } else {
                    Assert.assertFalse(error.getMessage().contains("graph=people"));
                }
                Assert.assertContains("ServerException", error.getMessage());
                Assert.assertContains("HTTP " + failureStatus, error.getMessage());
                Assert.assertContains(error.getMessage(), log.text());
            } finally {
                Assert.assertThrows(LoadException.class, loader::shutdown);
            }
        } finally {
            server.stop(0);
        }
    }

    @Test
    public void testPeerDiagnosticsRequireUnambiguousEndpointLists() {
        Assert.assertEquals("pd.invalid:8686,[2001:db8::1]:8687",
                            SourceEndpoint.peers("pd.invalid:8686, http://[2001:db8::1]:8687"));
        Assert.assertEquals("pd.invalid:8686", SourceEndpoint.peers("http://" + USER + ":" + SECRET +
                                                                  "@pd.invalid:8686/path?" + FILTER + "#" + SECRET));
        for (String suffix : List.of("/path/", "?token=", "#fragment-", "/bad%zz-")) {
            String addresses = "http://pd.invalid:8686" + suffix + FILTER + "," + SECRET + ":8687";
            Assert.assertEquals("unavailable", SourceEndpoint.peers(addresses));
        }
        Assert.assertEquals("unavailable", SourceEndpoint.peers("http://" + USER + "," +
                                                                  SECRET + "@pd.invalid:8686"));
    }

    @Test
    public void testKafkaDiagnosticsSkipOnlyEmptyBootstrapEntries() {
        KafkaSource source = new KafkaSource();
        String addresses = ",127.0.0.1:9092, \t ,127.0.0.2:9093,";
        source.setBootstrapServer(addresses);
        Assert.assertEquals(addresses, source.getBootstrapServer());
        Assert.assertContains("brokers=127.0.0.1:9092,127.0.0.2:9093", source.description());
        Assert.assertEquals("unavailable", SourceEndpoint.peers(addresses));

        for (String invalid : List.of(", ,", "127.0.0.1:9092, bad endpoint,",
                                      "127.0.0.1:9092, \0 ,127.0.0.2:9093",
                                      "http://127.0.0.1:9092/path?" + FILTER + "," + SECRET + ":9093,")) {
            source.setBootstrapServer(invalid);
            Assert.assertContains("brokers=unavailable", source.description());
            assertSafe(source.description());
        }
    }

    @Test
    public void testRemoteFileAndKafkaDescriptionsOmitUriCredentials() {
        String authority = USER + ":" + SECRET + "@source.invalid:1234";
        String hdfs = "{\"type\":\"hdfs\",\"path\":\"hdfs://" + authority + "/fixture?token=" + SECRET + "\"}";
        String kafka = "{\"type\":\"kafka\",\"topic\":\"events\",\"bootstrap_server\":\"" + authority + "\"}";
        for (String input : List.of(hdfs, kafka)) {
            InputStruct struct = MappingUtil.parse(mapping(input)).structs().get(0);
            Assert.assertContains("source.invalid:1234", struct.toString());
            assertSafe(struct.toString());
            assertSafe(struct.input().toString());
        }
    }

    @Test
    public void testMappingDiagnosticsOmitInvalidInputPayload() {
        try (CapturedLog log = new CapturedLog(JsonUtil.class)) {
            assertMappingError("{\"password\":\"" + SECRET + "\"}", "expect 'type'");
            assertMappingError("{\"type\":\"jdbc\",\"password\":\"" + SECRET + "\"}", "expect 'vendor'");
            assertMappingError("{\"type\":\"" + SECRET + "\"}", "Invalid input 'type'");
            assertMappingError("{\"type\":\"graph\",\"batch_size\":\"" + SECRET + "\"}",
                               "Invalid options for GRAPH input at batch_size");
            assertMappingError("{\"type\":\"graph\",\"selected_vertices\":[{\"label\":{\"" + SECRET + "\":true}}]}",
                               "selected_vertices[0].label");
            assertMappingError("{\"type\":\"graph\",\"" + SECRET + "\":true}", "at <unknown field>");
            assertMappingDocumentError(mapping("{\"type\":\"graph\"}").replace("\"input-1\"", "{\"" + SECRET + "\":true}"),
                                       "structs[0].id");
            assertMappingDocumentError(mapping("{\"type\":\"graph\"}").replace("\"id\"", "\"" + SECRET + "\""),
                                       "structs[0].<unknown field>");
            assertMappingError("{\"type\":\"graph\",\"password\":" + SECRET + "}", "line 1, column");
            assertSafe(log.text());
        }
    }

    @Test
    public void testJdbcConnectionDiagnosticsKeepEndpointAndDriverErrorCode() throws SQLException {
        AtomicBoolean attempted = new AtomicBoolean();
        Driver driver = (Driver) Proxy.newProxyInstance(Driver.class.getClassLoader(), new Class<?>[]{Driver.class},
                (proxy, method, args) -> {
                    if (method.getName().equals("connect") && ((String) args[0]).startsWith("jdbc:loader-fixture:")) {
                        String url = (String) args[0];
                        Properties properties = (Properties) args[1];
                        attempted.set(true);
                        Assert.assertContains(SECRET, url);
                        Assert.assertEquals(USER, properties.getProperty("user"));
                        Assert.assertEquals(SECRET, properties.getProperty("password"));
                        throw new SQLException("Fixture failed for " + url, "08001", 0);
                    }
                    return null;
                });
        DriverManager.registerDriver(driver);
        try (CapturedLog log = new CapturedLog(Fetcher.class)) {
            JDBCSource source = jdbcSource("jdbc:loader-fixture://" + USER + ":" + SECRET + "@db.invalid:4321");
            Assert.assertContains("db.invalid:4321", source.toString());
            assertSafe(source.toString());
            Throwable failure = Assert.assertThrows(LoadException.class, () -> new JDBCReader(source));
            Assert.assertTrue(attempted.get());
            Assert.assertContains("db.invalid:4321", failure.getMessage());
            Assert.assertContains("SQL error code 0, SQLState 08001", failure.getMessage());
            assertSafe(ExceptionUtils.getStackTrace(failure));
            Assert.assertContains("Connect to database JDBC", log.text());
            Assert.assertContains("db.invalid:4321", log.text());
            assertSafe(log.text());
        } finally {
            DriverManager.deregisterDriver(driver);
        }
    }

    @Test
    public void testInvalidJdbcUrlIsAbsentFromDiagnostics() {
        for (String url : List.of("unqualified:" + SECRET, "jdbc:loader-fixture://[" + SECRET)) {
            JDBCSource source = jdbcSource(url);
            Throwable failure = Assert.assertThrows(LoadException.class, () -> new JDBCReader(source));
            Assert.assertContains("JDBC URL", failure.getMessage());
            Assert.assertContains("endpoint=unavailable", failure.getMessage());
            assertSafe(ExceptionUtils.getStackTrace(failure));
        }
    }

    @Test
    public void testJdbcQueryAndCleanupFailuresUseEndpointAndSqlCodes() throws SQLException {
        List<String> calls = new ArrayList<>();
        ResultSetMetaData metadata = proxy(ResultSetMetaData.class, (proxy, method, args) ->
                method.getName().equals("getColumnCount") ? 1 : "person");
        ResultSet result = proxy(ResultSet.class, (proxy, method, args) -> {
            switch (method.getName()) {
                case "getMetaData":
                    return metadata;
                case "next":
                    throw new SQLException("Fixture query failed for " + SECRET, "08001", 808);
                default:
                    return closeCall(method.getName(), "result", 811, calls);
            }
        });
        Statement statement = proxy(Statement.class, (proxy, method, args) -> {
            if (method.getName().equals("executeQuery")) {
                Assert.assertEquals("select * from people", args[0]);
                calls.add("query");
                return result;
            }
            return closeCall(method.getName(), "statement", 812, calls);
        });
        Connection connection = proxy(Connection.class, (proxy, method, args) -> {
            if (method.getName().equals("createStatement")) {
                return statement;
            }
            return closeCall(method.getName(), "connection", 813, calls);
        });
        Driver driver = proxy(Driver.class, (proxy, method, args) -> {
            if (method.getName().equals("connect") && ((String) args[0]).startsWith("jdbc:loader-fixture:")) {
                calls.add("connect");
                Assert.assertContains(SECRET, (String) args[0]);
                return connection;
            }
            return null;
        });
        DriverManager.registerDriver(driver);
        try (CapturedLog log = new CapturedLog(JDBCFetcher.class)) {
            JDBCReader reader = new JDBCReader(jdbcSource("jdbc:loader-fixture://" +
                                                          USER + ":" + SECRET + "@db.invalid:4321"));
            try {
                Throwable failure = Assert.assertThrows(LoadException.class, reader::hasNext);
                Assert.assertContains("execute JDBC query or read results", failure.getMessage());
                Assert.assertContains("SQL error code 808", failure.getMessage());
                Assert.assertContains("db.invalid:4321", failure.getMessage());
                assertSafe(ExceptionUtils.getStackTrace(failure));
            } finally {
                reader.close();
            }
            Assert.assertEquals(List.of("connect", "query", "result", "statement", "connection"), calls);
            for (int code : List.of(811, 812, 813)) {
                Assert.assertContains("SQL error code " + code, log.text());
            }
            Assert.assertContains("SQL error code 811, SQLState HY000", log.text());
            Assert.assertFalse(log.text().contains("SQL error code 812, SQLState"));
            Assert.assertFalse(log.text().contains("SQL error code 813, SQLState"));
            assertSafe(log.text());
        } finally {
            DriverManager.deregisterDriver(driver);
        }
    }

    @Test
    public void testOracleAndSqlServerDescriptionsRetainSimpleEndpoints() {
        String oracle = "jdbc:oracle:thin:@//ora.invalid:1521/service?password=" + SECRET;
        String sqlServer = "jdbc:sqlserver://mssql.invalid:1433;user=" + USER + ";password={" + SECRET + "}";
        for (String diagnostic : List.of(jdbcSource(oracle, "oracle").toString(),
                                        jdbcSource("jdbc:oracle:thin:@ora.invalid:1521", "oracle").toString())) {
            Assert.assertContains("ora.invalid:1521", diagnostic);
            assertSafe(diagnostic);
        }
        String sql = jdbcSource(sqlServer, "sqlserver").toString();
        Assert.assertContains("mssql.invalid:1433", sql);
        assertSafe(sql);
        String malformed = jdbcSource("jdbc:sqlserver://" + SECRET + ";wrong@db.invalid:1433", "sqlserver").toString();
        Assert.assertContains("endpoint=unavailable", malformed);
        assertSafe(malformed);
        String tns = jdbcSource("jdbc:oracle:thin:@(DESCRIPTION=(PASSWORD=" + SECRET + "))", "oracle").toString();
        Assert.assertContains("endpoint=unavailable", tns);
        assertSafe(tns);
    }

    @Test
    public void testHdfsInitializationAndOpenFailuresKeepOnlySafeEndpoint() throws Exception {
        HDFSSource source = this.hdfsSource();
        Throwable initFailure = Assert.assertThrows(LoadException.class, () -> new HDFSFileReader(source) {
            @Override
            public FileSystem getFileSystem(Configuration configuration) throws IOException {
                throw new IOException("Fixture init error " + SECRET);
            }
        });
        Assert.assertContains("initialize file system", initFailure.getMessage());
        Assert.assertContains("hdfs.invalid:9000", initFailure.getMessage());
        assertSafe(ExceptionUtils.getStackTrace(initFailure));

        HDFSFileReader reader = new HDFSFileReader(source) {
            @Override
            public FileSystem getFileSystem(Configuration configuration) {
                return new FilterFileSystem() {
                    @Override
                    public FileStatus getFileStatus(org.apache.hadoop.fs.Path path) {
                        Assert.assertContains(SECRET, path.toString());
                        return new FileStatus();
                    }

                    @Override
                    public FSDataInputStream open(org.apache.hadoop.fs.Path path) throws IOException {
                        Assert.assertContains(SECRET, path.toString());
                        throw new IOException("Fixture HDFS open error " + SECRET);
                    }

                    @Override
                    public void close() throws IOException {
                        throw new IOException("Fixture HDFS close error " + SECRET);
                    }
                };
            }
        };
        Throwable openFailure = Assert.assertThrows(LoadException.class, reader::split);
        Assert.assertContains("open stream", openFailure.getMessage());
        Assert.assertContains("file #1", openFailure.getMessage());
        Assert.assertContains("hdfs.invalid:9000", openFailure.getMessage());
        assertSafe(ExceptionUtils.getStackTrace(openFailure));
        try (CapturedLog log = new CapturedLog(HDFSFileReader.class)) {
            reader.closeFileSystem(reader.fileSystem());
            Assert.assertContains("Failed to close file system for HDFS(endpoint=hdfs.invalid:9000) (IOException)",
                                  log.text());
            assertSafe(log.text());
        }
    }

    @Test
    public void testUnqualifiedHdfsRootsRemainOpaqueInScanFailures() throws Exception {
        HDFSSource source = this.hdfsSource();
        for (String configuredRoot : List.of("/warehouse/" + SECRET, "warehouse/" + SECRET)) {
            source.path(configuredRoot);
            HDFSFileReader reader = new HDFSFileReader(source) {
                @Override
                public FileSystem getFileSystem(Configuration configuration) {
                    return new FilterFileSystem() {
                        @Override
                        public FileStatus getFileStatus(org.apache.hadoop.fs.Path path) throws IOException {
                            Assert.assertEquals(configuredRoot, path.toString());
                            throw new IOException("Fixture HDFS scan error " + SECRET);
                        }
                    };
                }
            };
            Throwable failure = Assert.assertThrows(LoadException.class, reader::split);
            Assert.assertContains("Failed to scan readable files", failure.getMessage());
            Assert.assertContains("HDFS(endpoint=unavailable)", failure.getMessage());
            assertSafe(ExceptionUtils.getStackTrace(failure));
            Assert.assertEquals(configuredRoot, source.path());
        }
    }

    @Test
    public void testHdfsStreamCloseWarningUsesSafeContext() throws IOException {
        HDFSSource source = this.hdfsSource();
        source.charset("unavailable-fixture-charset");
        Readable readable = proxy(Readable.class, (value, method, args) -> {
            if (method.getName().equals("diagnosticFileNumber")) {
                return 4;
            }
            return new ByteArrayInputStream(new byte[]{1}) {
                @Override
                public void close() throws IOException {
                    throw new IOException("Fixture stream close error " + SECRET);
                }
            };
        });
        try (CapturedLog log = new CapturedLog(FileLineFetcher.class)) {
            FileLineFetcher fetcher = new FileLineFetcher(source);
            Throwable failure = Assert.assertThrows(LoadException.class, () -> fetcher.openReader(readable));
            Assert.assertContains("UnsupportedEncodingException", failure.getMessage());
            Assert.assertContains("file #4", failure.getMessage());
            assertSafe(ExceptionUtils.getStackTrace(failure));
            Assert.assertContains("Failed to close file HDFS", log.text());
            Assert.assertContains("hdfs.invalid:9000", log.text());
            assertSafe(log.text());
        }
    }

    private HDFSSource hdfsSource() throws IOException {
        String config = this.temporary.newFile("core-site.xml").getAbsolutePath();
        String input = "{\"type\":\"hdfs\",\"format\":\"CSV\",\"path\":\"hdfs://" + USER + ":" + SECRET +
                       "@hdfs.invalid:9000/people.csv\",\"core_site_path\":\"" + config + "\"}";
        return (HDFSSource) MappingUtil.parse(mapping(input)).structs().get(0).input();
    }

    private static Object closeCall(String method, String resource, int code, List<String> calls) throws SQLException {
        if (method.equals("isClosed")) {
            return false;
        }
        if (method.equals("close")) {
            calls.add(resource);
            String state = code == 811 ? "HY000" : code == 812 ? "a0001" + SECRET : "ab123";
            throw new SQLException("Fixture close error " + SECRET, state, code);
        }
        return null;
    }

    private static <T> T proxy(Class<T> type, InvocationHandler handler) {
        return type.cast(Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type}, handler));
    }

    private static JDBCSource jdbcSource(String url) {
        return jdbcSource(url, "mysql");
    }

    private static JDBCSource jdbcSource(String url, String vendor) {
        String input = "{\"type\":\"jdbc\",\"vendor\":\"" + vendor + "\",\"driver\":\"java.sql.Driver\"," +
                       "\"url\":\"" + url + "\",\"database\":\"test\",\"table\":\"people\"," +
                       "\"username\":\"" + USER + "\",\"password\":\"" + SECRET + "\"}";
        return (JDBCSource) MappingUtil.parse(mapping(input)).structs().get(0).input();
    }

    private static void assertMappingError(String input, String detail) {
        assertMappingDocumentError(mapping(input), detail);
    }

    private static void assertMappingDocumentError(String json, String detail) {
        Throwable failure = Assert.assertThrows(RuntimeException.class, () -> MappingUtil.parse(json));
        String diagnostic = ExceptionUtils.getStackTrace(failure);
        Assert.assertContains(detail, diagnostic);
        assertSafe(diagnostic);
    }

    private static String mapping(String input) {
        return "{\"version\":\"2.0\",\"structs\":[{\"id\":\"input-1\",\"input\":" + input + "}]}";
    }

    private static void assertSafe(String text) {
        Assert.assertFalse(text.contains(USER) || text.contains(SECRET) || text.contains(FILTER));
    }

    private static final class CapturedLog extends AppenderSkeleton implements AutoCloseable {

        private final Logger logger;
        private final StringBuilder contents = new StringBuilder();

        private CapturedLog(Class<?> owner) {
            this.logger = Logger.getLogger(owner.getName());
            this.logger.addAppender(this);
        }

        @Override
        protected void append(LoggingEvent event) {
            this.contents.append(event.getRenderedMessage()).append('\n');
            String[] stack = event.getThrowableStrRep();
            if (stack != null) {
                this.contents.append(String.join("\n", stack)).append('\n');
            }
        }

        private String text() {
            return this.contents.toString();
        }

        @Override
        public void close() {
            this.logger.removeAppender(this);
        }

        @Override
        public boolean requiresLayout() {
            return false;
        }
    }
}
