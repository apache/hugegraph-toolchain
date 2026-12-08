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
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.unit;

import java.io.IOException;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.Queue;
import java.util.concurrent.ConcurrentLinkedQueue;
import java.util.concurrent.atomic.AtomicLong;

import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.http.MediaType;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;
import org.springframework.web.bind.annotation.PostMapping;

import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.algorithm.OltpAlgoController;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.algorithm.ShortestPathEntity;
import org.apache.hugegraph.entity.query.GremlinResult;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.algorithm.OltpAlgoService;
import org.apache.hugegraph.service.query.ExecuteHistoryService;
import org.apache.hugegraph.structure.constant.Traverser;
import org.apache.hugegraph.testutil.Assert;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

public class OltpAlgoControllerTest {

    private static final String GRAPH_PATH = "/graphspaces/DEFAULT/graphs/hugegraph";
    private static final String VERSIONS = """
            {"versions":{"version":"v1","core":"1.8.0","gremlin":"3.8.1","api":"0.72.0.0"}}
            """;
    private static final String PATHS_REPLY = """
            {"paths":[],"vertices":[],"edges":[]}
            """;

    @Test
    public void testShortestPathUsesGremlinCapableClient() throws Exception {
        HugeClient tokenClient = Mockito.mock(HugeClient.class);
        HugeClient gremlinClient = Mockito.mock(HugeClient.class);
        ShortestPathEntity body = new ShortestPathEntity();
        GremlinResult result = GremlinResult.builder().build();
        OltpAlgoService service = Mockito.mock(OltpAlgoService.class);
        Mockito.when(service.shortestPath(gremlinClient, body))
               .thenReturn(result);

        TestOltpAlgoController controller = new TestOltpAlgoController();
        controller.authClient = tokenClient;
        controller.gremlinClient = gremlinClient;
        this.setService(controller, service);

        GremlinResult actual = controller.shortPath("DEFAULT", "hugegraph", body);

        Assert.assertSame(result, actual);
        Assert.assertTrue(controller.gremlinClientCreated);
        Assert.assertFalse(controller.authClientCreated);
        Assert.assertEquals("DEFAULT", controller.graphSpace);
        Assert.assertEquals("hugegraph", controller.graph);
        Mockito.verify(service).shortestPath(gremlinClient, body);
        Mockito.verifyNoInteractions(tokenClient);
    }

    @Test
    public void testShortPathAliasMappingExists() throws Exception {
        Method method = OltpAlgoController.class.getDeclaredMethod("shortPathAlias",
                                                                  String.class,
                                                                  String.class,
                                                                  org.apache.hugegraph.entity.algorithm.ShortestPathEntity.class);

        PostMapping mapping = method.getAnnotation(PostMapping.class);
        Assert.assertEquals("shortpath", mapping.value()[0]);
    }

    @Test
    public void testAllShortPathAliasMappingExists() throws Exception {
        Method method = OltpAlgoController.class.getDeclaredMethod("allShortPathAlias",
                                                                  String.class,
                                                                  String.class,
                                                                  org.apache.hugegraph.entity.algorithm.AllShortestPathsEntity.class);

        PostMapping mapping = method.getAnnotation(PostMapping.class);
        Assert.assertEquals("allshortpath", mapping.value()[0]);
    }

    @Test
    public void testAdvancedPathsBindsEdgeFiltersOnTheSdkWire() throws Exception {
        this.assertEdgeStepContract("advancedPaths", "paths", """
                {"sources":{"ids":["1:marko"]},"targets":{"ids":["2:vadas"]},"max_depth":2}
                """);
    }

    @Test
    public void testJaccardPostBindsEdgeFiltersOnTheSdkWire() throws Exception {
        this.assertEdgeStepContract("jaccardSimilarity_post", "jaccardsimilarity", """
                {"vertex":"1:marko","top":3}
                """);
    }

    @Test
    public void testMultiNodeShortestPathBindsEdgeFiltersOnTheSdkWire() throws Exception {
        this.assertEdgeStepContract("multinodeshortestpath", "multinodeshortestpath", """
                {"vertices":{"ids":["1:marko","2:vadas"]},"max_depth":2}
                """);
    }

    @Test
    public void testTemplatePathsBindsRepeatingEdgeFiltersOnTheSdkWire() throws Exception {
        this.assertEdgeStepContract("templatepaths", "templatepaths", """
                {"sources":{"ids":["1:marko"]},"targets":{"ids":["2:vadas"]}}
                """);
    }

    @Test
    public void testCustomizedPathsBindsWeightedEdgeFiltersOnTheSdkWire() throws Exception {
        this.assertEdgeStepContract("customizedpaths", "customizedpaths", """
                {"sources":{"ids":["1:marko"]}}
                """);
    }

    @Test
    public void testCustomizedCrosspointsBindsNestedEdgeFiltersOnTheSdkWire() throws Exception {
        this.assertEdgeStepContract("customizedcrosspoints", "customizedcrosspoints", """
                {"sources":{"ids":["1:marko"]}}
                """);
    }

