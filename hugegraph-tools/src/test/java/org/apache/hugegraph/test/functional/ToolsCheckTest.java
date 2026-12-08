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

package org.apache.hugegraph.test.functional;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.io.PrintStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.TimeUnit;

import org.apache.hugegraph.base.HdfsDirectory;
import org.apache.hugegraph.cmd.HugeGraphCommand;
import org.apache.hugegraph.cmd.SubCommands;
import org.apache.hugegraph.constant.AuthRestoreConflictStrategy;
import org.apache.hugegraph.rest.ClientException;
import org.apache.hugegraph.structure.constant.GraphMode;
import org.apache.hugegraph.structure.constant.HugeType;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.ToolUtil;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.beust.jcommander.ParameterException;
import com.google.common.collect.ImmutableList;
import com.sun.net.httpserver.HttpServer;

public class ToolsCheckTest {

    @Rule
    public TemporaryFolder cliFiles = new TemporaryFolder();

    @Test
    public void testUrlValidatorAcceptsHighPorts() {
        SubCommands.UrlValidator validator = new SubCommands.UrlValidator();
        validator.validate("--url", "http://127.0.0.1:8080");
        validator.validate("--url", "http://127.0.0.1:60080");
        validator.validate("--url", "https://localhost:61080");
        validator.validate("--url", "http://127.0.0.1:65535");

        Assert.assertThrows(ParameterException.class, () -> {
            validator.validate("--url", "http://127.0.0.1:65536");
        });
        Assert.assertThrows(ParameterException.class, () -> {
            validator.validate("--url", "http://127.0.0.1:70000");
        });
    }

