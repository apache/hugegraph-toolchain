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

import java.lang.reflect.InvocationHandler;
import java.lang.reflect.Proxy;
import java.nio.file.FileAlreadyExistsException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.sql.Connection;
import java.sql.Driver;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;

import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.test.functional.DBUtil;
import org.apache.hugegraph.loader.test.functional.FileUtil;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class FixtureOwnershipTest {

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    @Test
    public void testExistingFixtureIsNotAdopted() throws Exception {
        Path directory = this.temporary.newFolder("files").toPath();
        Path sentinel = Files.writeString(directory.resolve("sentinel.txt"), "owned elsewhere");

        Assert.assertThrows(FileAlreadyExistsException.class,
                            () -> new FileUtil(directory.toString()));

        Assert.assertEquals("owned elsewhere", Files.readString(sentinel));
    }

    @Test
    public void testOwnedFixtureIsRemoved() throws Exception {
        Path parent = this.temporary.getRoot().toPath();
        Path sentinel = Files.writeString(parent.resolve("sentinel.txt"), "owned elsewhere");
        Path directory = parent.resolve("files");
        FileUtil fixture = new FileUtil(directory.toString());
        fixture.write("person.csv", "name", "Alice");

        fixture.delete();

        Assert.assertFalse(Files.exists(directory));
        Assert.assertEquals("owned elsewhere", Files.readString(sentinel));
    }

    @Test
    public void testExistingDatabaseIsNotDropped() throws SQLException {
        assertFixtureCleanup(true, List.of("CREATE DATABASE `fixture`;", "close"));
    }

    @Test
    public void testCreatedDatabaseIsDroppedWhenStatementCloseFails() throws SQLException {
        assertFixtureCleanup(false, List.of("CREATE DATABASE `fixture`;", "DROP DATABASE `fixture`", "close"));
    }

    private static void assertFixtureCleanup(boolean existing, List<String> expected) throws SQLException {
        String url = "jdbc:loader-fixture-test:";
        SQLException failure = new SQLException(existing ? "already exists" : "statement close failed");
        List<String> calls = new ArrayList<>();
        Connection connection = proxy(Connection.class, (ignored, method, args) -> {
            switch (method.getName()) {
                case "createStatement":
                    boolean creating = calls.isEmpty();
                    return proxy(Statement.class, (statement, operation, parameters) -> {
                        switch (operation.getName()) {
                            case "execute":
                                calls.add((String) parameters[0]);
                                if (creating && existing) {
                                    throw failure;
                                }
                                return false;
                            case "close":
                                if (creating && !existing) {
                                    throw failure;
                                }
                                return null;
                            default:
                                throw new UnsupportedOperationException(operation.getName());
                        }
                    });
                case "isClosed":
                    return false;
                case "close":
                    calls.add("close");
                    return null;
                default:
                    throw new UnsupportedOperationException(method.getName());
            }
        });
        Driver driver = proxy(Driver.class, (ignored, method, args) ->
            method.getName().equals("connect") && ((String) args[0]).startsWith(url) ? connection : null
        );

        DriverManager.registerDriver(driver);
        DBUtil fixture = new DBUtil(Driver.class.getName(), url, "", "");
        try {
            fixture.connect(false);
            try {
                Throwable error = Assert.assertThrows(LoadException.class, () -> fixture.createDatabase("fixture"));
                Assert.assertSame(failure, error.getCause());
                fixture.dropCreatedDatabase();
            } finally {
                fixture.close();
            }
        } finally {
            DriverManager.deregisterDriver(driver);
        }
        Assert.assertEquals(expected, calls);
    }

    private static <T> T proxy(Class<T> type, InvocationHandler handler) {
        return type.cast(Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type}, handler));
    }
}
