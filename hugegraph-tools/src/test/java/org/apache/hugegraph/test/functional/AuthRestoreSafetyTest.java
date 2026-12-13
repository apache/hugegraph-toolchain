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

import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicBoolean;

import org.apache.hugegraph.cmd.HugeGraphCommand;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.structure.auth.Belong;
import org.apache.hugegraph.structure.auth.User;
import org.apache.hugegraph.structure.constant.HugeType;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.After;
import org.junit.AssumptionViolatedException;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

public class AuthRestoreSafetyTest {

    private static final String CONFLICTING_USER = "fixture-existing-user";
    private static final String CONFLICTING_GROUP = "fixture-existing-group";
    private static final String NEW_USER = "fixture-new-user";
    private static final String PRIVATE_EMAIL = "fixture-value@example.invalid";
    private static final String PRIVATE_DESCRIPTION = "fixture-group-description";
    private static final String PRIVATE_PASSWORD = "fixture-password";
    private static final String USER_BACKUP_ID = "old-user";
    private static final String GROUP_BACKUP_ID = "old-group";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private final List<String> authWrites = Collections.synchronizedList(new ArrayList<>());
    private volatile Map<String, List<Map<String, String>>> existing = Map.of(
            "users", List.of(Map.of("id", "existing-user", "user_name", CONFLICTING_USER)),
            "groups", List.of(Map.of("id", "existing-group", "group_name", CONFLICTING_GROUP)));
    private HttpServer server;

    @Before
    public void startServer() throws IOException {
        this.server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        this.server.createContext("/", this::handle);
        this.server.start();
    }

    @After
    public void stopServer() {
        if (this.server != null) {
            this.server.stop(0);
        }
    }

    @Test
    public void testRequiresExplicitDisposableInstance() {
        for (String value : new String[]{null, "false", "TRUE", "1"}) {
            Assert.assertThrows(AssumptionViolatedException.class,
                                () -> AuthRestoreTest.requireDisposableInstance(value),
                                e -> Assert.assertContains("tools.test.disposable=true", e.getMessage()));
        }
        AuthRestoreTest.requireDisposableInstance("true");
    }

    @Test
    public void testStopReportsOnlyConflictTypesAndDoesNotWrite() throws IOException {
        Path fixture = this.writeFixture();
        Assert.assertThrows(IllegalStateException.class, () -> this.restore(fixture, "stop", "user,group"), e -> {
            String message = e.getMessage();
            Assert.assertContains("Restore conflict with STOP strategy", message);
            Assert.assertContains("users=1", message);
            Assert.assertContains("groups=1", message);
            for (String value : List.of(CONFLICTING_USER, CONFLICTING_GROUP, PRIVATE_EMAIL, PRIVATE_DESCRIPTION,
                                        PRIVATE_PASSWORD, USER_BACKUP_ID, GROUP_BACKUP_ID)) {
                Assert.assertFalse(message.contains(value));
            }
        });
        Assert.assertTrue(this.authWrites.isEmpty());
    }

    @Test
    public void testIgnoreRestoresOnlyNonConflictingData() throws IOException {
        this.restore(this.writeFixture(), "ignore", "user,group");
        Assert.assertEquals(Collections.singletonList(NEW_USER), this.authWrites);
    }

