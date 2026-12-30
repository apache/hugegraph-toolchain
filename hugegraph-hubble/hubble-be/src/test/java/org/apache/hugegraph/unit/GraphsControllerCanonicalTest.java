/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.unit;

import java.lang.reflect.Field;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.Collections;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ConcurrentLinkedQueue;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;

import com.sun.net.httpserver.HttpServer;

import org.junit.Before;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.context.support.ResourceBundleMessageSource;
import org.springframework.http.MediaType;
import org.springframework.mock.web.MockHttpServletRequest;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.RequestPostProcessor;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;
import jakarta.servlet.ServletException;

import org.apache.hugegraph.controller.graphs.GraphsController;
import org.apache.hugegraph.controller.query.GremlinQueryController;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.service.HugeClientPoolService;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.BaseController;
import org.apache.hugegraph.driver.GraphsManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.graphs.GraphCloneEntity;
import org.apache.hugegraph.entity.graphs.GraphStatisticsEntity;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.graphs.GraphsService;
import org.apache.hugegraph.service.space.VermeerService;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.delete;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.put;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;

public class GraphsControllerCanonicalTest {

    private MockMvc mvc;
    private GraphsController controller;
    private HugeClient client;
    private GraphsService graphsService;
    private VermeerService vermeerService;
    private RequestPostProcessor withClient;

    @Before
    public void setup() throws Exception {
        GraphsController controller = new GraphsController();
        this.controller = controller;
        this.graphsService = Mockito.mock(GraphsService.class);
        this.setField(controller, "graphsService", this.graphsService);
        this.vermeerService = Mockito.mock(VermeerService.class);
        this.setField(controller, "vermeerService", this.vermeerService);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        this.setField(controller, "config", config);
        this.setField(BaseController.class, controller, "config", config);

        this.client = Mockito.mock(HugeClient.class);
        this.withClient = request -> {
            request.setAttribute("hugeClient", this.client);
            return request;
        };
        this.mvc = MockMvcBuilders.standaloneSetup(controller).build();
    }