    @Test
    public void testAuthTypeDependenciesIgnoreCase() {
        SubCommands.AuthHugeTypeConverter converter =
                new SubCommands.AuthHugeTypeConverter();
        List<HugeType> types = converter.convert("USER,GROUP,BELONG");
        Assert.assertEquals(ImmutableList.of(HugeType.USER, HugeType.GROUP,
                                             HugeType.BELONG), types);

        Assert.assertThrows(IllegalArgumentException.class, () -> {
            converter.convert("belong");
        }, e -> {
            Assert.assertContains("then 'user' and 'group' are required",
                                  e.getMessage());
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            converter.convert("BELONG");
        }, e -> {
            Assert.assertContains("then 'user' and 'group' are required",
                                  e.getMessage());
        });
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            converter.convert("Access,group");
        }, e -> {
            Assert.assertContains("then 'group' and 'target' are required",
                                  e.getMessage());
        });
    }

    @Test
    public void testPositiveValidatorAcceptsLongValues() {
        SubCommands.PositiveValidator validator = new SubCommands.PositiveValidator();
        validator.validate("--retry", "3");
        // --limit and --task-id are long options
        validator.validate("--limit", "3000000000");

        Assert.assertThrows(ParameterException.class, () -> {
            validator.validate("--retry", "0");
        });
        Assert.assertThrows(ParameterException.class, () -> {
            validator.validate("--limit", "-3000000000");
        });
        for (String invalid : List.of("fixture-option-secret", "9223372036854775808")) {
            Assert.assertThrows(NumberFormatException.class, () -> {
                validator.validate("--limit", invalid);
            }, error -> {
                Assert.assertFalse(error.getMessage().contains(invalid));
                Assert.assertNull(error.getCause());
                Assert.assertContains("--limit requires a positive integer", error.getMessage());
            });
        }
    }

    @Test
    public void testPrintExceptionStackWithEmptyStdin() {
        InputStream previousIn = System.in;
        PrintStream previousErr = System.err;
        ByteArrayOutputStream err = new ByteArrayOutputStream();
        try {
            System.setIn(new ByteArrayInputStream(new byte[0]));
            System.setErr(new PrintStream(err, true, StandardCharsets.UTF_8));
            // No answer to read: keep the default 'n' and throw nothing
            ToolUtil.printOrThrow(new RuntimeException("test failure"), false);
        } finally {
            System.setIn(previousIn);
            System.setErr(previousErr);
        }
        Assert.assertFalse(err.toString(StandardCharsets.UTF_8)
                              .contains("java.lang.RuntimeException: test failure"));
    }

    @Test
    public void testManagerFailureRedactsCredentialsWithAndWithoutStack() throws Exception {
        // The HTTP trust-store check fails before the client can open a connection.
        String[] args = {"--url", "http://127.0.0.1:1", "--user", "fixture-cli-user",
                         "--password", "fixture-cli-password",
                         "--trust-store-file", "fixture-cli-store",
                         "--trust-store-password", "fixture-cli-store-password", "graph-list"};
        String normal = runFailingCommand("", args);
        String verbose = runFailingCommand("y\n", args);
        List<String> throwArgs = new ArrayList<>(List.of("--throw-mode", "true"));
        throwArgs.addAll(List.of(args));
        String uncaught = runFailingCommand("", throwArgs.toArray(String[]::new));

        for (String output : List.of(normal, verbose, uncaught)) {
            Assert.assertFalse(output.contains("fixture-cli-"));
            Assert.assertContains("graph-list", output);
            Assert.assertContains("GraphsManager", output);
            Assert.assertContains("TlsConfigurationException", output);
            Assert.assertContains("Use HTTPS with --trust-store-file.", output);
        }
        Assert.assertContains("ToolClient.<init>", verbose);
        Assert.assertContains("ToolClient.<init>", uncaught);
    }

    @Test
    public void testParserFailureDoesNotEchoInvalidUrl() throws Exception {
        String output = runFailingCommand("", "--throw-mode", "true",
                                          "--url", "http://fixture-url-user:fixture-url-secret@127.0.0.1:1",
                                          "graph-list");
        Assert.assertFalse(output.contains("fixture-url-"));
        Assert.assertContains("ParameterException", output);
        Assert.assertContains("Invalid --url. Expected a host and port", output);
    }

    @Test
    public void testParserKeepsTrustedOptionHints() throws Exception {
        String format = runFailingCommand("", "backup", "--format", "fixture-format-secret");
        Assert.assertFalse(format.contains("fixture-format-secret"));
        Assert.assertContains("Invalid --format. Expected one of [JSON, TEXT]", format);
        Assert.assertContains("hugegraph help backup", format);

        String required = runFailingCommand("", "graph-clear");
        Assert.assertContains("Missing required options:", required);
        Assert.assertContains("--confirm-message", required);
        Assert.assertContains("hugegraph help graph-clear", required);

        String unknown = runFailingCommand("", "--throw-mode", "true", "fixture-unknown-input");
        Assert.assertFalse(unknown.contains("fixture-unknown-input"));
        Assert.assertContains("MissingCommandException: Unknown command.", unknown);
    }

    @Test
    public void testParserKeepsNumericTypeAndFileExpectations() {
        assertSafeOptionHint("--task-id requires a positive integer.",
                             "task-get", "--task-id", "fixture-option-secret");
        assertSafeOptionHint("--retry requires a positive integer.", "backup", "--retry", "0");
        assertSafeOptionHint("Use 'all', 'schema', or a comma-separated list",
                             "backup", "--huge-types", "fixture-option-secret");
        assertSafeOptionHint("Invalid --file. Expected an existing readable file.",
                             "gremlin-execute", "--file", "fixture-option-secret");
        Assert.assertThrows(IllegalArgumentException.class, () -> {
            new HugeGraphCommand().parseCommand(new String[]{
                    "auth-backup", "--types", "fixture-option-secret"});
        }, error -> {
            Assert.assertFalse(error.getMessage().contains("fixture-option-secret"));
            Assert.assertContains("combination of [user,group,target,belong,access]", error.getMessage());
        });
    }

    @Test
    public void testEmptyHugeTypesKeepsConverterErrorCategory() {
        SubCommands.HugeTypeListConverter converter = new SubCommands.HugeTypeListConverter();
        for (String empty : new String[]{null, ""}) {
            Assert.assertThrows(IllegalArgumentException.class, () -> {
                converter.convert(empty);
            }, error -> Assert.assertContains("Use 'all', 'schema', or a comma-separated list", error.getMessage()));
        }
    }

    private static void assertSafeOptionHint(String hint, String... args) {
        Assert.assertThrows(ParameterException.class, () -> {
            new HugeGraphCommand().parseCommand(args);
        }, error -> {
            Assert.assertFalse(error.getMessage().contains("fixture-option-secret"));
            Assert.assertContains(hint, error.getMessage());
        });
    }

    @Test
    public void testManagerKeepsTrustedTlsConfigurationHints() throws Exception {
        String https = runFailingCommand("", "--url", "https://127.0.0.1:1",
                                         "--trust-store-file", "fixture-cli-store", "graph-list");
        Assert.assertFalse(https.contains("fixture-cli-store"));
        Assert.assertContains("HTTPS requires --trust-store-password when --trust-store-file is set.", https);

        String http = runFailingCommand("", "--url", "http://127.0.0.1:1",
                                        "--trust-store-password", "fixture-cli-password", "graph-list");
        Assert.assertFalse(http.contains("fixture-cli-password"));
        Assert.assertContains("Use HTTPS with --trust-store-password.", http);
    }

    @Test
    public void testManagerKeepsTrustedServerApiRange() throws Exception {
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/versions", exchange -> {
            byte[] response = ("{\"versions\":{\"version\":\"v1\"," +
                               "\"core\":\"0.9.0\",\"api\":\"0.20\"}}").getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().add("Content-Type", "application/json");
            exchange.sendResponseHeaders(200, response.length);
            try (OutputStream body = exchange.getResponseBody()) {
                body.write(response);
            }
        });
        server.start();
        try {
            String url = "http://127.0.0.1:" + server.getAddress().getPort();
            String output = runFailingCommand("y\n", "--url", url, "graph-list");
            Assert.assertContains("The server API version must be in [0.38, 0.81).", output);
            Assert.assertFalse(output.contains("0.20"));
        } finally {
            server.stop(0);
        }
    }

    @Test
    public void testMalformedBindingsAreRedactedWithAndWithoutStack() throws Exception {
        String[] command = {"gremlin-execute", "--bindings", "fixture-binding-secret"};
        List<String> throwArgs = new ArrayList<>(List.of("--throw-mode", "true"));
        throwArgs.addAll(List.of(command));
        for (String output : List.of(runFailingCommand("", command),
                                     runFailingCommand("y\n", command),
                                     runFailingCommand("", throwArgs.toArray(String[]::new)))) {
            Assert.assertFalse(output.contains("fixture-binding-secret"));
            Assert.assertContains("Invalid --bindings or --aliases", output);
            Assert.assertContains("comma-separated key=value pairs", output);
        }
    }

    @Test
    public void testMalformedGraphModeKeepsSafeHint() throws Exception {
        String input = "fixture-invalid-choice";
        assertSafeConverterOutput("Invalid --graph-mode. Expected one of [NONE, RESTORING, MERGING, LOADING].",
                                  "GraphModeConverter", input, "graph-mode-set", "--graph-mode", input);
    }

    @Test
    public void testMalformedAuthStrategyKeepsSafeHint() throws Exception {
        String input = "fixture-invalid-choice";
        assertSafeConverterOutput("Invalid --strategy. Expected 'stop' or 'ignore'.",
                                  "AuthStrategyConverter", input, "auth-restore", "--strategy", input);
    }

    @Test
    public void testGraphModeAndAuthStrategyKeepValidValues() {
        SubCommands.GraphModeConverter modes = new SubCommands.GraphModeConverter();
        for (GraphMode mode : GraphMode.values()) {
            Assert.assertEquals(mode, modes.convert(mode.name()));
        }
        SubCommands.AuthStrategyConverter strategies = new SubCommands.AuthStrategyConverter();
        for (AuthRestoreConflictStrategy strategy : AuthRestoreConflictStrategy.values()) {
            Assert.assertEquals(strategy, strategies.convert(strategy.string()));
        }
    }

    private void assertSafeConverterOutput(String hint, String converter, String input,
                                           String... args) throws Exception {
        List<String> throwArgs = new ArrayList<>(List.of("--throw-mode", "true"));
        throwArgs.addAll(List.of(args));
        String normal = runFailingCommand("", args);
        String verbose = runFailingCommand("y\n", args);
        String thrown = runFailingCommand("", throwArgs.toArray(String[]::new));
        for (String output : List.of(normal, verbose, thrown)) {
            Assert.assertFalse(output.contains(input));
            Assert.assertContains(hint, output);
        }
        for (String output : List.of(verbose, thrown)) {
            Assert.assertContains("java.lang.IllegalArgumentException", output);
            Assert.assertContains(converter + ".convert", output);
        }
    }

    @Test
    public void testDetailedManagerFailureOmitsCauseText() throws Exception {
        // TLS initialization opens this local path before connecting.
        Path trustStore = this.cliFiles.newFolder().toPath().resolve("fixture-cause-path");
        String output = runFailingCommand("y\n", "--url", "https://127.0.0.1:1",
                                          "--trust-store-file", trustStore.toString(),
                                          "--trust-store-password", "fixture-cause-password",
                                          "graph-list");
        Assert.assertFalse(output.contains("fixture-cause-"));
        Assert.assertContains("Failed to create RestClient instance", output);
        Assert.assertContains("FileNotFoundException", output);
        Assert.assertContains("AbstractRestClient.trustManagerForCertificates", output);
        Assert.assertContains("HugeClient.<init>", output);
    }

    @Test
    public void testMigrateFailureDoesNotEchoTargetUrl() throws Exception {
        String targetUrl = "https://fixture-target-user:fixture-target-secret@127.0.0.1:2";
        String output = runFailingCommand("", "--url", "http://127.0.0.1:1",
                                          "--graph", "source-graph",
                                          "--trust-store-file", "fixture-cli-store",
                                          "migrate", "--target-graph", "target-graph",
                                          "--target-url", targetUrl);
        Assert.assertFalse(output.contains("fixture-target-"));
        Assert.assertContains("Migrate graph 'source-graph' to graph 'target-graph'", output);
        Assert.assertContains("BackupManager", output);
        Assert.assertContains("Use HTTPS with --trust-store-file.", output);
    }

    @Test
    public void testMigrateTargetFailureNamesTargetTlsOptions() throws Exception {
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/", exchange -> {
            String response = switch (exchange.getRequestURI().getPath()) {
                case "/versions" -> "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.71\"}}";
                case "/graphspaces/DEFAULT/graphs/source-graph" ->
                        "{\"name\":\"source-graph\",\"backend\":\"memory\"}";
                case "/graphspaces/DEFAULT/graphs/source-graph/schema/propertykeys" -> "{\"propertykeys\":[]}";
                default -> null;
            };
            if (response == null) {
                exchange.sendResponseHeaders(404, -1);
                exchange.close();
                return;
            }
            byte[] body = response.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(200, body.length);
            try (OutputStream output = exchange.getResponseBody()) {
                output.write(body);
            }
        });
        server.start();
        try {
            String sourceUrl = "http://127.0.0.1:" + server.getAddress().getPort();
            String output = runFailingCommand("y\n", "--url", sourceUrl, "--graph", "source-graph",
                                              "migrate", "--huge-types", "property_key",
                                              "--target-url", "https://127.0.0.1:1",
                                              "--target-trust-store-file", "fixture-target-store");
            Assert.assertFalse(output.contains("fixture-target-store"));
            Assert.assertContains("GraphsManager", output);
            Assert.assertContains("HTTPS requires --target-trust-store-password when " +
                                  "--target-trust-store-file is set.", output);
        } finally {
            server.stop(0);
        }
    }

    private String runFailingCommand(String answer, String... args) throws IOException, InterruptedException {
        String java = Path.of(System.getProperty("java.home"), "bin", "java")
                          .toString();
        String classpath = System.getProperty("surefire.test.class.path",
                                              System.getProperty("java.class.path"));
        List<String> command = new ArrayList<>(List.of(java, "-classpath", classpath,
                                                       HugeGraphCommand.class.getName()));
        command.addAll(List.of(args));
        File directory = this.cliFiles.newFolder();
        Process process = new ProcessBuilder(command).directory(directory)
                                .redirectErrorStream(true).start();
        try {
            try (OutputStream input = process.getOutputStream()) {
                input.write(answer.getBytes(StandardCharsets.UTF_8));
            }
            Assert.assertTrue(process.waitFor(15, TimeUnit.SECONDS));
            Assert.assertTrue(process.exitValue() != 0);
            try (InputStream output = process.getInputStream()) {
                String console = new String(output.readAllBytes(), StandardCharsets.UTF_8);
                Path log = directory.toPath().resolve("logs/hugegraph-tools.log");
                return Files.isRegularFile(log) ? console + Files.readString(log) : console;
            }
        } finally {
            process.destroyForcibly();
        }
    }

    @Test
    public void testHdfsDirectoryKeepsCause() {
        HdfsDirectory directory = new HdfsDirectory(
                "nosuch:///backup",
                Collections.singletonMap("fs.default.name", "nosuch:///"));
        Assert.assertThrows(ClientException.class, directory::files, e -> {
            Assert.assertContains("Failed to access HDFS with configuration",
                                  e.getMessage());
            Assert.assertTrue(e.getCause() instanceof IOException);
        });
    }
}