    @Test
    public void testConflictingTargetsAndDuplicateRelationshipsUseRemappedIds() throws IOException {
        this.existing = Map.of(
                "users", List.of(Map.of("id", "existing-user", "user_name", "stable-user"),
                                 Map.of("id", "existing-other-user", "user_name", "other-stable-user")),
                "groups", List.of(Map.of("id", "existing-group", "group_name", "stable-group")),
                "targets", List.of(Map.of("id", "existing-target", "target_name", "stable-target"),
                                   Map.of("id", "conflicting-target", "target_name", "different-target",
                                          "target_graph", "existing-graph")),
                "accesses", List.of(Map.of("id", "existing-access", "group", "existing-group",
                                            "target", "existing-target")),
                "belongs", List.of(Map.of("id", "existing-belong", "user", "existing-user",
                                           "group", "existing-group")));

        Path fixture = this.temporary.newFolder().toPath();
        writeRecords(fixture, HugeType.USER, List.of(Map.of("id", "old-user", "user_name", "stable-user"),
                                                    Map.of("id", "old-other-user", "user_name", "other-stable-user")));
        writeRecords(fixture, HugeType.GROUP, List.of(Map.of("id", "old-group", "group_name", "stable-group")));
        writeRecords(fixture, HugeType.TARGET, List.of(Map.of("id", "old-target", "target_name", "stable-target"),
                                                      Map.of("id", "old-conflicting-target",
                                                             "target_name", "different-target",
                                                             "target_graph", "backup-graph")));
        writeRecords(fixture, HugeType.ACCESS, List.of(Map.of("id", "old-access", "group", "old-group",
                                                              "target", "old-target")));
        writeRecords(fixture, HugeType.BELONG, List.of(Map.of("id", "old-belong", "user", "old-user",
                                                              "group", "old-group"),
                                                      Map.of("id", "old-new-belong", "user", "old-other-user",
                                                             "group", "old-group")));

        Assert.assertThrows(IllegalStateException.class, () -> this.restore(fixture, "stop", "all"), e -> {
            Assert.assertContains("targets=1", e.getMessage());
            Assert.assertContains("accesses=1", e.getMessage());
            Assert.assertContains("belongs=1", e.getMessage());
        });
        Assert.assertTrue(this.authWrites.isEmpty());

        this.restore(fixture, "ignore", "all");
        Assert.assertEquals(List.of("existing-other-user:existing-group"), this.authWrites);
    }

    @Test
    public void testCleanupContinuesAfterDeleteFailuresAndClosesClient() {
        Map<String, Map<String, String>> unrelated = cleanupRecords("unrelated");
        Map<String, Map<String, String>> owned = cleanupRecords("owned");
        Map<String, List<Map<String, String>>> seeded = new HashMap<>();
        unrelated.forEach((kind, record) -> seeded.put(kind, List.of(record, owned.get(kind))));
        this.existing = seeded;

        AtomicBoolean closed = new AtomicBoolean();
        try (HugeClient client = new HugeClient(HugeClient.builder(this.url(), "hugegraph")) {

            @Override
            public void close() {
                if (closed.compareAndSet(false, true)) {
                    super.close();
                }
            }
        }) {
            Throwable first = Assert.assertThrows(ServerException.class, () ->
                    AuthRestoreTest.cleanupOwnedAuth(client, "owned-user", "owned-group", "owned-target"));
            Assert.assertContains("Delete response failed for owned-access", first.getMessage());
            Assert.assertEquals(1, first.getSuppressed().length);
            Assert.assertContains("Delete response failed for owned-target", first.getSuppressed()[0].getMessage());
            Assert.assertTrue(closed.get());
        }
        Assert.assertEquals(List.of("owned-access", "owned-belong", "owned-target", "owned-group", "owned-user"),
                            this.authWrites);
        unrelated.forEach((kind, record) -> Assert.assertEquals(List.of(record), this.existing.get(kind)));
    }

    private static Map<String, Map<String, String>> cleanupRecords(String prefix) {
        String user = prefix + "-user";
        String group = prefix + "-group";
        String target = prefix + "-target";
        return Map.of("users", Map.of("id", user, "user_name", user),
                      "groups", Map.of("id", group, "group_name", group),
                      "targets", Map.of("id", target, "target_name", target),
                      "accesses", Map.of("id", prefix + "-access", "group", group, "target", target),
                      "belongs", Map.of("id", prefix + "-belong", "user", user, "group", group));
    }

