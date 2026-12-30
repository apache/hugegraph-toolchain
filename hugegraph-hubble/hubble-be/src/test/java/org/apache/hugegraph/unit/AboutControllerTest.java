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

package org.apache.hugegraph.unit;

import java.util.Map;

import org.apache.hugegraph.controller.AboutController;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.VersionUtil;
import org.junit.Test;
import org.mockito.MockedStatic;
import org.mockito.Mockito;

public class AboutControllerTest {

    @Test
    public void testReportsHubbleJarVersion() {
        assertAboutVersion("1.8.0", "1.8.0");
        assertAboutVersion("1.9.0-SNAPSHOT", "1.9.0-SNAPSHOT");
    }

    @Test
    public void testMissingManifestDoesNotClaimARelease() {
        assertAboutVersion(null, "unknown");
        assertAboutVersion(" ", "unknown");
    }

    private static void assertAboutVersion(String manifestVersion, String expected) {
        try (MockedStatic<VersionUtil> versions = Mockito.mockStatic(VersionUtil.class)) {
            versions.when(() -> VersionUtil.getImplementationVersion(AboutController.class))
                    .thenReturn(manifestVersion);

            Assert.assertEquals(Map.of("name", "hugegraph-hubble", "version", expected),
                                new AboutController().about());
        }
    }
}
