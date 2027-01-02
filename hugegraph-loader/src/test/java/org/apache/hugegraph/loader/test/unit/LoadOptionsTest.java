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

import java.io.File;
import java.io.FileWriter;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.concurrent.TimeUnit;

import org.apache.log4j.AppenderSkeleton;
import org.apache.log4j.Level;
import org.apache.log4j.Logger;
import org.apache.log4j.spi.LoggingEvent;

import org.apache.hugegraph.loader.executor.LoadOptions;
import org.junit.Test;

import org.apache.hugegraph.testutil.Assert;

public class LoadOptionsTest {

    @Test
    public void testRetriesCanBeDisabled() throws Exception {
        File mapping = createTempMapping();
        try {
            String[] args = {"--file", mapping.getPath(), "--retry-times", "0",
                             "--batch-failure-fallback", "false"};
            assertParserExit(true, false, args);
            Assert.assertEquals(0, LoadOptions.parseOptions(args).retryTimes);
            Assert.assertFalse(LoadOptions.parseOptions(args).batchFailureFallback);
            Assert.assertFalse(LoadOptions.parseOptions(new String[]{
                    "--file", mapping.getPath(), "--retry-times", "0"
            }).batchFailureFallback);
            Assert.assertTrue(LoadOptions.parseOptions(new String[]{
                    "--file", mapping.getPath(), "--batch-failure-fallback", "true",
                    "--retry-times", "0"
            }).batchFailureFallback);
            Assert.assertTrue(LoadOptions.parseOptions(new String[]{
                    "--file", mapping.getPath(), "--retry-times", "2"
            }).batchFailureFallback);
            Assert.assertFalse(LoadOptions.parseOptions(new String[]{
                    "--file", mapping.getPath(), "--batch-failure-fallback", "false"
            }).batchFailureFallback);
            Assert.assertEquals(3, new LoadOptions().retryTimes);
            Assert.assertTrue(new LoadOptions().batchFailureFallback);
            assertParserExit(false, "--file", mapping.getPath(), "--retry-times", "-1");
        } finally {
            mapping.delete();
        }
    }

    @Test
    public void testInvalidArgumentsExitNonzeroAndHelpExitsZero() throws Exception {
        File mapping = createTempMapping();
        try {
            assertParserExit(false, "--file", mapping.getPath(),
                             "--port", "not-an-integer");
            assertParserExit(false, "--unknown-option");
            assertParserExit(false);
            assertParserExit(false, "--file");
            assertParserExit(true, "--help");
            assertParserExit(true, "-help");
        } finally {
            mapping.delete();
        }
    }

    private static void assertParserExit(boolean help, String... args) throws Exception {
        assertParserExit(help, true, args);
    }

    @Test
    public void testRequiredMappingOptionUsesDefaults() throws Exception {
        File mapping = createTempMapping();
        try {
            assertParserExit(true, false, "--file", mapping.getPath());
            LoadOptions options = LoadOptions.parseOptions(new String[]{"--file", mapping.getPath()});
            Assert.assertEquals(mapping.getPath(), options.file);
            Assert.assertEquals("hugegraph", options.graph);
            Assert.assertEquals("http://localhost", options.host);
        } finally {
            mapping.delete();
        }
    }

    @Test
    public void testResponseFileOptions() throws Exception {
        File mapping = createTempMapping();
        File arguments = File.createTempFile("loader arguments-", ".args", new File("."));
        try {
            Files.write(arguments.toPath(), Arrays.asList("--file", mapping.getPath(),
                                                         "--graph", "response-file-graph",
                                                         "--parser-threads", "2"),
                        StandardCharsets.UTF_8);
            String[] args = new String[]{"@" + arguments.getPath()};
            assertParserExit(true, false, args);
            LoadOptions options = LoadOptions.parseOptions(args);
            Assert.assertEquals(mapping.getPath(), options.file);
            Assert.assertEquals("response-file-graph", options.graph);
            Assert.assertEquals(2, options.parseThreads);
        } finally {
            arguments.delete();
            mapping.delete();
        }
    }

    @Test
    public void testInvalidResponseFileOptionsExitNonzero() throws Exception {
        File mapping = createTempMapping();
        File arguments = File.createTempFile("loader-invalid-", ".args", new File("."));
        try {
            Files.write(arguments.toPath(), Arrays.asList("--graph", "missing-mapping"),
                        StandardCharsets.UTF_8);
            assertParserExit(false, "@" + arguments.getPath());
            Files.write(arguments.toPath(), Arrays.asList("--file", mapping.getPath(),
                                                         "--port", "not-an-integer"),
                        StandardCharsets.UTF_8);
            assertParserExit(false, "@" + arguments.getPath());
        } finally {
            arguments.delete();
            mapping.delete();
        }
    }

