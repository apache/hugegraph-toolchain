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

package org.apache.hugegraph.service.op;

import java.net.URI;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;

import com.fasterxml.jackson.databind.ObjectMapper;

import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.MetricsManager;
import org.apache.hugegraph.driver.VersionManager;
import org.apache.hugegraph.service.op.OperationsHttpClient.ProbeResponse;
import org.apache.hugegraph.service.op.OperationsModels.Node;
import org.apache.hugegraph.service.op.OperationsModels.Snapshot;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Test;
import org.mockito.Mockito;
import org.mockito.invocation.InvocationOnMock;

public class OperationsIdentityContractTest {

    private static final String PD_USER = "pd-identity";
    private static final String PD_SECRET = "pd-secret-canary";
    private static final String STORE_USER = "store-identity";
    private static final String STORE_SECRET = "store-secret-canary";
    private static final Clock CLOCK = Clock.fixed(
            Instant.ofEpochMilli(2000L), ZoneOffset.UTC);

    @Test
    public void testPdAndStoreRequestsUseOnlyTheirOwnIdentities() throws InterruptedException {
        assertDiscoveryIdentities(200, "http");
    }

    @Test
    public void testLegacyTargetFallbackKeepsPdAndStoreIdentitiesSeparate() throws InterruptedException {
        assertDiscoveryIdentities(404, "http");
        assertDiscoveryIdentities(405, "http");
    }

    @Test
    public void testSchemeLessAdvertisedPdUsesConfiguredHttpsIdentity() throws InterruptedException {
        assertDiscoveryIdentities(200, "https");
    }

    private static void assertDiscoveryIdentities(int dedicatedStatus, String pdScheme)
            throws InterruptedException {
        IdentityFixture fixture = new IdentityFixture(dedicatedStatus);
        OperationsHttpClient http = Mockito.mock(OperationsHttpClient.class, fixture::respond);
        LiveOperationsCollector collector = new LiveOperationsCollector(
                true, pdScheme + "://pd.internal:8620", PD_USER, PD_SECRET,
                STORE_USER, STORE_SECRET, "server-under-test", http,
                new OperationsPayloadParser(new ObjectMapper()), CLOCK,
                2, 1000, Set.of("http://store.internal:8520"));
        Snapshot snapshot;
        try {
            snapshot = collector.collect(serverClient(), true);
            // Aggregate collection does not block the topology request.
            Assert.assertTrue(fixture.aggregateRequested.await(5, TimeUnit.SECONDS));
        } finally {
            collector.close();
        }

        Node pd = snapshot.getNodes().stream().filter(node -> "PD".equals(node.getType()))
                          .findFirst().orElseThrow();
        Node store = snapshot.getNodes().stream().filter(node -> "STORE".equals(node.getType()))
                             .findFirst().orElseThrow();
        Assert.assertEquals("READY", pd.getReadiness().getStatus());
        Assert.assertEquals("READY", store.getReadiness().getStatus());
        Assert.assertEquals("STARTED", store.getProcessLifecycle().getState());

        Map<String, String> requests = new HashMap<>(Map.ofEntries(
                Map.entry("/v1/members", "get"),
                Map.entry("/v1/stores", "get"),
                Map.entry("/v1/prom/targets/store", "get"),
                Map.entry("/actuator/prometheus", "get"),
                Map.entry("/v1/cluster", "getBounded"),
                Map.entry("/v1/ready", "probe"),
                Map.entry("/metrics/system", "get"),
                Map.entry("/metrics/drive", "get"),
                Map.entry("/metrics/raft/summary", "get"),
                Map.entry("/-/state", "probe"),
                Map.entry("/-/lifecycle", "probe")));
        if (dedicatedStatus != 200) {
            requests.put("/v1/prom/targets-all", "get");
            requests.put("/metrics/raft", "get");
        }
        for (Capture capture : fixture.requests()) {
            String path = capture.target().getPath();
            Assert.assertEquals(requests.remove(path), capture.method());
            boolean storeRequest = path.startsWith("/metrics/") || path.startsWith("/-/");
            String origin = storeRequest ? "http://store.internal:8520" : pdScheme + "://pd.internal:8620";
            Assert.assertEquals(URI.create(origin + path), capture.target());
            Assert.assertEquals(storeRequest ? STORE_USER : PD_USER, capture.username());
            Assert.assertEquals(storeRequest ? STORE_SECRET : PD_SECRET, capture.password());
        }
        Assert.assertEquals(Map.of(), requests);
    }

