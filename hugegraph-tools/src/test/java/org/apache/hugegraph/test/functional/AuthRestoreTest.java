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

import java.io.File;
import java.util.List;
import java.util.UUID;
import java.util.function.Predicate;
import java.util.function.Supplier;

import org.apache.hugegraph.cmd.HugeGraphCommand;
import org.apache.hugegraph.driver.AuthManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.structure.auth.AuthElement;
import org.apache.hugegraph.structure.constant.HugeType;
import org.apache.hugegraph.test.util.FileUtil;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;
import org.junit.After;
import org.junit.Assume;
import org.junit.BeforeClass;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import com.fasterxml.jackson.databind.node.ObjectNode;

public class AuthRestoreTest extends AuthTest {

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    private final String suffix = "_" + UUID.randomUUID().toString().replace("-", "");
    private final String userName = "test_user1" + this.suffix;
    private final String groupName = "test_group6" + this.suffix;
    private final String targetName = "test_target1" + this.suffix;
    private HugeClient client;
    private boolean ownUser;
    private boolean ownGroup;
    private boolean ownTarget;

    @BeforeClass
    public static void requireDisposableInstance() {
        requireDisposableInstance(System.getProperty("tools.test.disposable"));
    }

    static void requireDisposableInstance(String disposable) {
        Assume.assumeTrue("AuthRestoreTest writes users and authorization data; set " +
                          "tools.test.disposable=true only for a disposable server instance",
                          "true".equals(disposable));
    }

    @After
    public void cleanup() throws Throwable {
        if (this.client == null) {
            return;
        }
        CleanupFailures cleanup = new CleanupFailures();
        try {
            AuthManager auth = this.client.auth();
            Object user = this.ownUser ? cleanup.find(() -> this.userId(auth)) : null;
            Object group = this.ownGroup ? cleanup.find(() -> this.groupId(auth)) : null;
            Object target = this.ownTarget ? cleanup.find(() -> this.targetId(auth)) : null;
            if (group != null && target != null) {
                cleanup.run(() -> auth.listAccesses().stream()
                                      .filter(access -> group.equals(access.group()) && target.equals(access.target()))
                                      .forEach(access -> cleanup.run(() -> auth.deleteAccess(access.id()))));
            }
            if (user != null && group != null) {
                cleanup.run(() -> auth.listBelongs().stream()
                                      .filter(belong -> user.equals(belong.user()) && group.equals(belong.group()))
                                      .forEach(belong -> cleanup.run(() -> auth.deleteBelong(belong.id()))));
            }
            if (target != null) {
                cleanup.run(() -> auth.deleteTarget(target));
            }
            if (group != null) {
                cleanup.run(() -> auth.deleteGroup(group));
            }
            if (user != null) {
                cleanup.run(() -> auth.deleteUser(user));
            }
        } finally {
            cleanup.run(this.client::close);
        }
        cleanup.check();
    }

    @Test
    public void testAuthRestoreForAllType() {
        AuthManager auth = this.connect();
        Assert.assertNull(this.userId(auth));
        Assert.assertNull(this.groupId(auth));
        Assert.assertNull(this.targetId(auth));
        this.ownUser = true;
        this.ownGroup = true;
        this.ownTarget = true;
        this.loadNamedData(HugeType.USER, "auth_users.txt", "user_name", this.userName);
        this.loadNamedData(HugeType.TARGET, "auth_targets.txt", "target_name", this.targetName);
        this.loadNamedData(HugeType.GROUP, "auth_groups.txt", "group_name", this.groupName);
        this.loadData(HugeType.BELONG, this.readData("auth_belongs.txt"));
        this.loadData(HugeType.ACCESS, this.readData("auth_accesses.txt"));

        this.restore("all");

        Object user = this.userId(auth);
        Object group = this.groupId(auth);
        Object target = this.targetId(auth);
        Assert.assertNotNull(user);
        Assert.assertNotNull(group);
        Assert.assertNotNull(target);
        Assert.assertTrue(auth.listBelongs().stream()
                              .anyMatch(belong -> user.equals(belong.user()) && group.equals(belong.group())));
        Assert.assertTrue(auth.listAccesses().stream()
                              .anyMatch(access -> group.equals(access.group()) && target.equals(access.target())));
    }

    @Test
    public void testAuthRestoreForUser() {
        AuthManager auth = this.connect();
        Assert.assertNull(this.userId(auth));
        this.ownUser = true;
        this.loadNamedData(HugeType.USER, "auth_users.txt", "user_name", this.userName);

        this.restore("user");

        Assert.assertNotNull(this.userId(auth));
    }

    @Test
    public void testRestoreWithoutInitPassword() {
        String[] args = new String[]{
                "--throw-mode", "true",
                "--url", URL,
                "--user", USER_NAME,
                "--password", USER_PASSWORD,
                "auth-restore",
                "--types", "user",
                "--directory", this.temporary.getRoot().getAbsolutePath()
        };

        Assert.assertThrows(IllegalStateException.class, () -> {
            HugeGraphCommand.main(args);
        }, e -> {
            String msg = e.getMessage();
            Assert.assertTrue(msg.endsWith("The following option is required: [--init-password]"));
        });
    }

    @Test
    public void testAuthRestoreWithWrongDirectory() {
        String filePath = new File(this.temporary.getRoot(), "missing").getAbsolutePath();

        String[] args = new String[]{
                "--throw-mode", "true",
                "--url", URL,
                "--user", USER_NAME,
                "--password", USER_PASSWORD,
                "auth-restore",
                "--types", "user",
                "--strategy", "stop",
                "--init-password", "123456",
                "--directory", filePath
        };

        Assert.assertThrows(IllegalStateException.class, () -> {
            HugeGraphCommand.main(args);
        }, e -> {
            Assert.assertContains("The directory does not exist", e.getMessage());
        });
    }

