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

package org.apache.hugegraph.unit;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;

import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.HugeClientBuilder;
import org.apache.hugegraph.rest.ClientException;
import org.apache.hugegraph.testutil.Assert;
import org.apache.logging.log4j.Level;
import org.apache.logging.log4j.LogManager;
import org.apache.logging.log4j.core.LogEvent;
import org.apache.logging.log4j.core.Logger;
import org.apache.logging.log4j.core.appender.AbstractAppender;
import org.apache.logging.log4j.core.config.Property;
import org.junit.Test;

public class HugeClientBuilderTest {

    // Default timeout in milliseconds.
    private static final int DEFAULT_TIMEOUT = 20 * 1000;
    @Test
    public void testConstructorAcceptsNullUrlAndGraph() {
        HugeClientBuilder builder = new HugeClientBuilder(null, "DEFAULT", null);
        Assert.assertNotNull(builder);
    }

    /*
     * Test that the default timeout is used when the constructor is called and it is 20 seconds.
     */
    @Test
    public void testConstructorUsesDefaultTimeoutInMilliseconds() {
        HugeClientBuilder builder = new HugeClientBuilder(null, "DEFAULT", null);
        Assert.assertEquals(DEFAULT_TIMEOUT, builder.timeout());
    }

    /*
     * Test that configTimeout(0) resets to the default timeout and it is 20 seconds.
     */
    @Test
    public void testConfigTimeoutZeroResetsToDefaultTimeoutInMilliseconds() {
        HugeClientBuilder builder = new HugeClientBuilder(null, "DEFAULT", null);

        builder.configTimeout(3);
        Assert.assertEquals(3 * 1000, builder.timeout());

        builder.configTimeout(0);
        Assert.assertEquals(DEFAULT_TIMEOUT, builder.timeout());
    }

    @Test
    public void testGraphRequiredFalseSkipsBuildValidation() {
        // graphRequired(false) must skip IllegalArgumentException — only connection-level
        // failure is expected since no server is available in unit tests
        try {
            HugeClient.builder(null, "DEFAULT", null).graphRequired(false).build();
            Assert.fail("Expected connection-level exception");
        } catch (IllegalArgumentException e) {
            Assert.fail("Should not throw IllegalArgumentException — validation must be skipped");
        } catch (Exception e) {
            // Expected: validation was skipped, failed at HTTP connection as intended
        }
    }

    @Test(expected = IllegalArgumentException.class)
    public void testBuildFailsWithNullUrl() {
        HugeClient.builder(null, "DEFAULT", "hugegraph").build();
    }

    @Test(expected = IllegalArgumentException.class)
    public void testBuildFailsWithNullGraph() {
        HugeClient.builder("http://127.0.0.1:8080", "DEFAULT", null).build();
    }

    @Test(expected = IllegalArgumentException.class)
    public void testBuildFailsWithEmptyUrl() {
        HugeClient.builder("", "DEFAULT", "hugegraph").build();
    }

    @Test(expected = IllegalArgumentException.class)
    public void testBuildFailsWithEmptyGraph() {
        HugeClient.builder("http://127.0.0.1:8080", "DEFAULT", "").build();
    }

    @Test(expected = IllegalArgumentException.class)
    public void testBuildFailsAfterConfigGraphNull() {
        HugeClient.builder("http://127.0.0.1:8080", "DEFAULT", "hugegraph")
                  .configGraph(null).build();
    }

    @Test(expected = IllegalArgumentException.class)
    public void testBuildFailsAfterConfigUrlNull() {
        HugeClient.builder("http://127.0.0.1:8080", "DEFAULT", "hugegraph")
                  .configUrl(null).build();
    }

    @Test
    public void testBuildWarningKeepsLocationWithoutExceptionDetails() {
        IllegalStateException nested = new IllegalStateException("fixture-log-cause");
        IllegalArgumentException init = new IllegalArgumentException("fixture-log-message", nested);
        init.addSuppressed(new Exception("fixture-log-suppressed"));
        nested.addSuppressed(new Exception("fixture-nested-suppressed"));
        nested.initCause(init);

        LogEvent event = captureBuildWarning(init);
        Assert.assertEquals(Level.WARN, event.getLevel());
        Assert.assertEquals("Failed to create RestClient instance",
                            event.getMessage().getFormattedMessage());
        Throwable diagnostic = event.getThrown();
        Assert.assertEquals(IllegalArgumentException.class.getName(), diagnostic.getMessage());
        Assert.assertArrayEquals(init.getStackTrace(), diagnostic.getStackTrace());
        Assert.assertEquals(0, diagnostic.getSuppressed().length);
        Throwable detail = diagnostic.getCause();
        Assert.assertEquals(IllegalStateException.class.getName(), detail.getMessage());
        Assert.assertArrayEquals(nested.getStackTrace(), detail.getStackTrace());
        Assert.assertEquals(0, detail.getSuppressed().length);
        Assert.assertNull(detail.getCause());
    }

    @Test
    public void testBuildWarningBoundsNestedDiagnostics() {
        RuntimeException init = new RuntimeException("fixture-log-message");
        Throwable tail = init;
        for (int i = 0; i < 16; i++) {
            Throwable cause = new RuntimeException("fixture-log-cause");
            tail.initCause(cause);
            tail = cause;
        }
        StackTraceElement[] frames = new StackTraceElement[80];
        Arrays.fill(frames, new StackTraceElement("Fixture", "call", "Fixture.java", 1));
        init.setStackTrace(frames);

        Throwable diagnostic = captureBuildWarning(init).getThrown();
        Assert.assertArrayEquals(Arrays.copyOf(frames, 64), diagnostic.getStackTrace());
        int causes = 0;
        for (Throwable cause = diagnostic; cause != null; cause = cause.getCause()) {
            Assert.assertEquals(RuntimeException.class.getName(), cause.getMessage());
            causes++;
        }
        Assert.assertEquals(8, causes);
    }

    private static LogEvent captureBuildWarning(RuntimeException init) {
        List<LogEvent> events = new ArrayList<>();
        AbstractAppender capture = new AbstractAppender("client-build-warning", null, null,
                                                         true, Property.EMPTY_ARRAY) {
            @Override
            public void append(LogEvent event) {
                events.add(event.toImmutable());
            }
        };
        Logger logger = (Logger) LogManager.getLogger(RestClient.class);
        Level previousLevel = logger.getLevel();
        capture.start();
        logger.addAppender(capture);
        logger.setLevel(Level.WARN);
        try {
            Assert.assertThrows(ClientException.class, () -> {
                HugeClient.builder("http://127.0.0.1:1", "DEFAULT", "hugegraph")
                          .configHttpBuilder(builder -> {
                              throw init;
                          }).build();
            }, error -> {
                Assert.assertEquals("Failed to initialize HTTP client", error.getMessage());
                Assert.assertNull(error.getCause());
            });

            Assert.assertEquals(1, events.size());
            return events.get(0);
        } finally {
            logger.setLevel(previousLevel);
            logger.removeAppender(capture);
            capture.stop();
        }
    }
}