    private static HugeClient serverClient() {
        HugeClient client = Mockito.mock(HugeClient.class);
        VersionManager versions = Mockito.mock(VersionManager.class);
        Mockito.when(versions.getCoreVersion()).thenReturn("1.7.0");
        Mockito.when(client.versionManager()).thenReturn(versions);
        Mockito.when(client.metrics()).thenReturn(Mockito.mock(
                                                  MetricsManager.class));
        return client;
    }

    private static final class IdentityFixture {

        private final List<Capture> captures = new ArrayList<>();
        private final CountDownLatch aggregateRequested = new CountDownLatch(1);
        private final int status;

        private IdentityFixture(int status) {
            this.status = status;
        }

        private synchronized List<Capture> requests() {
            return List.copyOf(this.captures);
        }

        private synchronized Object respond(InvocationOnMock invocation) {
            String method = invocation.getMethod().getName();
            URI target = invocation.getArgument(0);
            this.captures.add(new Capture(method, target, invocation.getArgument(1), invocation.getArgument(2)));
            String path = target.getPath();
            switch (method) {
                case "get":
                    return this.get(path);
                case "getBounded":
                    Assert.assertEquals("/v1/cluster", path);
                    this.aggregateRequested.countDown();
                    return """
                           {"status":0,"data":{"graphSize":1,"partitionSize":2,"shardCount":3,"dataSize":4}}
                           """;
                case "probe":
                    return this.probe(path);
                default:
                    throw new AssertionError("Unexpected Operations transport method: " + method);
            }
        }

        private String get(String path) {
            switch (path) {
                case "/v1/members":
                    return members();
                case "/v1/stores":
                    return stores();
                case "/v1/prom/targets/store":
                    this.requireCurrentEndpoint();
                    return targets();
                case "/v1/prom/targets-all":
                    return targets();
                case "/actuator/prometheus":
                    return "process_uptime_seconds 1\n";
                case "/metrics/system":
                    return "{\"heap\":{\"used\":1}}";
                case "/metrics/drive":
                    return "{\"disk\":{\"total_space\":10}}";
                case "/metrics/raft/summary":
                    this.requireCurrentEndpoint();
                    return "{\"groups\":1,\"enabled_groups\":1}";
                case "/metrics/raft":
                    return "{\"0\":{\"enabled\":true}}";
                default:
                    throw new AssertionError("Unexpected Operations GET path: " + path);
            }
        }

        private void requireCurrentEndpoint() {
            if (this.status != 200) {
                throw new UpstreamRequestException("upstream_http_status_" + this.status);
            }
        }

        private ProbeResponse probe(String path) {
            String body;
            switch (path) {
                case "/v1/ready":
                    body = "{\"ready\":true,\"state\":\"STATE_LEADER\"}";
                    break;
                case "/-/state":
                    body = "{\"status\":0,\"text\":\"ONLINE\"}";
                    break;
                case "/-/lifecycle":
                    body = "{\"status\":0,\"text\":\"STARTED\"}";
                    break;
                default:
                    throw new AssertionError("Unexpected Operations probe path: " + path);
            }
            ProbeResponse response = Mockito.mock(ProbeResponse.class);
            Mockito.when(response.getStatus()).thenReturn(200);
            Mockito.when(response.getBody()).thenReturn(body);
            return response;
        }

        private static String members() {
            return "{\"status\":0,\"data\":{\"state\":\"Cluster_OK\"," +
                   "\"pdList\":[{\"restUrl\":\"pd.internal:8620\",\"state\":\"Up\"}],\"stores\":[]}}";
        }

        private static String stores() {
            return "{\"status\":0,\"data\":{\"stores\":[{" +
                   "\"storeId\":\"1\",\"address\":\"store.internal:8500\"," +
                   "\"restAddress\":\"store.internal:8520\"," +
                   "\"state\":\"Up\"}]}}";
        }

        private static String targets() {
            return "[{\"targets\":[\"store.internal:8520\"],\"labels\":{" +
                   "\"__app_name\":\"store\",\"__scheme__\":\"http\"}}]";
        }
    }

    private record Capture(String method, URI target, String username, String password) {
    }
}