    private void assertEdgeStepContract(String route, String traverser,
                                        String requestFields) throws Exception {
        ObjectMapper mapper = new ObjectMapper();
        String downstreamPath = GRAPH_PATH + "/traversers/" + traverser;
        String hubblePath = Constant.API_VERSION + GRAPH_PATH.substring(1) +
                            "/algorithms/oltp/" + route;
        boolean repeat = "templatepaths".equals(traverser);
        boolean weighted = "customizedpaths".equals(traverser);
        boolean crosspoints = "customizedcrosspoints".equals(traverser);
        String stepPath = crosspoints ? "/path_patterns/0/steps/0" :
                          repeat || weighted ? "/steps/0" : "/step";
        boolean jaccard = "jaccardsimilarity".equals(traverser);
        Queue<JsonNode> received = new ConcurrentLinkedQueue<>();
        AtomicLong targetSkipLimit = new AtomicLong(10_000_000);
        String narrowLimitError = "The skipped degree must be in [0, 800000], but got '900000'";
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/versions", exchange -> reply(exchange, 200, VERSIONS));
        server.createContext(downstreamPath, exchange -> {
            if (!"POST".equals(exchange.getRequestMethod()) ||
                !downstreamPath.equals(exchange.getRequestURI().getPath())) {
                reply(exchange, 404, "{}");
                return;
            }
            JsonNode request = mapper.readTree(exchange.getRequestBody());
            received.add(request);
            if (weighted && request.at("/steps/0/skip_degree").asLong() > targetSkipLimit.get()) {
                reply(exchange, 400, mapper.createObjectNode().put("message", narrowLimitError).toString());
                return;
            }
            reply(exchange, 200, jaccard ? "{\"2:vadas\":0.5}" : PATHS_REPLY);
        });
        server.start();
        try (HugeClient client = HugeClient.builder("http://127.0.0.1:" + server.getAddress().getPort(),
                                                    "DEFAULT", "hugegraph").configTimeout(3).build()) {
            TestOltpAlgoController controller = new TestOltpAlgoController();
            controller.gremlinClient = client;
            OltpAlgoService service = new OltpAlgoService();
            HugeConfig config = Mockito.mock(HugeConfig.class);
            Mockito.when(config.get(HubbleOptions.GREMLIN_BATCH_QUERY_IDS)).thenReturn(1000);
            Mockito.when(config.get(HubbleOptions.GREMLIN_EDGES_TOTAL_LIMIT)).thenReturn(1000);
            Mockito.when(config.get(HubbleOptions.GREMLIN_VERTEX_DEGREE_LIMIT)).thenReturn(1000);
            ReflectionTestUtils.setField(service, "config", config);
            ReflectionTestUtils.setField(service, "historyService", Mockito.mock(ExecuteHistoryService.class));
            this.setService(controller, service);
            MockMvc mvc = MockMvcBuilders.standaloneSetup(controller).build();

            long degree = weighted ? 137 : 37;
            ObjectNode canonical = mapper.createObjectNode().put("direction", "OUT").put("degree", degree);
            if (weighted) {
                canonical.put("sample", 100).put("weight_by", "`42`").put("default_weight", 0.5)
                         .put("skip_degree", 900_000);
            } else if (!crosspoints) {
                canonical.put("skip_degree", 0);
            }
            canonical.putArray("labels").add("knows").add("created").add("edge,comma")
                     .add(" leading").add("`42`").add("edge_`23`_x");
            canonical.putObject("properties").put("weight", 2);
            if (repeat) {
                canonical.put("max_times", 3);
            }
            JsonNode wire = this.postStep(mvc, received, mapper, hubblePath, requestFields, canonical, stepPath);
            Assert.assertEquals(mapper.readTree(canonical.toString()), wire);

            ObjectNode legacy = canonical.deepCopy();
            legacy.remove("degree");
            legacy.put("max_degree", degree);
            if ("/step".equals(stepPath)) {
                JsonNode labels = legacy.remove("labels");
                if ("multinodeshortestpath".equals(traverser)) {
                    legacy.set("label", labels);
                } else {
                    legacy.put("label", "knows,created");
                }
            }
            wire = this.postStep(mvc, received, mapper, hubblePath, requestFields, legacy, stepPath);
            ObjectNode expectedLegacy = canonical.deepCopy().put("degree", Traverser.DEFAULT_MAX_DEGREE);
            if ("/step".equals(stepPath)) {
                expectedLegacy.putArray("labels");
            }
            Assert.assertEquals(mapper.readTree(expectedLegacy.toString()), wire);

            wire = this.postStep(mvc, received, mapper, hubblePath, requestFields,
                                 mapper.createObjectNode(), stepPath);
            ObjectNode defaults = mapper.createObjectNode().put("degree", Traverser.DEFAULT_MAX_DEGREE);
            if (weighted || crosspoints) {
                defaults.putNull("direction");
            } else {
                defaults.put("direction", "BOTH").put("skip_degree", Traverser.DEFAULT_SKIP_DEGREE);
            }
            if (weighted) {
                defaults.put("default_weight", Traverser.DEFAULT_WEIGHT).put("sample", Traverser.DEFAULT_SAMPLE)
                        .putNull("weight_by");
            }
            defaults.putArray("labels");
            defaults.putObject("properties");
            if (repeat) {
                defaults.put("max_times", 1);
            }
            Assert.assertEquals(mapper.readTree(defaults.toString()), wire);

            if (weighted) {
                targetSkipLimit.set(800_000);
                ExceptionAdvisor advice = new ExceptionAdvisor();
                MessageSourceHandler messages = Mockito.mock(MessageSourceHandler.class);
                Mockito.when(messages.getMessage(narrowLimitError, (String[]) null)).thenReturn(narrowLimitError);
                ReflectionTestUtils.setField(advice, "messageSourceHandler", messages);
                MockMvc withAdvice = MockMvcBuilders.standaloneSetup(controller).setControllerAdvice(advice).build();
                ObjectNode rejected = (ObjectNode) mapper.readTree(requestFields);
                rejected.putArray("steps").add(canonical);
                withAdvice.perform(post(hubblePath).contentType(MediaType.APPLICATION_JSON)
                                                   .content(rejected.toString()))
                          .andExpect(status().isOk())
                          .andExpect(jsonPath("$.status").value(Constant.STATUS_BAD_REQUEST))
                          .andExpect(jsonPath("$.message").value(narrowLimitError))
                          .andExpect(result -> Assert.assertTrue(result.getResolvedException()
                                                                 instanceof ServerException));
                JsonNode rejectedOnWire = received.poll();
                Assert.assertNotNull(rejectedOnWire);
                Assert.assertEquals(900_000, rejectedOnWire.at("/steps/0/skip_degree").asInt());
                Assert.assertTrue(received.isEmpty());
            }
        } finally {
            server.stop(0);
        }
    }

