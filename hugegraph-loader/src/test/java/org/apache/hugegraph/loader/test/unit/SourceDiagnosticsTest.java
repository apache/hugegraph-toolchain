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

import org.apache.commons.lang3.exception.ExceptionUtils;
import org.apache.hugegraph.loader.util.JsonUtil;
import org.apache.hugegraph.loader.util.MappingUtil;
import org.apache.hugegraph.testutil.Assert;
import org.apache.log4j.AppenderSkeleton;
import org.apache.log4j.Logger;
import org.apache.log4j.spi.LoggingEvent;
import org.junit.Test;

public class SourceDiagnosticsTest {

    private static final String USER = "fixture-account-marker";
    private static final String SECRET = "fixture-credential-marker";
    private static final String FILTER = "fixture-query-marker";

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
