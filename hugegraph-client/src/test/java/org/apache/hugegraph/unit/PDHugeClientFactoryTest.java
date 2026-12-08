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

import java.lang.reflect.Field;
import java.util.Collections;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.HugeClientBuilder;
import org.apache.hugegraph.driver.factory.PDHugeClientFactory;
import org.apache.hugegraph.pd.client.DiscoveryClient;
import org.apache.hugegraph.pd.grpc.discovery.NodeInfo;
import org.apache.hugegraph.pd.grpc.discovery.NodeInfos;
import org.apache.hugegraph.pd.grpc.discovery.Query;
import org.apache.hugegraph.testutil.Assert;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.mockito.InOrder;
import org.mockito.MockedStatic;
import org.mockito.Mockito;

public class PDHugeClientFactoryTest {

    private TestPDHugeClientFactory factory;
    private DiscoveryClient discoveryClient;

    @Before
    public void setup() throws Exception {
        this.factory = new TestPDHugeClientFactory("127.0.0.1:8686");
        this.factory.close();
        this.discoveryClient = Mockito.mock(DiscoveryClient.class);
        Field client = PDHugeClientFactory.class.getDeclaredField("client");
        client.setAccessible(true);
        client.set(this.factory, this.discoveryClient);
        Mockito.when(this.discoveryClient.getNodeInfos(Mockito.any(Query.class)))
               .thenReturn(null);
    }

    @After
    public void teardown() {
        this.factory.close();
    }

    @Test
    public void testGetURLsReturnsEmptyWhenDiscoveryReturnsNull() {
        List<String> urls = this.factory.getURLs("cluster", "space", "service");

        Assert.assertEquals(Collections.emptyList(), urls);
    }

    @Test
    public void testGetURLsWithConfigReturnsEmptyWhenDiscoveryReturnsNull() {
        List<String> urls = this.factory.urlsWithConfig(
                "cluster", Collections.singletonMap("SERVICE_NAME", "service"));

        Assert.assertEquals(Collections.emptyList(), urls);
    }

    @Test
    public void testCreateAuthClientReportsMissingEndpointsAfterFallback() {
        try (MockedStatic<HugeClient> hugeClient = Mockito.mockStatic(HugeClient.class)) {
            Assert.assertThrows(IllegalStateException.class, () ->
                                this.factory.createAuthClient("cluster", "space", "service",
                                                              "test-token", null, null),
                                PDHugeClientFactoryTest::assertMissingEndpointMessage);
            hugeClient.verifyNoInteractions();
        }

        this.verifyLookupOrder();
    }

    @Test
    public void testCreateUnauthClientReportsMissingEndpointsAfterFallback() {
        Mockito.when(this.discoveryClient.getNodeInfos(Mockito.any(Query.class)))
               .thenReturn(NodeInfos.getDefaultInstance());

        try (MockedStatic<HugeClient> hugeClient = Mockito.mockStatic(HugeClient.class)) {
            Assert.assertThrows(IllegalStateException.class, () ->
                                this.factory.createUnauthClient("cluster", "space", "service"),
                                PDHugeClientFactoryTest::assertMissingEndpointMessage);
            hugeClient.verifyNoInteractions();
        }

        this.verifyLookupOrder();
    }

    @Test
    public void testCreateUnauthClientUsesDefaultDiscoveredEndpoint() {
        String address = "graph.example.invalid:8080";
        Query defaultQuery = query(PDHugeClientFactory.DEFAULT_GRAPHSPACE,
                                   PDHugeClientFactory.DEFAULT_SERVICE);
        NodeInfos nodes = NodeInfos.newBuilder()
                                   .addInfo(NodeInfo.newBuilder().setAddress(address))
                                   .build();
        Mockito.when(this.discoveryClient.getNodeInfos(defaultQuery)).thenReturn(nodes);
        HugeClientBuilder builder = Mockito.mock(HugeClientBuilder.class, Mockito.RETURNS_SELF);
        HugeClient expected = Mockito.mock(HugeClient.class);
        Mockito.when(builder.build()).thenReturn(expected);

        try (MockedStatic<HugeClient> hugeClient = Mockito.mockStatic(HugeClient.class)) {
            hugeClient.when(() -> HugeClient.builder("http://" + address, "space", "service"))
                      .thenReturn(builder);

            HugeClient actual = this.factory.createUnauthClient("cluster", "space", "service", 17);

            Assert.assertSame(expected, actual);
            hugeClient.verify(() -> HugeClient.builder("http://" + address, "space", "service"));
            hugeClient.verifyNoMoreInteractions();
        }

        Mockito.verify(builder).configTimeout(17);
        this.verifyLookupOrder();
    }

    private void verifyLookupOrder() {
        InOrder order = Mockito.inOrder(this.discoveryClient);
        order.verify(this.discoveryClient).getNodeInfos(query("space", "service"));
        order.verify(this.discoveryClient).getNodeInfos(query("space", null));
        order.verify(this.discoveryClient)
             .getNodeInfos(query(PDHugeClientFactory.DEFAULT_GRAPHSPACE, PDHugeClientFactory.DEFAULT_SERVICE));
        Mockito.verifyNoMoreInteractions(this.discoveryClient);
    }

    private static Query query(String graphSpace, String service) {
        Query.Builder query = Query.newBuilder().setAppName("cluster").putLabels("GRAPHSPACE", graphSpace);
        if (service != null) {
            query.putLabels("SERVICE_NAME", service);
        }
        return query.build();
    }

    private static void assertMissingEndpointMessage(Throwable error) {
        Assert.assertEquals("PD discovery found no HugeGraph endpoint for cluster 'cluster', " +
                            "graphspace 'space', service 'service' after fallback",
                            error.getMessage());
    }

    private static class TestPDHugeClientFactory extends PDHugeClientFactory {

        TestPDHugeClientFactory(String pdAddrs) {
            super(pdAddrs);
        }

        List<String> urlsWithConfig(String cluster, Map<String, String> configs) {
            return this.getURLsWithConfig(cluster, configs);
        }
    }
}