    @Test
    public void testGraphListSurvivesDirectVermeerFailureAfterCapabilityCheck() throws Exception {
        Mockito.when(this.vermeerService.isVermeerEnabled(this.client, null)).thenReturn(true);
        Mockito.when(this.vermeerService.graphs(this.client))
               .thenThrow(new ExternalException("Vermeer became unavailable"));
        Mockito.when(this.graphsService.sortedGraphsProfile(this.client, "DEFAULT", "", "",
                                                             true, Collections.emptyMap()))
               .thenReturn(List.of(Map.of("name", "graph_a")));
        String body = this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/list")
                                      .with(this.withClient))
                              .andExpect(status().isOk()).andReturn().getResponse().getContentAsString();
        Assert.assertTrue(body.contains("graph_a"));
    }

    @Test
    public void testGraphDetailSurvivesDirectVermeerFailureAfterCapabilityCheck() throws Exception {
        Mockito.when(this.vermeerService.isVermeerEnabled(this.client, null)).thenReturn(true);
        Mockito.when(this.vermeerService.graph(this.client, "DEFAULT", "graph_a"))
               .thenThrow(new ExternalException("Vermeer became unavailable"));
        Mockito.when(this.graphsService.get(this.client, "DEFAULT", "graph_a", Collections.emptyMap()))
               .thenReturn(Map.of("name", "graph_a"));
        String body = this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/get")
                                      .with(this.withClient))
                              .andExpect(status().isOk()).andReturn().getResponse().getContentAsString();
        Assert.assertTrue(body.contains("graph_a"));
    }

    @Test
    public void testStatisticsUsesGremlinAuthenticationCapability() throws Exception {
        HugeClientPoolService pool = Mockito.mock(HugeClientPoolService.class);
        HugeClient basicClient = Mockito.mock(HugeClient.class);
        this.setField(BaseController.class, this.controller, "hugeClientPoolService", pool);
        Mockito.when(pool.createBasicClient("DEFAULT", "graph", "admin", "fixture-password"))
               .thenReturn(basicClient);

        for (boolean basicRequired : new boolean[]{false, true}) {
            Mockito.when(this.client.requiresBasicGremlinAuth()).thenReturn(basicRequired);
            this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/graph/statistics")
                             .with(this.withClient)
                             .sessionAttr(Constant.USERNAME_KEY, "admin")
                             .sessionAttr(Constant.TOKEN_KEY, "fixture-token")
                             .sessionAttr(Constant.PASSWORD_KEY, "fixture-password")
                             .sessionAttr(Constant.PASSWORD_EXPIRE_AT_KEY,
                                          System.currentTimeMillis() + 60000L))
                    .andExpect(status().isOk());
            Mockito.verify(this.graphsService).getStatistics(
                    basicRequired ? basicClient : this.client, "DEFAULT", "graph");
        }
        Mockito.verify(this.client).close();
        Mockito.verify(pool).createBasicClient("DEFAULT", "graph", "admin", "fixture-password");
    }

    @Test
    public void testLegacyOverviewSharesTheExplicitStatisticsCredentialContext() throws Exception {
        HugeClientPoolService pool = Mockito.mock(HugeClientPoolService.class);
        HugeClient basicClient = Mockito.mock(HugeClient.class);
        Mockito.when(this.client.requiresBasicGremlinAuth()).thenReturn(true);
        Mockito.when(pool.createBasicClient("DEFAULT", "graph", "admin", "fixture-password"))
               .thenReturn(basicClient);
        this.setField(BaseController.class, this.controller, "hugeClientPoolService", pool);
        GremlinQueryController overview = new GremlinQueryController();
        this.setField(overview, "graphsService", this.graphsService);
        this.setField(BaseController.class, overview, "hugeClientPoolService", pool);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        this.setField(BaseController.class, overview, "config", config);
        Mockito.when(this.graphsService.evCount(basicClient, "DEFAULT", "graph"))
               .thenReturn(Collections.emptyMap(), java.util.Map.of("vertex", 12L, "edge", 8L));
        Mockito.when(this.graphsService.getStatistics(basicClient, "DEFAULT", "graph"))
               .thenReturn(GraphStatisticsEntity.emptyEntity());
        MockMvc routes = MockMvcBuilders.standaloneSetup(this.controller, overview).build();
        RequestPostProcessor withCredentials = request -> {
            request.setAttribute("hugeClient", this.client);
            request.getSession().setAttribute(Constant.USERNAME_KEY, "admin");
            request.getSession().setAttribute(Constant.TOKEN_KEY, "fixture-token");
            request.getSession().setAttribute(Constant.PASSWORD_KEY, "fixture-password");
            request.getSession().setAttribute(Constant.PASSWORD_EXPIRE_AT_KEY,
                                              System.currentTimeMillis() + 60000L);
            return request;
        };
        String graphPath = "/api/v1.3/graphspaces/DEFAULT/graphs/graph/";

        routes.perform(get(graphPath + "gremlin-query").with(withCredentials))
              .andExpect(status().isOk()).andExpect(jsonPath("$.vertexcount").doesNotExist());
        routes.perform(get(graphPath + "statistics").with(withCredentials)).andExpect(status().isOk());
        routes.perform(get(graphPath + "gremlin-query").with(withCredentials))
              .andExpect(status().isOk()).andExpect(jsonPath("$.vertexcount").value("12"))
              .andExpect(jsonPath("$.edgecount").value("8"));

        org.mockito.InOrder calls = Mockito.inOrder(this.graphsService);
        calls.verify(this.graphsService).evCount(basicClient, "DEFAULT", "graph");
        calls.verify(this.graphsService).getStatistics(basicClient, "DEFAULT", "graph");
        calls.verify(this.graphsService).evCount(basicClient, "DEFAULT", "graph");
        Mockito.verifyNoMoreInteractions(this.graphsService);
    }

    @Test
    public void testBriefListUsesMetadataRoute() throws Exception {
        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs")
                         .param("brief", "true")
                         .with(this.withClient))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService)
               .queryBriefPage(this.client, "DEFAULT", "", "", 1, 100, "");
        Mockito.verifyNoMoreInteractions(this.graphsService);
    }

    @Test
    public void testBriefListForwardsPageSearchAndOffPageSelection() throws Exception {
        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs")
                         .param("brief", "true")
                         .param("query", "alias")
                         .param("page_no", "2")
                         .param("page_size", "10")
                         .param("selected", "late_graph")
                         .with(this.withClient))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService)
               .queryBriefPage(this.client, "DEFAULT", "alias", "", 2, 10, "late_graph");
        Mockito.verifyNoMoreInteractions(this.graphsService);
    }

    @Test
    public void testCanonicalCreateGraphUsesPathNameAndJsonBody()
           throws Exception {
        Mockito.when(this.graphsService.create(Mockito.eq(this.client),
                                               Mockito.eq("GraphNick"),
                                               Mockito.eq("graph_a"),
                                               Mockito.eq("template_a")))
               .thenReturn(Collections.singletonMap("name", "graph_a"));

        this.mvc.perform(post("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a")
                         .with(this.withClient)
                         .contentType(MediaType.APPLICATION_JSON)
                         .content("{\"nickname\":\"GraphNick\"," +
                                  "\"schema\":\"template_a\"}"))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService)
               .create(this.client, "GraphNick", "graph_a", "template_a");
    }

    @Test
    public void testCanonicalUpdateGraphUsesJsonBody()
           throws Exception {
        this.mvc.perform(put("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a")
                         .with(this.withClient)
                         .contentType(MediaType.APPLICATION_JSON)
                         .content("{\"nickname\":\"GraphNick\"}"))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService)
               .update(this.client, "GraphNick", "graph_a");
    }

    @Test
    public void testCanonicalClearGraphUsesPostAndClearsSchemaAndData()
           throws Exception {
        this.mvc.perform(post("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/clear")
                         .with(this.withClient))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService).clearGraph(this.client, "graph_a");
    }

    @Test
    public void testCanonicalClearGraphPropagatesDefaultGraphRejection()
           throws Exception {
        Mockito.doThrow(new ExternalException("Can't clear default graph"))
               .when(this.graphsService).clearGraph(this.client, "graph_a");

        try {
            this.mvc.perform(
                    post("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/clear")
                    .with(this.withClient));
            org.junit.Assert.fail("Expected default graph rejection");
        } catch (ServletException e) {
            Assert.assertInstanceOf(ExternalException.class, e.getCause());
        }

        Mockito.verify(this.graphsService).clearGraph(this.client, "graph_a");
    }

    @Test
    public void testLegacyGetClearGraphRouteIsNotSuccessful()
           throws Exception {
        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/truncate")
                         .with(this.withClient)
                         .param("clear_schema", "true"))
                .andExpect(status().is4xxClientError());

        Mockito.verifyNoInteractions(this.graphsService);
    }

    @Test
    public void testLegacyGraphMutationRoutesAreNotSuccessful()
           throws Exception {
        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/update")
                         .with(this.withClient)
                         .param("nickname", "GraphNick"))
                .andExpect(status().is4xxClientError());
        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/setdefault")
                         .with(this.withClient))
                .andExpect(status().is4xxClientError());
        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/unsetdefault")
                         .with(this.withClient))
                .andExpect(status().is4xxClientError());
        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/getdefault")
                         .with(this.withClient))
                .andExpect(status().is4xxClientError());
        this.mvc.perform(post("/api/v1.3/graphspaces/DEFAULT/graphs")
                         .with(this.withClient)
                         .contentType(MediaType.APPLICATION_FORM_URLENCODED)
                         .param("graph", "graph_b")
                         .param("nickname", "LegacyNick")
                         .param("schema", "template_b"))
                .andExpect(status().is4xxClientError());
    }

    @Test
    public void testCanonicalSetDefaultGraphUsesServiceDefault()
           throws Exception {
        this.mvc.perform(post("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/default")
                         .with(this.withClient))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService).setDefault(this.client, "graph_a");
    }

    @Test
    public void testSetDefaultUsesGraphspaceScopedClient() throws Exception {
        ScopeCapturingController controller = new ScopeCapturingController();
        controller.client = this.client;
        this.setField(controller, "graphsService", this.graphsService);

        controller.setDefaultByCanonicalApi("DEFAULT", "graph_a");

        Assert.assertEquals("DEFAULT", controller.graphspace);
        Assert.assertNull(controller.graph);
        Mockito.verify(this.graphsService).setDefault(this.client, "graph_a");
    }

    @Test
    public void testCanonicalDefaultSelectionsSerializeAcrossSessionsForTheSameAccount() throws Exception {
        GraphsManager graphs = Mockito.mock(GraphsManager.class);
        Mockito.when(this.client.graphs()).thenReturn(graphs);
        this.setField(this.controller, "graphsService", new GraphsService());

        Set<String> defaults = ConcurrentHashMap.newKeySet();
        defaults.add("old");
        CountDownLatch firstWrite = new CountDownLatch(1);
        CountDownLatch releaseFirstWrite = new CountDownLatch(1);
        CountDownLatch secondRequest = new CountDownLatch(1);
        CountDownLatch secondRead = new CountDownLatch(1);
        AtomicReference<Thread> secondWorker = new AtomicReference<>();
        Mockito.when(graphs.getDefault()).thenAnswer(call -> {
            if (Thread.currentThread() == secondWorker.get()) {
                secondRead.countDown();
            }
            return Map.of("default_graph", List.copyOf(defaults));
        });
        Mockito.when(graphs.setDefault(Mockito.anyString())).thenAnswer(call -> {
            String graph = call.getArgument(0);
            if (graph.equals("first")) {
                firstWrite.countDown();
                Assert.assertTrue(releaseFirstWrite.await(5, TimeUnit.SECONDS));
            }
            defaults.add(graph);
            return Map.of("default_graph", List.copyOf(defaults));
        });
        Mockito.when(graphs.unSetDefault(Mockito.anyString())).thenAnswer(call -> {
            defaults.remove(call.<String>getArgument(0));
            return Map.of("default_graph", List.copyOf(defaults));
        });

        ExecutorService executor = Executors.newFixedThreadPool(2);
        try {
            Future<?> first = executor.submit(() -> this.mvc
                    .perform(post("/api/v1.3/graphspaces/tenant-a/graphs/first/default")
                             .with(this.withClient).sessionAttr(Constant.USERNAME_KEY, "account-a"))
                    .andExpect(status().isOk()));
            Assert.assertTrue(firstWrite.await(5, TimeUnit.SECONDS));
            Future<?> second = executor.submit(() -> {
                secondWorker.set(Thread.currentThread());
                return this.mvc.perform(post("/api/v1.3/graphspaces/tenant-a/graphs/second/default")
                                        .with(this.withClient)
                                        .with(request -> {
                                            secondRequest.countDown();
                                            return request;
                                        })
                                        .sessionAttr(Constant.USERNAME_KEY, "account-a"))
                               .andExpect(status().isOk());
            });
            Assert.assertTrue(secondRequest.await(5, TimeUnit.SECONDS));
            Assert.assertFalse(secondRead.await(300, TimeUnit.MILLISECONDS));

            releaseFirstWrite.countDown();
            first.get(10, TimeUnit.SECONDS);
            second.get(10, TimeUnit.SECONDS);
            Assert.assertEquals(Set.of("second"), Set.copyOf(defaults));
            Mockito.verify(graphs).unSetDefault("old");
            Mockito.verify(graphs).unSetDefault("first");
        } finally {
            releaseFirstWrite.countDown();
            executor.shutdownNow();
            Assert.assertTrue(executor.awaitTermination(5, TimeUnit.SECONDS));
        }
    }

    @Test
    public void testDefaultRemovalWaitsForSameScopeWithoutBlockingAnotherSpace() throws Exception {
        CountDownLatch setting = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        CountDownLatch removalRequest = new CountDownLatch(1);
        CountDownLatch removal = new CountDownLatch(1);
        Mockito.doAnswer(call -> {
            if ("first".equals(call.getArgument(1))) {
                setting.countDown();
                Assert.assertTrue(release.await(5, TimeUnit.SECONDS));
            }
            return null;
        }).when(this.graphsService).setDefault(Mockito.eq(this.client), Mockito.anyString());
        Mockito.doAnswer(call -> {
            removal.countDown();
            return null;
        }).when(this.graphsService).unSetDefault(this.client, "first");

        ExecutorService executor = Executors.newFixedThreadPool(3);
        try {
            Future<?> first = executor.submit(() -> this.mvc
                    .perform(post("/api/v1.3/graphspaces/tenant-a/graphs/first/default")
                             .with(this.withClient).sessionAttr(Constant.USERNAME_KEY, "account-a"))
                    .andExpect(status().isOk()));
            Assert.assertTrue(setting.await(5, TimeUnit.SECONDS));
            Future<?> same = executor.submit(() -> this.mvc
                    .perform(delete("/api/v1.3/graphspaces/tenant-a/graphs/first/default")
                             .with(this.withClient)
                             .with(request -> {
                                 removalRequest.countDown();
                                 return request;
                             })
                             .sessionAttr(Constant.USERNAME_KEY, "account-a"))
                    .andExpect(status().isOk()));
            Assert.assertTrue(removalRequest.await(5, TimeUnit.SECONDS));
            Future<?> other = executor.submit(() -> this.mvc
                    .perform(post("/api/v1.3/graphspaces/tenant-b/graphs/other/default")
                             .with(this.withClient).sessionAttr(Constant.USERNAME_KEY, "account-a"))
                    .andExpect(status().isOk()));
            other.get(3, TimeUnit.SECONDS);
            Assert.assertFalse(removal.await(200, TimeUnit.MILLISECONDS));

            release.countDown();
            first.get(5, TimeUnit.SECONDS);
            same.get(5, TimeUnit.SECONDS);
            Assert.assertEquals(0L, removal.getCount());
        } finally {
            release.countDown();
            executor.shutdownNow();
            Assert.assertTrue(executor.awaitTermination(5, TimeUnit.SECONDS));
        }
    }

    @Test
    public void testCanonicalSetDefaultReturnsConflictWhenScopedTargetIsMissing() throws Exception {
        HugeClientPoolService pool = Mockito.mock(HugeClientPoolService.class);
        GraphsManager graphs = Mockito.mock(GraphsManager.class);
        Mockito.when(pool.createAuthClient("tenant-a", null, "account-a-token"))
               .thenReturn(this.client);
        Mockito.when(this.client.graphs()).thenReturn(graphs);
        Mockito.when(graphs.getDefault()).thenReturn(
                Map.of("default_graph", List.of("old")),
                Map.of("default_graph", List.of("concurrent-graph")));
        this.setField(BaseController.class, this.controller, "hugeClientPoolService", pool);
        this.setField(this.controller, "graphsService", new GraphsService());

        MockMvc mvc = this.defaultStatusMvc();
        mvc.perform(post("/api/v1.3/graphspaces/tenant-a/graphs/target/default")
                    .sessionAttr(Constant.TOKEN_KEY, "account-a-token"))
           .andExpect(status().isConflict())
           .andExpect(jsonPath("$.status").value(409))
           .andExpect(jsonPath("$.message")
                      .value("Could not confirm the change to the default graph. " +
                             "Refresh the graph list and retry."));

        Mockito.verify(pool).createAuthClient("tenant-a", null, "account-a-token");
        Mockito.verifyNoMoreInteractions(pool);
        Mockito.verify(this.client).assignGraph("tenant-a", null);
        Mockito.verify(graphs, Mockito.times(2)).getDefault();
        Mockito.verify(graphs).setDefault("target");
        Mockito.verify(graphs).unSetDefault("old");
        Mockito.verifyNoMoreInteractions(graphs);
    }

    @Test
    public void testDefaultWriteReportsUncertaintyAfterUpstreamFailure() throws Exception {
        this.assertDefaultWrite("preflight", 403, 403, List.of("preflight"), Set.of("old"));
        this.assertDefaultWrite("set", 400, 400, List.of("preflight", "set"), Set.of("old"));
        this.assertDefaultWrite("set", 503, 409, List.of("preflight", "set"), Set.of("old", "target"));
        this.assertDefaultWrite("cleanup", 403, 403,
                                List.of("preflight", "set", "cleanup"), Set.of("old", "target"));
        this.assertDefaultWrite("cleanup", 404, 409,
                                List.of("preflight", "set", "cleanup"), Set.of("old", "target"));
        this.assertDefaultWrite("confirm", 400, 409,
                                List.of("preflight", "set", "cleanup", "confirm"), Set.of("target"));
        this.assertDefaultWrite("unset", 0, 409, List.of("unset"), Set.of());
    }

    private void assertDefaultWrite(String failingStep, int providerStatus, int hubbleStatus,
                                    List<String> expectedRequests, Set<String> expectedDefaults)
                                    throws Exception {
        String graphRoutes = "/graphspaces/tenant-a/graphs";
        Set<String> defaults = ConcurrentHashMap.newKeySet();
        defaults.add("old");
        AtomicInteger reads = new AtomicInteger();
        ConcurrentLinkedQueue<String> requests = new ConcurrentLinkedQueue<>();
        HttpServer upstream = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        upstream.createContext("/", exchange -> {
            try (exchange) {
                String path = exchange.getRequestURI().getPath();
                String method = exchange.getRequestMethod();
                if (path.equals("/versions")) {
                    byte[] versions = """
                            {"versions":{"version":"v1","core":"1.8.0","gremlin":"3.8.1","api":"0.74.0.0"}}
                            """.getBytes(StandardCharsets.UTF_8);
                    exchange.sendResponseHeaders(200, versions.length);
                    exchange.getResponseBody().write(versions);
                    return;
                }
                String step;
                if (method.equals("GET") && path.equals(graphRoutes + "/default")) {
                    step = reads.getAndIncrement() == 0 ? "preflight" : "confirm";
                } else if (method.equals("POST") && path.equals(graphRoutes + "/target/default")) {
                    step = "set";
                } else if (method.equals("DELETE") && path.equals(graphRoutes + "/old/default")) {
                    step = failingStep.equals("unset") ? "unset" : "cleanup";
                } else {
                    requests.add(method + " " + path);
                    exchange.sendResponseHeaders(404, -1);
                    return;
                }
                requests.add(step);
                int status = failingStep.equals(step) ? providerStatus : 200;
                if (step.equals("set") && (status == 200 || status == 503)) {
                    defaults.add("target");
                } else if (method.equals("DELETE") && (status == 200 || status == 0)) {
                    defaults.remove("old");
                }
                if (status == 0) {
                    // Apply the write, then truncate the response after the headers.
                    exchange.sendResponseHeaders(200, 100);
                    exchange.getResponseBody().write('{');
                    exchange.getResponseBody().flush();
                    return;
                }
                exchange.getResponseHeaders().set("Content-Type", "application/json");
                String json = status == 200 ? JsonUtil.toJson(
                        Map.of("default_graph", defaults)) : "{\"message\":\"private failure sentinel\"}";
                byte[] body = json.getBytes(StandardCharsets.UTF_8);
                exchange.sendResponseHeaders(status, body.length);
                exchange.getResponseBody().write(body);
            }
        });
        upstream.start();
        try (HugeClient client = HugeClient.builder("http://127.0.0.1:" + upstream.getAddress().getPort(),
                                                    "tenant-a", null, true).configTimeout(2).build()) {
            this.setField(this.controller, "graphsService", new GraphsService());
            String route = "/api/v1.3" + graphRoutes;
            var request = failingStep.equals("unset") ? delete(route + "/old/default")
                                                      : post(route + "/target/default");
            var response = this.defaultStatusMvc()
                               .perform(request.with(incoming -> {
                                   incoming.setAttribute("hugeClient", client);
                                   return incoming;
                               }))
                               .andExpect(status().is(hubbleStatus))
                               .andExpect(jsonPath("$.status").value(hubbleStatus))
                               .andReturn().getResponse();
            if (hubbleStatus == 409) {
                Assert.assertFalse(response.getContentAsString().contains("private failure sentinel"));
            }
            Assert.assertEquals(expectedRequests, List.copyOf(requests));
            Assert.assertEquals(expectedDefaults, Set.copyOf(defaults));
        } finally {
            upstream.stop(0);
        }
    }

    private MockMvc defaultStatusMvc() throws Exception {
        MockHttpServletRequest requestLocale = new MockHttpServletRequest();
        requestLocale.addHeader("Accept-Language", "en-US");
        requestLocale.addPreferredLocale(Locale.US);
        ResourceBundleMessageSource source = new ResourceBundleMessageSource();
        source.setBasename("i18n/messages");
        source.setFallbackToSystemLocale(false);
        MessageSourceHandler messages = new MessageSourceHandler();
        this.setField(messages, "request", requestLocale);
        this.setField(messages, "messageSource", source);
        ExceptionAdvisor exceptions = new ExceptionAdvisor();
        this.setField(exceptions, "messageSourceHandler", messages);
        return MockMvcBuilders.standaloneSetup(this.controller)
                             .setControllerAdvice(exceptions, new ResponseAdvisor())
                             .build();
    }

    @Test
    public void testCanonicalUnsetDefaultGraphUsesServiceDefault()
           throws Exception {
        this.mvc.perform(delete("/api/v1.3/graphspaces/DEFAULT/graphs/graph_a/default")
                         .with(this.withClient))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService).unSetDefault(this.client, "graph_a");
    }

    @Test
    public void testCanonicalGetDefaultGraphUsesServiceDefault()
           throws Exception {
        Mockito.when(this.graphsService.getDefault(this.client))
               .thenReturn(Collections.singletonMap("name", "graph_a"));

        this.mvc.perform(get("/api/v1.3/graphspaces/DEFAULT/graphs/default")
                         .with(this.withClient))
                .andExpect(status().isOk());

        Mockito.verify(this.graphsService).getDefault(this.client);
    }

    @Test
    public void testCloneOnlyAllowsSchemaInCurrentGraphSpace() throws Exception {
        ScopeCapturingController controller = new ScopeCapturingController();
        controller.client = this.client;
        this.setField(controller, "graphsService", this.graphsService);
        GraphCloneEntity clone = GraphCloneEntity.builder()
                                                 .graphSpace("source")
                                                 .name("copy")
                                                 .nickname("Copy")
                                                 .build();
        controller.clone("source", "original", clone);
        Assert.assertEquals("source", controller.checkedGraphSpace);
        Mockito.verify(this.graphsService).cloneSchema(this.client, "copy", "original", "Copy");

        clone.setGraphSpace("other");
        Assert.assertThrows(org.apache.hugegraph.exception.ParameterizedException.class,
                            () -> controller.clone("source", "original", clone));
        clone.setGraphSpace("source");
        clone.setLoadData(1);
        Assert.assertThrows(org.apache.hugegraph.exception.ParameterizedException.class,
                            () -> controller.clone("source", "original", clone));
        clone.setLoadData(0);
        clone.setName("original");
        Assert.assertThrows(org.apache.hugegraph.exception.ParameterizedException.class,
                            () -> controller.clone("source", "original", clone));
        Mockito.verifyNoMoreInteractions(this.graphsService);
    }

    private void setField(Object object, String name, Object value)
                          throws Exception {
        Class<?> type = object.getClass();
        while (type != null) {
            try {
                Field field = type.getDeclaredField(name);
                field.setAccessible(true);
                field.set(object, value);
                return;
            } catch (NoSuchFieldException ignored) {
                type = type.getSuperclass();
            }
        }
        throw new NoSuchFieldException(name);
    }

    private void setField(Class<?> type, Object object, String name,
                          Object value) throws Exception {
        Field field = type.getDeclaredField(name);
        field.setAccessible(true);
        field.set(object, value);
    }

    private static class ScopeCapturingController extends GraphsController {

        private HugeClient client;
        private String graphspace;
        private String graph;
        private String checkedGraphSpace;

        @Override
        protected String getUser() {
            return "scope-fixture";
        }

        @Override
        protected HugeClient authClient(String graphspace, String graph) {
            this.graphspace = graphspace;
            this.graph = graph;
            return this.client;
        }

        @Override
        protected void requireGraphSpaceWrite(HugeClient client,
                                              String graphSpace) {
            this.checkedGraphSpace = graphSpace;
        }
    }
}