    private static void assertParserExit(boolean success, boolean expectUsage,
                                         String... args) throws Exception {
        List<String> command = new ArrayList<>();
        command.add(new File(System.getProperty("java.home"), "bin/java").getPath());
        command.add("-Xmx128m");
        command.add("-cp");
        command.add(System.getProperty("surefire.test.class.path",
                                       System.getProperty("java.class.path")));
        command.add(ParserProcess.class.getName());
        command.addAll(Arrays.asList(args));
        File output = File.createTempFile("loader-parser-", ".log");
        Process process = new ProcessBuilder(command).redirectErrorStream(true)
                                                     .redirectOutput(output).start();
        try {
            Assert.assertTrue("Parser process timed out", process.waitFor(20, TimeUnit.SECONDS));
            String usage = new String(Files.readAllBytes(output.toPath()), StandardCharsets.UTF_8);
            if (expectUsage) {
                Assert.assertTrue(usage, usage.contains("Usage:") && usage.contains("--file"));
                Assert.assertFalse(usage, usage.contains("Parameter --parallel-count is deprecated"));
            } else {
                Assert.assertFalse(usage, usage.contains("Usage:"));
            }
            if (success) {
                Assert.assertEquals(0, process.exitValue());
            } else {
                Assert.assertTrue(usage, process.exitValue() != 0);
            }
        } finally {
            process.destroyForcibly();
            output.delete();
        }
    }

    public static class ParserProcess {

        public static void main(String[] args) {
            org.apache.log4j.BasicConfigurator.configure();
            LoadOptions.parseOptions(args);
        }
    }

    @Test
    public void testConnectionPoolAutoAdjustWithDefaultBatchThreads() throws Exception {
        int cpus = readStaticInt(LoadOptions.class, "CPUS");
        LoadOptions options = new LoadOptions();

        Assert.assertEquals(cpus * 4, options.maxConnections);
        Assert.assertEquals(cpus * 2, options.maxConnectionsPerRoute);
    }

    @Test
    public void testConnectionPoolAutoAdjustWithCustomBatchThreads() throws Exception {
        int cpus = readStaticInt(LoadOptions.class, "CPUS");
        int defaultMaxConn = readStaticInt(LoadOptions.class, "DEFAULT_MAX_CONNECTIONS");
        int defaultMaxConnPerRoute = readStaticInt(LoadOptions.class,
                                                  "DEFAULT_MAX_CONNECTIONS_PER_ROUTE");
        LoadOptions options = new LoadOptions();
        options.batchInsertThreads = 20;

        CapturingAppender appender = attachAppender();
        try {
            invokeAdjustConnectionPool(options);
        } finally {
            detachAppender(appender);
        }

        int expectedMaxConn = defaultMaxConn;
        int expectedMaxConnPerRoute = defaultMaxConnPerRoute;
        if (defaultMaxConn == cpus * 4 && defaultMaxConn < 80) {
            expectedMaxConn = 80;
        }
        if (defaultMaxConnPerRoute == cpus * 2 && defaultMaxConnPerRoute < 40) {
            expectedMaxConnPerRoute = 40;
        }

        Assert.assertEquals(expectedMaxConn, options.maxConnections);
        Assert.assertEquals(expectedMaxConnPerRoute, options.maxConnectionsPerRoute);
        if (expectedMaxConn == 80 || expectedMaxConnPerRoute == 40) {
            Assert.assertTrue(appender.contains("Auto adjusted max-conn"));
        }
    }

    @Test
    public void testConnectionPoolNoAdjustWithCustomMaxConn() throws Exception {
        LoadOptions options = new LoadOptions();
        options.batchInsertThreads = 20;
        options.maxConnections = 100;
        options.maxConnectionsPerRoute = 50;

        CapturingAppender appender = attachAppender();
        try {
            invokeAdjustConnectionPool(options);
        } finally {
            detachAppender(appender);
        }

        Assert.assertEquals(100, options.maxConnections);
        Assert.assertEquals(50, options.maxConnectionsPerRoute);
        Assert.assertFalse(appender.contains("Auto adjusted max-conn"));
    }

    @Test
    public void testParseThreadsMinValue() {
        LoadOptions.PositiveValidator validator =
                new LoadOptions.PositiveValidator();

        validator.validate("--parser-threads", "1");

        Assert.assertTrue(validateFails(validator, "--parser-threads", "0"));
        Assert.assertTrue(validateFails(validator, "--parser-threads", "-1"));
    }

    @Test
    public void testParseThreadsDefaultValue() throws Exception {
        int cpus = readStaticInt(LoadOptions.class, "CPUS");
        LoadOptions options = new LoadOptions();
        Assert.assertEquals(Math.max(2, cpus / 2), options.parseThreads);
    }