    @Test
    public void testAuthRestoreWithWrongType() {
        String filePath = new File(this.temporary.getRoot(), "missing").getAbsolutePath();

        String[] args = new String[]{
                "--throw-mode", "true",
                "--url", URL,
                "--user", USER_NAME,
                "--password", USER_PASSWORD,
                "auth-restore",
                "--types", "user, test",
                "--strategy", "stop",
                "--init-password", "123456",
                "--directory", filePath
        };

        Assert.assertThrows(IllegalArgumentException.class, () -> {
            HugeGraphCommand.main(args);
        }, e -> {
            Assert.assertContains("valid value is 'all' or combination of " +
                                  "[user,group,target,belong,access]", e.getMessage());
        });
    }

    @Test
    public void testAuthRestoreByBelongWithoutDependency() {
        String filePath = new File(this.temporary.getRoot(), "missing").getAbsolutePath();

        String[] args = new String[]{
                "--throw-mode", "true",
                "--url", URL,
                "--user", USER_NAME,
                "--password", USER_PASSWORD,
                "auth-restore",
                "--types", "belong",
                "--strategy", "stop",
                "--init-password", "123456",
                "--directory", filePath
        };

        Assert.assertThrows(IllegalArgumentException.class, () -> {
            HugeGraphCommand.main(args);
        }, e -> {
            Assert.assertContains("if type contains 'belong' then " +
                                  "'user' and 'group' are required.", e.getMessage());
        });
    }

    @Test
    public void testAuthRestoreByAccessWithoutDependency() {
        String filePath = new File(this.temporary.getRoot(), "missing").getAbsolutePath();

        String[] args = new String[]{
                "--throw-mode", "true",
                "--url", URL,
                "--user", USER_NAME,
                "--password", USER_PASSWORD,
                "auth-restore",
                "--types", "access",
                "--strategy", "stop",
                "--init-password", "123456",
                "--directory", filePath
        };

        Assert.assertThrows(IllegalArgumentException.class, () -> {
            HugeGraphCommand.main(args);
        }, e -> {
            Assert.assertContains("if type contains 'access' then " +
                                  "'group' and 'target' are required.", e.getMessage());
        });
    }

    @Test
    public void testAuthRestoreWithWrongStrategy() {
        String filePath = new File(this.temporary.getRoot(), "missing").getAbsolutePath();

        String[] args = new String[]{
                "--throw-mode", "true",
                "--url", URL,
                "--user", USER_NAME,
                "--password", USER_PASSWORD,
                "auth-restore",
                "--types", "user",
                "--strategy", "test",
                "--init-password", "123456",
                "--directory", filePath
        };

        Assert.assertThrows(IllegalArgumentException.class, () -> {
            HugeGraphCommand.main(args);
        }, e -> {
            Assert.assertContains("Invalid --strategy 'test', valid " +
                                  "value is 'stop' or 'ignore", e.getMessage());
        });
    }

    private AuthManager connect() {
        this.client = HugeClient.builder(URL, GRAPH)
                                .configUser(USER_NAME, USER_PASSWORD)
                                .configTimeout(TIME_OUT)
                                .configSSL(TRUST_STORE_FILE, TRUST_STORE_PASSWORD)
                                .build();
        return this.client.auth();
    }

    private void restore(String types) {
        HugeGraphCommand.main(new String[]{"--throw-mode", "true", "--url", URL, "--graph", GRAPH,
                                           "--user", USER_NAME, "--password", USER_PASSWORD,
                                           "auth-restore", "--types", types,
                                           "--directory", this.temporary.getRoot().getAbsolutePath(),
                                           "--init-password", "123456"});
    }

    private Object userId(AuthManager auth) {
        return findId(auth.listUsers(), user -> this.userName.equals(user.name()));
    }

    private Object groupId(AuthManager auth) {
        return findId(auth.listGroups(), group -> this.groupName.equals(group.name()));
    }

    private Object targetId(AuthManager auth) {
        return findId(auth.listTargets(), target -> this.targetName.equals(target.name()));
    }

    private static <T extends AuthElement> Object findId(List<T> elements, Predicate<T> matches) {
        return elements.stream().filter(matches).map(AuthElement::id).findFirst().orElse(null);
    }

    private void loadNamedData(HugeType type, String dataFile, String nameField, String name) {
        List<String> records = this.readData(dataFile);
        records.replaceAll(record -> {
            ObjectNode data = JsonUtil.fromJson(record, ObjectNode.class);
            // Keep the backup ID so the relationship fixtures can reference it.
            data.put(nameField, name);
            return JsonUtil.toJson(data);
        });
        this.loadData(type, records);
    }

    private List<String> readData(String dataFile) {
        return FileUtil.readTestRestoreData(FileUtil.configPath(DEFAULT_TEST_URL + dataFile));
    }

    private void loadData(HugeType type, List<String> data) {
        String path = new File(this.temporary.getRoot(), type.string()).getAbsolutePath();
        FileUtil.writeTestRestoreData(path, data);
    }

    private static class CleanupFailures {

        private Throwable first;

        private <T> T find(Supplier<T> operation) {
            try {
                return operation.get();
            } catch (RuntimeException | AssertionError failure) {
                if (this.first == null) {
                    this.first = failure;
                } else if (this.first != failure) {
                    this.first.addSuppressed(failure);
                }
                return null;
            }
        }

        private void run(Runnable operation) {
            this.find(() -> {
                operation.run();
                return null;
            });
        }

        private void check() throws Throwable {
            if (this.first != null) {
                throw this.first;
            }
        }
    }
}