    private Path writeFixture() throws IOException {
        Path fixture = this.temporary.newFolder().toPath();
        writeRecords(fixture, HugeType.USER, List.of(Map.of("id", USER_BACKUP_ID, "user_name", CONFLICTING_USER,
                                                           "user_email", PRIVATE_EMAIL,
                                                           "user_password", PRIVATE_PASSWORD),
                                                    Map.of("id", "old-new-user", "user_name", NEW_USER)));
        writeRecords(fixture, HugeType.GROUP, List.of(Map.of("id", GROUP_BACKUP_ID, "group_name", CONFLICTING_GROUP,
                                                            "group_description", PRIVATE_DESCRIPTION)));
        return fixture;
    }

    private static void writeRecords(Path fixture, HugeType type, List<Map<String, String>> records)
                                     throws IOException {
        Files.write(fixture.resolve(type.string()), records.stream().map(JsonUtil::toJson).toList());
    }

    private String url() {
        return "http://127.0.0.1:" + this.server.getAddress().getPort();
    }

    private void restore(Path fixture, String strategy, String types) {
        HugeGraphCommand.main(new String[]{"--throw-mode", "true", "--url", this.url(),
                                           "auth-restore", "--directory", fixture.toString(),
                                           "--types", types, "--init-password", PRIVATE_PASSWORD,
                                           "--strategy", strategy});
    }

    private void handle(HttpExchange exchange) throws IOException {
        try (HttpExchange request = exchange) {
            String path = request.getRequestURI().getPath();
            String method = request.getRequestMethod();
            String kind = path.substring(path.lastIndexOf('/') + 1);
            String response;
            int status = 200;
            if (path.equals("/versions") && method.equals("GET")) {
                response = "{\"versions\":{\"core\":\"1.8.0\",\"api\":\"0.71\"}}";
            } else if (path.endsWith("/auth/" + kind) && method.equals("GET") && this.existing.containsKey(kind)) {
                response = JsonUtil.toJson(Map.of(kind, this.existing.get(kind)));
            } else if (path.endsWith("/auth/users") && method.equals("POST")) {
                String body = new String(request.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
                this.authWrites.add(JsonUtil.fromJson(body, User.class).name());
                response = "{\"id\":\"created-user\",\"user_name\":\"" + NEW_USER + "\"}";
                status = 201;
            } else if (path.endsWith("/auth/belongs") && method.equals("POST")) {
                String body = new String(request.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
                Belong belong = JsonUtil.fromJson(body, Belong.class);
                this.authWrites.add(belong.user() + ":" + belong.group());
                response = "{\"id\":\"created-belong\"}";
                status = 201;
            } else if (method.equals("DELETE") && path.contains("/auth/")) {
                this.delete(request, path.substring(0, path.lastIndexOf('/')), kind);
                return;
            } else {
                if (!method.equals("GET")) {
                    this.authWrites.add(method + " " + path);
                }
                response = "{\"message\":\"Unexpected fixture request\"}";
                status = 404;
            }
            byte[] body = response.getBytes(StandardCharsets.UTF_8);
            request.getResponseHeaders().set("Content-Type", "application/json");
            request.sendResponseHeaders(status, body.length);
            request.getResponseBody().write(body);
        }
    }

    private void delete(HttpExchange request, String collectionPath, String id) throws IOException {
        String kind = collectionPath.substring(collectionPath.lastIndexOf('/') + 1);
        this.authWrites.add(id);
        Map<String, List<Map<String, String>>> remaining = new HashMap<>(this.existing);
        remaining.computeIfPresent(kind, (key, records) -> records.stream()
                                                                 .filter(record -> !id.equals(record.get("id")))
                                                                 .toList());
        this.existing = remaining;

        // A server error can arrive after the deletion has taken effect.
        if (id.equals("owned-access") || id.equals("owned-target")) {
            byte[] body = JsonUtil.toJson(Map.of("message", "Delete response failed for " + id))
                                  .getBytes(StandardCharsets.UTF_8);
            request.getResponseHeaders().set("Content-Type", "application/json");
            request.sendResponseHeaders(400, body.length);
            request.getResponseBody().write(body);
        } else {
            request.sendResponseHeaders(204, -1);
        }
    }
}