    @Test
    public void testDeprecatedParallelCountParameter() throws Exception {
        File mapping = createTempMapping();
        File arguments = File.createTempFile("loader-alias-", ".args", new File("."));
        try {
            for (boolean responseFile : new boolean[]{false, true}) {
                for (String name : new String[]{"--parallel-count", "--parser-threads"}) {
                    String[] args = new String[]{"--file", mapping.getPath(), name, "4"};
                    if (responseFile) {
                        Files.write(arguments.toPath(), Arrays.asList(args), StandardCharsets.UTF_8);
                        args = new String[]{"@" + arguments.getPath()};
                    }
                    CapturingAppender appender = attachAppender();
                    try {
                        LoadOptions options = LoadOptions.parseOptions(args);
                        Assert.assertEquals(4, options.parseThreads);
                        int warnings = appender.buffer.toString().split("deprecated", -1).length - 1;
                        Assert.assertEquals("--parallel-count".equals(name) ? 1 : 0, warnings);
                    } finally {
                        detachAppender(appender);
                    }
                }
            }
        } finally {
            arguments.delete();
            mapping.delete();
        }
    }

    @Test
    public void testDeprecatedParameterDoesNotWarnOnInvalidInputOrHelp() throws Exception {
        File mapping = createTempMapping();
        File arguments = File.createTempFile("loader-alias-exit-", ".args", new File("."));
        try {
            assertParserExit(false, "--file", mapping.getPath(), "--parallel-count", "0");
            assertParserExit(false, "--file", mapping.getPath(),
                             "--parallel-count", "4", "--port", "0");
            assertParserExit(true, "--help", "--parallel-count", "4");
            Files.write(arguments.toPath(), Arrays.asList("--file", mapping.getPath(),
                                                         "--parallel-count", "0"),
                        StandardCharsets.UTF_8);
            assertParserExit(false, "@" + arguments.getPath());
            Files.write(arguments.toPath(), Arrays.asList("--help", "--parallel-count", "4"),
                        StandardCharsets.UTF_8);
            assertParserExit(true, "@" + arguments.getPath());
        } finally {
            arguments.delete();
            mapping.delete();
        }
    }

    @Test
    public void testDumpParamsRedactsSensitiveValues() {
        LoadOptions options = new LoadOptions();
        options.password = "graph-password";
        options.trustStoreToken = "trust-store-password";
        options.token = "graph-jwt";
        options.pdToken = "pd-token";

        CapturingAppender appender = attachAppender();
        try {
            options.dumpParams();
        } finally {
            detachAppender(appender);
        }

        Assert.assertTrue(appender.contains("password=[REDACTED]"));
        Assert.assertTrue(appender.contains("trustStoreToken=[REDACTED]"));
        Assert.assertTrue(appender.contains("token=[REDACTED]"));
        Assert.assertTrue(appender.contains("pdToken=[REDACTED]"));
        Assert.assertTrue(appender.contains("graph=hugegraph"));
        Assert.assertTrue(appender.contains("host=localhost"));
        Assert.assertFalse(appender.contains("graph-password"));
        Assert.assertFalse(appender.contains("trust-store-password"));
        Assert.assertFalse(appender.contains("graph-jwt"));
        Assert.assertFalse(appender.contains("pd-token"));
    }

    private static int readStaticInt(Class<?> type, String name)
                                     throws Exception {
        Field field = type.getDeclaredField(name);
        field.setAccessible(true);
        return field.getInt(null);
    }

    private static void invokeAdjustConnectionPool(LoadOptions options)
                                                   throws Exception {
        Method method = LoadOptions.class
                                   .getDeclaredMethod("adjustConnectionPoolIfDefault",
                                                      LoadOptions.class);
        method.setAccessible(true);
        method.invoke(null, options);
    }

    private static boolean validateFails(LoadOptions.PositiveValidator validator,
                                         String name, String value) {
        try {
            validator.validate(name, value);
            return false;
        } catch (Exception ignored) {
            return true;
        }
    }

    private static File createTempMapping() throws Exception {
        File file = File.createTempFile("load-options-", ".json", new File("."));
        try (FileWriter writer = new FileWriter(file)) {
            writer.write("{\"version\":\"2.0\",\"structs\":[]}");
        }
        return file;
    }

    private static CapturingAppender attachAppender() {
        Logger logger = Logger.getLogger(LoadOptions.class.getName());
        CapturingAppender appender = new CapturingAppender();
        appender.setThreshold(Level.INFO);
        logger.addAppender(appender);
        return appender;
    }

    private static void detachAppender(CapturingAppender appender) {
        if (appender == null) {
            return;
        }
        Logger logger = Logger.getLogger(LoadOptions.class.getName());
        logger.removeAppender(appender);
    }

    private static final class CapturingAppender extends AppenderSkeleton {

        private final StringBuilder buffer = new StringBuilder();

        @Override
        protected void append(LoggingEvent event) {
            if (event == null || event.getRenderedMessage() == null) {
                return;
            }
            buffer.append(event.getRenderedMessage()).append('\n');
        }

        boolean contains(String text) {
            return this.buffer.toString().contains(text);
        }

        @Override
        public void close() {
            // No-op.
        }

        @Override
        public boolean requiresLayout() {
            return false;
        }
    }

}