    private JsonNode postStep(MockMvc mvc, Queue<JsonNode> received, ObjectMapper mapper,
                              String hubblePath, String fields, ObjectNode step, String stepPath) throws Exception {
        ObjectNode request = (ObjectNode) mapper.readTree(fields);
        if ("/path_patterns/0/steps/0".equals(stepPath)) {
            request.putArray("path_patterns").addObject().putArray("steps").add(step);
        } else if ("/steps/0".equals(stepPath)) {
            request.putArray("steps").add(step).addObject().put("direction", "IN").put("degree", 179);
        } else {
            request.set("step", step);
        }
        mvc.perform(post(hubblePath).contentType(MediaType.APPLICATION_JSON).content(request.toString()))
           .andExpect(status().isOk());
        JsonNode actual = received.poll();
        Assert.assertNotNull(actual);
        Assert.assertTrue(received.isEmpty());
        if ("/steps/0".equals(stepPath)) {
            Assert.assertEquals(2, actual.path("steps").size());
            Assert.assertEquals("IN", actual.at("/steps/1/direction").asText());
            Assert.assertEquals(179, actual.at("/steps/1/degree").asInt());
            if (hubblePath.endsWith("/templatepaths")) {
                Assert.assertEquals(1, actual.at("/steps/1/max_times").asInt());
            }
        } else if ("/path_patterns/0/steps/0".equals(stepPath)) {
            Assert.assertEquals(1, actual.path("path_patterns").size());
            Assert.assertEquals(1, actual.at("/path_patterns/0/steps").size());
        }
        return actual.at(stepPath);
    }

    private static void reply(HttpExchange exchange, int status, String body) throws IOException {
        try {
            byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", MediaType.APPLICATION_JSON_VALUE);
            exchange.sendResponseHeaders(status, bytes.length);
            exchange.getResponseBody().write(bytes);
        } finally {
            exchange.close();
        }
    }

    private void setService(OltpAlgoController controller,
                            OltpAlgoService service) throws Exception {
        Field field = OltpAlgoController.class.getDeclaredField("service");
        field.setAccessible(true);
        field.set(controller, service);
    }

    private static class TestOltpAlgoController extends OltpAlgoController {

        private HugeClient authClient;
        private HugeClient gremlinClient;
        private boolean authClientCreated;
        private boolean gremlinClientCreated;
        private String graphSpace;
        private String graph;

        @Override
        protected HugeClient authClient(String graphSpace, String graph) {
            this.authClientCreated = true;
            this.graphSpace = graphSpace;
            this.graph = graph;
            return this.authClient;
        }

        @Override
        protected HugeClient authGremlinClient(String graphSpace, String graph) {
            this.gremlinClientCreated = true;
            this.graphSpace = graphSpace;
            this.graph = graph;
            return this.gremlinClient;
        }
    }
}
