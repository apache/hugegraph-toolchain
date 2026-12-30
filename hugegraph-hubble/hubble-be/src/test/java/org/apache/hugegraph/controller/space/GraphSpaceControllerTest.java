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

package org.apache.hugegraph.controller.space;

import java.lang.reflect.Field;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.mockito.ArgumentCaptor;
import org.mockito.InOrder;
import org.mockito.Mockito;
import org.mockito.invocation.InvocationOnMock;
import org.springframework.http.MediaType;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;
import org.springframework.test.util.ReflectionTestUtils;

import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.BaseController;
import org.apache.hugegraph.driver.AuthManager;
import org.apache.hugegraph.driver.GraphSpaceManager;
import org.apache.hugegraph.driver.GraphsManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.VariablesManager;
import org.apache.hugegraph.driver.SchemaTemplateManager;
import org.apache.hugegraph.entity.space.BuiltInEntity;
import org.apache.hugegraph.entity.space.GraphSpaceEntity;
import org.apache.hugegraph.exception.ForbiddenException;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.rest.RestResult;
import org.apache.hugegraph.service.auth.UserService;
import org.apache.hugegraph.service.auth.AuthModeService;
import org.apache.hugegraph.service.graphs.GraphsService;
import org.apache.hugegraph.service.load.LoadTaskService;
import org.apache.hugegraph.service.query.QueryService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.apache.hugegraph.structure.space.GraphSpace;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.JsonUtil;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.put;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

public class GraphSpaceControllerTest {

    private static final String BUILT_IN_PREFIX_NEIGHBOR = Constant.BUILT_IN + "_backup";

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testAnonymousBriefListUsesMetadataRoute() throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphSpaceService service = Mockito.mock(GraphSpaceService.class);
        TestGraphSpaceController controller = new TestGraphSpaceController(client);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(authMode.anonymous()).thenReturn(true);
        controller.config = config;
        ReflectionTestUtils.setField(controller, "authMode", authMode);
        ReflectionTestUtils.setField(controller, "graphSpaceService", service);

        MockMvcBuilders.standaloneSetup(controller).build()
                       .perform(get("/api/v1.3/graphspaces")
                                .param("brief", "true"))
                       .andExpect(status().isOk());

        Mockito.verify(service).queryBriefPage(client, "", "", 1, 100,
                                               true, false, "");
        Mockito.verifyNoMoreInteractions(service);
    }

    @Test
    public void testBriefListForwardsSearchPageAndSelectedSpace() throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphSpaceService service = Mockito.mock(GraphSpaceService.class);
        TestGraphSpaceController controller = new TestGraphSpaceController(client);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(authMode.anonymous()).thenReturn(true);
        controller.config = config;
        ReflectionTestUtils.setField(controller, "authMode", authMode);
        ReflectionTestUtils.setField(controller, "graphSpaceService", service);

        MockMvcBuilders.standaloneSetup(controller).build()
                       .perform(get("/api/v1.3/graphspaces")
                                .param("brief", "true").param("query", "alias")
                                .param("page_no", "2").param("page_size", "100")
                                .param("selected", "late_space"))
                       .andExpect(status().isOk());

        Mockito.verify(service).queryBriefPage(client, "alias", "", 2, 100,
                                               true, false, "late_space");
        Mockito.verifyNoMoreInteractions(service);
    }

    @Test
    public void testHttpStoragePrecisionSurvivesEntityWireWithoutCoercingLegacyConfigs() throws Exception {
        String[] values = {"524288", "\"524288\"", "null", "-1", "{}"};
        for (int i = 0; i < values.length; i++) {
            okhttp3.Response response = Mockito.mock(okhttp3.Response.class, Mockito.RETURNS_DEEP_STUBS);
            Mockito.when(response.code()).thenReturn(200);
            Mockito.when(response.body().string()).thenReturn(
                    "{\"name\":\"shop\",\"storage_used_kb\":" + values[i] +
                    ",\"storage_used\":3,\"storage_percent\":0.03}");
            GraphSpace space = new RestResult(response).readObject(GraphSpace.class);
            GraphSpaceEntity entity = GraphSpaceEntity.fromGraphSpace(space);
            Map<?, ?> wire = JsonUtil.fromJson(JsonUtil.toJson(entity), Map.class);
            Assert.assertEquals(i == 0 ? 524288 : null, wire.get("storage_used_kb"));
            Assert.assertEquals(3, wire.get("storage_used"));
            Assert.assertEquals(0.03, (Double) wire.get("storage_percent"), 0.000001);
        }
    }

    @Test
    public void testStandaloneDetailNeverContainsDataPlaneSecrets() {
        GraphSpaceController controller = new GraphSpaceController();
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        controller.config = config;
        ReflectionTestUtils.setField(controller, "graphSpaceService",
                                     new GraphSpaceService());

        @SuppressWarnings("unchecked")
        Map<String, Object> detail =
                (Map<String, Object>) controller.get("DEFAULT");

        Assert.assertEquals("DEFAULT", detail.get("name"));
        Assert.assertFalse(detail.containsKey("dp_username"));
        Assert.assertFalse(detail.containsKey("dp_password"));
        Assert.assertFalse(detail.containsKey("configs"));
    }

    @Test
    public void testPdDetailResponseNeverContainsDataPlaneSecrets() {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphSpaceManager manager = Mockito.mock(GraphSpaceManager.class);
        AuthManager auth = Mockito.mock(AuthManager.class);
        GraphsService graphsService = Mockito.mock(GraphsService.class);
        UserService userService = Mockito.mock(UserService.class);
        GraphSpace graphSpace = new GraphSpace("public");
        graphSpace.setDpUserName("dp-user");
        graphSpace.setDpPassWord("dp-secret");
        graphSpace.setConfigs(new java.util.HashMap<>());
        Mockito.when(client.graphSpace()).thenReturn(manager);
        Mockito.when(client.auth()).thenReturn(auth);
        Mockito.when(manager.getGraphSpace("public")).thenReturn(graphSpace);
        Mockito.when(auth.isSuperAdmin()).thenReturn(false);
        Mockito.when(graphsService.listGraphNames(client, "public", ""))
               .thenReturn(java.util.Collections.emptySet());

        GraphSpaceService service = new GraphSpaceService();
        ReflectionTestUtils.setField(service, "graphsService", graphsService);
        ReflectionTestUtils.setField(service, "userService", userService);
        TestGraphSpaceController controller =
                new TestGraphSpaceController(client);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        controller.config = config;
        ReflectionTestUtils.setField(controller, "userService", userService);
        ReflectionTestUtils.setField(controller, "graphSpaceService", service);

        @SuppressWarnings("unchecked")
        Map<String, Object> detail =
                (Map<String, Object>) controller.get("public");

        Assert.assertEquals("public", detail.get("name"));
        Assert.assertFalse(detail.containsKey("dp_username"));
        Assert.assertFalse(detail.containsKey("dp_password"));
        Assert.assertFalse(detail.containsKey("configs"));
    }

    @Test
    public void testAnonymousEndpointsUseOnlyPublicGraphSpaces() {
        HugeClient client = Mockito.mock(HugeClient.class);
        GraphSpaceService graphSpaceService = Mockito.mock(
                                                GraphSpaceService.class);
        TestGraphSpaceController controller =
                new TestGraphSpaceController(client);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(authMode.anonymous()).thenReturn(true);
        Mockito.when(graphSpaceService.listAnonymous(client))
               .thenReturn(java.util.Collections.singletonList("public"));
        Mockito.when(graphSpaceService.getAnonymous(client, "public"))
               .thenReturn(java.util.Collections.singletonMap("name", "public"));
        Mockito.when(graphSpaceService.isAuthForAnonymous(client, "public"))
               .thenReturn(false);
        controller.config = config;
        ReflectionTestUtils.setField(controller, "authMode", authMode);
        ReflectionTestUtils.setField(controller, "graphSpaceService",
                                     graphSpaceService);

        @SuppressWarnings("unchecked")
        Map<String, Object> names = (Map<String, Object>) controller.list();
        @SuppressWarnings("unchecked")
        Map<String, Object> detail =
                (Map<String, Object>) controller.get("public");
        @SuppressWarnings("unchecked")
        Map<String, Object> auth =
                (Map<String, Object>) controller.isAuth("public");

        Assert.assertEquals(java.util.Collections.singletonList("public"),
                            names.get("graphspaces"));
        Assert.assertEquals("public", detail.get("name"));
        Assert.assertEquals(false, auth.get("auth"));
        Mockito.verify(graphSpaceService, Mockito.never()).listAll(client);
        Mockito.verify(graphSpaceService, Mockito.never())
               .isAuth(client, "public");
        Mockito.verify(graphSpaceService, Mockito.never())
               .getWithoutAdmins(client, "public");
        Mockito.verify(graphSpaceService, Mockito.never())
               .evCount(client, "public");
    }

    @Test
    public void testAuthenticatedEndpointsUseOnlyAccessibleGraphSpaces() {
        HugeClient client = Mockito.mock(HugeClient.class);
        UserService userService = Mockito.mock(UserService.class);
        GraphSpaceService graphSpaceService = Mockito.mock(
                                                GraphSpaceService.class);
        TestGraphSpaceController controller =
                new TestGraphSpaceController(client);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        Mockito.when(userService.isSuperAdmin(client)).thenReturn(false);
        Mockito.when(graphSpaceService.listAccessible(client))
               .thenReturn(java.util.Collections.singletonList("member"));
        Mockito.when(graphSpaceService.isAuthForAccessible(client, "member"))
               .thenReturn(true);
        GraphSpaceEntity entity = new GraphSpaceEntity();
        entity.setName("member");
        Mockito.when(graphSpaceService.getAccessibleWithAdmins(client,
                                                               "member"))
               .thenReturn(entity);
        Mockito.when(graphSpaceService.toView(entity))
               .thenReturn(java.util.Collections.singletonMap("name",
                                                               "member"));
        controller.config = config;
        ReflectionTestUtils.setField(controller, "userService", userService);
        ReflectionTestUtils.setField(controller, "graphSpaceService",
                                     graphSpaceService);

        @SuppressWarnings("unchecked")
        Map<String, Object> names = (Map<String, Object>) controller.list();
        @SuppressWarnings("unchecked")
        Map<String, Object> detail =
                (Map<String, Object>) controller.get("member");
        @SuppressWarnings("unchecked")
        Map<String, Object> auth =
                (Map<String, Object>) controller.isAuth("member");

        Assert.assertEquals(java.util.Collections.singletonList("member"),
                            names.get("graphspaces"));
        Assert.assertEquals("member", detail.get("name"));
        Assert.assertEquals(true, auth.get("auth"));
        Mockito.verify(graphSpaceService, Mockito.never()).listAll(client);
        Mockito.verify(graphSpaceService, Mockito.never())
               .isAuth(client, "member");
        Mockito.verify(graphSpaceService, Mockito.never())
               .getWithAdmins(client, "member");
    }

    @Test
    public void testApplyDefaultsForOptionalResourceLimits() {
        GraphSpaceEntity graphSpace = new GraphSpaceEntity();

        GraphSpaceController.applyResourceDefaults(graphSpace);

        Assert.assertEquals(100, graphSpace.getMaxGraphNumber());
        Assert.assertEquals(100, graphSpace.getMaxRoleNumber());
        Assert.assertEquals(128, graphSpace.getCpuLimit());
        Assert.assertEquals(128, graphSpace.getMemoryLimit());
        Assert.assertEquals(0, graphSpace.getComputeCpuLimit());
        Assert.assertEquals(0, graphSpace.getComputeMemoryLimit());
        Assert.assertEquals(256, graphSpace.getStorageLimit());
        Map<?, ?> wire = JsonUtil.fromJson(JsonUtil.toJson(graphSpace.convertReq()), Map.class);
        Assert.assertFalse(wire.containsKey("compute_cpu_limit"));
        Assert.assertFalse(wire.containsKey("compute_memory_limit"));
        Assert.assertEquals(128, wire.get("cpu_limit"));
    }

    @Test
    public void testOmittedComputeLimitsKeepInheritanceSentinel() {
        GraphSpaceEntity graphSpace = new GraphSpaceEntity();
        graphSpace.setCpuLimit(4);
        graphSpace.setMemoryLimit(8);

        GraphSpaceController.applyResourceDefaults(graphSpace);

        Assert.assertEquals(0, graphSpace.getComputeCpuLimit());
        Assert.assertEquals(0, graphSpace.getComputeMemoryLimit());
    }

    @Test
    public void testExplicitZeroSurvivesDefaultsAndNegativeComputeIsRejected() {
        GraphSpaceEntity graphSpace = JsonUtil.fromJson(
                "{\"compute_cpu_limit\":0,\"compute_memory_limit\":0}", GraphSpaceEntity.class);
        GraphSpaceController.applyResourceDefaults(graphSpace);
        Assert.assertEquals(0, graphSpace.getComputeCpuLimit());
        Assert.assertEquals(0, graphSpace.getComputeMemoryLimit());
        Map<?, ?> wire = JsonUtil.fromJson(JsonUtil.toJson(graphSpace.convertReq()), Map.class);
        Assert.assertEquals(0, wire.get("compute_cpu_limit"));
        Assert.assertEquals(0, wire.get("compute_memory_limit"));
        graphSpace.setComputeCpuLimit(-1);
        Assert.assertThrows(IllegalArgumentException.class,
                            () -> GraphSpaceController.applyResourceDefaults(graphSpace));
        graphSpace.setComputeCpuLimit(0);
        graphSpace.setComputeMemoryLimit(-1);
        Assert.assertThrows(IllegalArgumentException.class,
                            () -> GraphSpaceController.applyResourceDefaults(graphSpace));
    }

    @Test
    public void testUpdatePreservesStorageWhenMissingNullOrZero() throws Exception {
        assertStorageUpdate("", 0);
        assertStorageUpdate(",\"storage_limit\":null", 0);
        assertStorageUpdate(",\"storage_limit\":0", 0);
        assertStorageUpdate(",\"storage_limit\":10240", 10240);
        assertStorageUpdate(",\"storage_limit\":512", 512);
    }

    private static void assertStorageUpdate(String fields, int expected) throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        UserService users = Mockito.mock(UserService.class);
        GraphSpaceService service = Mockito.mock(GraphSpaceService.class);
        TestGraphSpaceController controller = controller(client, users, service);
        Mockito.when(users.isSuperAdmin(client)).thenReturn(true);
        GraphSpaceEntity previous = new GraphSpaceEntity();
        Mockito.when(service.getWithAdmins(client, "space")).thenReturn(previous);
        Mockito.when(service.toView(previous)).thenReturn(java.util.Collections.emptyMap());
        MockMvcBuilders.standaloneSetup(controller).build()
                       .perform(put("/api/v1.3/graphspaces/space")
                                .contentType(MediaType.APPLICATION_JSON)
                                .content("{\"cpu_limit\":4,\"memory_limit\":8" + fields + "}"))
                       .andExpect(status().isOk());
        ArgumentCaptor<GraphSpace> updated = ArgumentCaptor.forClass(GraphSpace.class);
        Mockito.verify(service).update(Mockito.eq(client), updated.capture());
        Map<?, ?> wire = JsonUtil.fromJson(JsonUtil.toJson(updated.getValue().convertReq()), Map.class);
        Assert.assertEquals(expected, wire.get("storage_limit"));
    }

    @Test
    public void testUpdateComputePresenceAndSdkWireSerialization() throws Exception {
        assertComputeUpdate("", null, null);
        assertComputeUpdate(",\"compute_cpu_limit\":null,\"compute_memory_limit\":null", 0, 0);
        assertComputeUpdate(",\"compute_cpu_limit\":0", 0, null);
        assertComputeUpdate(",\"compute_cpu_limit\":0,\"compute_memory_limit\":0", 0, 0);
        assertComputeUpdate(",\"compute_cpu_limit\":8,\"compute_memory_limit\":16", 8, 16);
    }

    private static void assertComputeUpdate(String fields, Integer expectedCpu,
                                            Integer expectedMemory) throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        UserService users = Mockito.mock(UserService.class);
        GraphSpaceService service = Mockito.mock(GraphSpaceService.class);
        TestGraphSpaceController controller = controller(client, users, service);
        Mockito.when(users.isSuperAdmin(client)).thenReturn(true);
        GraphSpaceEntity previous = new GraphSpaceEntity();
        Mockito.when(service.getWithAdmins(client, "space")).thenReturn(previous);
        Mockito.when(service.toView(previous)).thenReturn(java.util.Collections.emptyMap());
        MockMvc mvc = MockMvcBuilders.standaloneSetup(controller).build();
        mvc.perform(put("/api/v1.3/graphspaces/space")
                    .contentType(MediaType.APPLICATION_JSON)
                    .content("{\"cpu_limit\":4,\"memory_limit\":8" + fields + "}"))
           .andExpect(status().isOk());
        ArgumentCaptor<GraphSpace> updated = ArgumentCaptor.forClass(GraphSpace.class);
        Mockito.verify(service).update(Mockito.eq(client), updated.capture());
        Map<?, ?> wire = JsonUtil.fromJson(JsonUtil.toJson(updated.getValue().convertReq()), Map.class);
        Assert.assertEquals(expectedCpu != null, wire.containsKey("compute_cpu_limit"));
        Assert.assertEquals(expectedMemory != null, wire.containsKey("compute_memory_limit"));
        Assert.assertEquals(expectedCpu, wire.get("compute_cpu_limit"));
        Assert.assertEquals(expectedMemory, wire.get("compute_memory_limit"));
        Mockito.verify(service, Mockito.never()).getWithoutAdmins(Mockito.any(), Mockito.anyString());
        Assert.assertFalse(JsonUtil.toJson(updated.getValue()).contains("Provided"));
    }

    @Test
    public void testApplyDefaultsPreservesExplicitResourceLimits() {
        GraphSpaceEntity graphSpace = new GraphSpaceEntity();
        graphSpace.setMaxGraphNumber(2);
        graphSpace.setMaxRoleNumber(3);
        graphSpace.setCpuLimit(4);
        graphSpace.setMemoryLimit(5);
        graphSpace.setComputeCpuLimit(6);
        graphSpace.setComputeMemoryLimit(7);
        graphSpace.setStorageLimit(8);

        GraphSpaceController.applyResourceDefaults(graphSpace);

        Assert.assertEquals(2, graphSpace.getMaxGraphNumber());
        Assert.assertEquals(3, graphSpace.getMaxRoleNumber());
        Assert.assertEquals(4, graphSpace.getCpuLimit());
        Assert.assertEquals(5, graphSpace.getMemoryLimit());
        Assert.assertEquals(6, graphSpace.getComputeCpuLimit());
        Assert.assertEquals(7, graphSpace.getComputeMemoryLimit());
        Assert.assertEquals(8, graphSpace.getStorageLimit());
    }

    @Test
    public void testCreateUsesHubbleAuthenticationMode() throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        UserService userService = Mockito.mock(UserService.class);
        GraphSpaceService graphSpaceService = Mockito.mock(
                                                GraphSpaceService.class);
        TestGraphSpaceController controller = controller(
                                              client, userService,
                                              graphSpaceService);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(authMode.enabled()).thenReturn(true);
        Mockito.when(userService.isSuperAdmin(client)).thenReturn(true);
        ReflectionTestUtils.setField(controller, "authMode", authMode);

        GraphSpaceEntity graphSpace = new GraphSpaceEntity();
        graphSpace.setName("secured");
        graphSpace.setAuth(false);
        Mockito.when(graphSpaceService.getWithAdmins(client, "secured"))
               .thenReturn(graphSpace);
        Mockito.when(graphSpaceService.toView(graphSpace))
               .thenReturn(java.util.Collections.singletonMap("name",
                                                               "secured"));

        controller.add(graphSpace);

        ArgumentCaptor<GraphSpace> created =
                ArgumentCaptor.forClass(GraphSpace.class);
        Mockito.verify(graphSpaceService).create(Mockito.eq(client),
                                                 created.capture());
        Assert.assertTrue(created.getValue().isAuth());
    }

    @Test
    public void testOnlySuperadminCanMutateGraphSpaces() throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        UserService userService = Mockito.mock(UserService.class);
        GraphSpaceService graphSpaceService = Mockito.mock(
                                                GraphSpaceService.class);
        TestGraphSpaceController controller = controller(
                                              client, userService,
                                              graphSpaceService);
        Mockito.when(userService.isSuperAdmin(client)).thenReturn(false);

        assertForbidden(() -> controller.add(new GraphSpaceEntity()));
        assertForbidden(() -> controller.update("foreign",
                                                new GraphSpaceEntity()));
        assertForbidden(() -> controller.delete("foreign"));
        assertForbidden(() -> controller.initBuiltIn(new BuiltInEntity()));

        Mockito.verifyNoInteractions(graphSpaceService);
        Mockito.when(userService.isSuperAdmin(client)).thenReturn(true);
        Assert.assertSame(client, controller.requireGlobalManager());
    }

    @Test
    public void testAnonymousModeCannotMutateGraphSpaces() throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        UserService userService = Mockito.mock(UserService.class);
        GraphSpaceService graphSpaceService = Mockito.mock(
                                                GraphSpaceService.class);
        TestGraphSpaceController controller = controller(
                                              client, userService,
                                              graphSpaceService);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(authMode.anonymous()).thenReturn(true);
        ReflectionTestUtils.setField(controller, "authMode",
                                     authMode);

        assertForbidden(() -> controller.add(new GraphSpaceEntity()));

        Mockito.verifyNoInteractions(userService, graphSpaceService);
    }

    @Test
    public void testForbiddenGraphSpaceMutationUsesHttpAndBody403()
            throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        UserService userService = Mockito.mock(UserService.class);
        GraphSpaceService graphSpaceService = Mockito.mock(
                                                GraphSpaceService.class);
        TestGraphSpaceController controller = controller(
                                              client, userService,
                                              graphSpaceService);
        Mockito.when(userService.isSuperAdmin(client)).thenReturn(false);
        MockMvc mvc = MockMvcBuilders.standaloneSetup(controller)
                                     .setControllerAdvice(
                                             new ExceptionAdvisor())
                                     .build();

        mvc.perform(post("/api/v1.3/graphspaces")
                    .contentType(MediaType.APPLICATION_JSON)
                    .content("{}"))
           .andExpect(status().isForbidden())
           .andExpect(jsonPath("$.status").value(403));

        Mockito.verifyNoInteractions(graphSpaceService);
    }

    @Test
    public void testBuiltInInitializationKeepsExistingSpaceTemplateAndSamples()
            throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.addAll(List.of(BUILT_IN_PREFIX_NEIGHBOR, Constant.BUILT_IN));
        fixture.templates.addAll(List.of("hlm", "custom"));
        fixture.graphs.addAll(List.of("hlm", "covid19", "custom"));

        fixture.controller.initBuiltIn(new BuiltInEntity());
        MockMvcBuilders.standaloneSetup(fixture.controller)
                       .setControllerAdvice(new ResponseAdvisor())
                       .build()
                       .perform(post("/api/v1.3/graphspaces/builtin")
                                .contentType(MediaType.APPLICATION_JSON)
                                .content("{}"))
                       .andExpect(status().isOk())
                       .andExpect(jsonPath("$.data.preserved_samples").isEmpty())
                       .andExpect(jsonPath("$.data.unverified_samples[0]").value("hlm"))
                       .andExpect(jsonPath("$.data.unverified_samples[1]").value("covid19"))
                       .andExpect(jsonPath("$.data.missing_templates[0]").value("covid19"));

        Assert.assertEquals(List.of(BUILT_IN_PREFIX_NEIGHBOR, Constant.BUILT_IN), fixture.spaces);
        Assert.assertEquals(List.of("hlm", "custom"), fixture.templates);
        Assert.assertEquals(List.of("hlm", "covid19", "custom"), fixture.graphs);
        Mockito.verify(fixture.spaceManager, Mockito.times(2)).listGraphSpace();
        Mockito.verify(fixture.templateManager, Mockito.times(2)).listSchemTemplate();
        Mockito.verify(fixture.graphManager, Mockito.times(2)).listGraph();
        Mockito.verifyNoMoreInteractions(fixture.spaceManager, fixture.templateManager,
                                         fixture.graphManager);
        Mockito.verifyNoInteractions(fixture.query, fixture.loader);
    }

    @Test
    public void testBuiltInInitializationCreatesMissingSamplesWithoutWritingTemplates()
            throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(BUILT_IN_PREFIX_NEIGHBOR);
        fixture.templates.add("hlm_backup");
        fixture.graphs.add("hlm_backup");

        MockMvcBuilders.standaloneSetup(fixture.controller)
                       .setControllerAdvice(new ResponseAdvisor())
                       .build()
                       .perform(post("/api/v1.3/graphspaces/builtin")
                                .contentType(MediaType.APPLICATION_JSON)
                                .content("{}"))
                       .andExpect(status().isOk())
                       .andExpect(jsonPath("$.data.preserved_samples").isEmpty())
                       .andExpect(jsonPath("$.data.missing_templates[0]").value("hlm"))
                       .andExpect(jsonPath("$.data.missing_templates[1]").value("covid19"));
        Assert.assertEquals(Map.of("preserved_samples", List.of("hlm", "covid19"),
                                   "missing_templates", List.of("hlm", "covid19")),
                            fixture.controller.initBuiltIn(new BuiltInEntity()));

        Assert.assertEquals(List.of(BUILT_IN_PREFIX_NEIGHBOR, Constant.BUILT_IN), fixture.spaces);
        Assert.assertEquals(List.of("hlm_backup"), fixture.templates);
        Assert.assertEquals(List.of("hlm_backup", "hlm", "covid19"), fixture.graphs);
        InOrder order = Mockito.inOrder(fixture.client, fixture.spaceManager,
                                        fixture.templateManager, fixture.graphManager,
                                        fixture.query, fixture.loader);
        order.verify(fixture.spaceManager).createGraphSpace(Mockito.argThat(
                space -> space.getName().equals(Constant.BUILT_IN) &&
                         "built_in".equals(space.getOlapNamespace()) &&
                         "built_in".equals(space.getOltpNamespace())));
        order.verify(fixture.client).assignGraph(Constant.BUILT_IN, null);
        order.verify(fixture.templateManager).listSchemTemplate();
        order.verify(fixture.graphManager).createGraph(Mockito.eq("hlm"), Mockito.anyString());
        order.verify(fixture.client).assignGraph(Constant.BUILT_IN, "hlm");
        order.verify(fixture.query).executeGremlinQuery(Mockito.eq(fixture.client), Mockito.any());
        order.verify(fixture.client).assignGraph(Constant.BUILT_IN, null);
        order.verify(fixture.loader).covid19InputsAvailable();
        order.verify(fixture.graphManager).createGraph(Mockito.eq("covid19"), Mockito.anyString());
        order.verify(fixture.loader).startCovid19(Mockito.argThat(
                connection -> "covid19".equals(connection.getGraph())),
                Mockito.eq(Constant.BUILT_IN), Mockito.eq("covid19"), Mockito.eq(fixture.client));
        Mockito.verify(fixture.templateManager, Mockito.times(2)).listSchemTemplate();
        Mockito.verifyNoMoreInteractions(fixture.templateManager, fixture.query, fixture.loader);
    }

    @Test
    public void testBuiltInSamplesChooseFreeNicknamesAndKeepCanonicalGraphNames() throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(Constant.BUILT_IN);
        Map<String, String> existing = Map.of("custom_hlm", "红楼梦",
                                              "other_hlm", "红楼梦_2",
                                              "custom_covid", "新冠患者轨迹追溯");
        fixture.graphs.addAll(existing.keySet());
        fixture.nicknames.putAll(existing);

        fixture.controller.initBuiltIn(new BuiltInEntity());
        fixture.controller.initBuiltIn(new BuiltInEntity());

        Assert.assertEquals("红楼梦_3", fixture.nicknames.get("hlm"));
        Assert.assertEquals("新冠患者轨迹追溯_2", fixture.nicknames.get("covid19"));
        existing.forEach((name, nickname) -> Assert.assertEquals(nickname, fixture.nicknames.get(name)));
        Mockito.verify(fixture.query).executeGremlinQuery(Mockito.eq(fixture.client), Mockito.any());
        Mockito.verify(fixture.loader).startCovid19(Mockito.any(), Mockito.eq(Constant.BUILT_IN),
                                                    Mockito.eq("covid19"), Mockito.eq(fixture.client));
    }

    @Test
    public void testBuiltInInitializationReportsMissingTemplateAndSeedsSamplesOnRetry()
            throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        IllegalStateException failure = new IllegalStateException("template list failed");
        Mockito.when(fixture.templateManager.listSchemTemplate()).thenThrow(failure)
               .thenAnswer(call -> List.copyOf(fixture.templates));

        assertInitializationFailure(fixture, failure);

        Assert.assertEquals(List.of(Constant.BUILT_IN), fixture.spaces);
        Mockito.verifyNoInteractions(fixture.graphManager, fixture.query, fixture.loader);
        fixture.templates.add("hlm");
        Assert.assertEquals(Map.of("preserved_samples", List.of(), "missing_templates", List.of("covid19")),
                            fixture.controller.initBuiltIn(new BuiltInEntity()));
        Assert.assertEquals(List.of("hlm"), fixture.templates);
        Assert.assertEquals(List.of("hlm", "covid19"), fixture.graphs);
        Mockito.verify(fixture.spaceManager).createGraphSpace(Mockito.any());
        Mockito.verify(fixture.templateManager, Mockito.times(2)).listSchemTemplate();
        Mockito.verifyNoMoreInteractions(fixture.templateManager);
        Mockito.verify(fixture.query).executeGremlinQuery(Mockito.eq(fixture.client), Mockito.any());
        Mockito.verify(fixture.loader).startCovid19(Mockito.any(), Mockito.eq(Constant.BUILT_IN),
                                                    Mockito.eq("covid19"), Mockito.eq(fixture.client));
    }

    @Test
    public void testMissingCovidDataWarnsBeforeGraphCreationAndCanBeRetried() throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        Path schema = this.folder.newFile("schema.groovy").toPath();
        Path mapping = this.folder.newFile("struct.json").toPath();
        Path data = this.folder.getRoot().toPath().resolve("people.csv");
        Files.writeString(mapping, """
                {"version":"2.0","structs":[{"id":"person",
                  "input":{"type":"FILE","path":%s},
                  "vertices":[{"label":"person"}]}]}
                """.formatted(JsonUtil.toJson(data.toString())));
        Mockito.when(fixture.loader.covid19InputsAvailable()).thenAnswer(call ->
                ReflectionTestUtils.invokeMethod(LoadTaskService.class, "sampleInputsAvailable",
                                                 schema.toString(), mapping.toString()));
        MockMvc mvc = MockMvcBuilders.standaloneSetup(fixture.controller)
                                     .setControllerAdvice(new ExceptionAdvisor(), new ResponseAdvisor())
                                     .build();

        mvc.perform(post("/api/v1.3/graphspaces/builtin").contentType(MediaType.APPLICATION_JSON)
                    .content("{}"))
           .andExpect(status().isOk())
           .andExpect(jsonPath("$.data.preserved_samples").isEmpty())
           .andExpect(jsonPath("$.data.missing_templates[0]").value("hlm"))
           .andExpect(jsonPath("$.data.unavailable_samples[0]").value("covid19"));

        Assert.assertEquals(List.of(Constant.BUILT_IN), fixture.spaces);
        Assert.assertEquals(List.of("hlm"), fixture.graphs);
        Mockito.verify(fixture.graphManager, Mockito.never())
               .createGraph(Mockito.eq("covid19"), Mockito.anyString());
        Mockito.verify(fixture.loader).covid19InputsAvailable();
        Mockito.verifyNoMoreInteractions(fixture.loader);

        Files.writeString(data, "name\nAlice\n");
        mvc.perform(post("/api/v1.3/graphspaces/builtin").contentType(MediaType.APPLICATION_JSON)
                    .content("{}"))
           .andExpect(status().isOk())
           .andExpect(jsonPath("$.data.preserved_samples[0]").value("hlm"))
           .andExpect(jsonPath("$.data.unavailable_samples").doesNotExist());

        Assert.assertEquals(List.of("hlm", "covid19"), fixture.graphs);
        Mockito.verify(fixture.query).executeGremlinQuery(Mockito.eq(fixture.client), Mockito.any());
        Mockito.verify(fixture.loader).startCovid19(Mockito.any(), Mockito.eq(Constant.BUILT_IN),
                                                    Mockito.eq("covid19"), Mockito.eq(fixture.client));
    }

    @Test
    public void testBuiltInInitializationSeedsOnlyAfterGraphCreationSucceeds()
            throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(Constant.BUILT_IN);
        fixture.templates.addAll(List.of("hlm", "covid19"));
        IllegalStateException failure = new IllegalStateException("sample create failed");
        Mockito.doThrow(failure).doAnswer(fixture::createGraph)
               .when(fixture.graphManager).createGraph(Mockito.eq("hlm"), Mockito.anyString());

        assertInitializationFailure(fixture, failure);

        Assert.assertTrue(fixture.graphs.isEmpty());
        Mockito.verifyNoInteractions(fixture.query, fixture.loader);
        fixture.controller.initBuiltIn(new BuiltInEntity());

        Assert.assertEquals(List.of("hlm", "covid19"), fixture.graphs);
        Mockito.verify(fixture.query).executeGremlinQuery(Mockito.eq(fixture.client), Mockito.any());
        Mockito.verify(fixture.loader).startCovid19(Mockito.any(), Mockito.eq(Constant.BUILT_IN),
                                                    Mockito.eq("covid19"), Mockito.eq(fixture.client));
    }

    @Test
    public void testHlmSeedFailureWarnsOnRetryWithoutReseeding()
            throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        IllegalStateException failure = new IllegalStateException("sample seed failed");
        Mockito.when(fixture.query.executeGremlinQuery(Mockito.eq(fixture.client), Mockito.any()))
               .thenThrow(failure);

        assertInitializationFailure(fixture, failure);

        Assert.assertEquals(List.of("hlm"), fixture.graphs);
        Mockito.verifyNoInteractions(fixture.loader);
        fixture.recreateGraphService();
        BuiltInEntity request = new BuiltInEntity();
        request.initCovid19 = false;
        Assert.assertEquals(Map.of("preserved_samples", List.of(),
                                   "missing_templates", List.of("hlm", "covid19"),
                                   "incomplete_samples", List.of("hlm")),
                            fixture.controller.initBuiltIn(request));

        Assert.assertEquals(List.of("hlm"), fixture.graphs);
        Mockito.verify(fixture.query).executeGremlinQuery(Mockito.eq(fixture.client), Mockito.any());
        Mockito.verifyNoInteractions(fixture.loader);
    }

    @Test
    public void testCovidSeedFailureWarnsOnRetryWithoutReseeding() throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(Constant.BUILT_IN);
        fixture.graphs.add("hlm");
        IllegalStateException failure = new IllegalStateException("COVID sample seed failed");
        Mockito.doThrow(failure).when(fixture.loader)
               .startCovid19(Mockito.any(), Mockito.eq(Constant.BUILT_IN),
                             Mockito.eq("covid19"), Mockito.eq(fixture.client));

        assertInitializationFailure(fixture, failure);
        fixture.recreateGraphService();

        MockMvcBuilders.standaloneSetup(fixture.controller)
                       .setControllerAdvice(new ResponseAdvisor())
                       .build()
                       .perform(post("/api/v1.3/graphspaces/builtin")
                                .contentType(MediaType.APPLICATION_JSON)
                                .content("{}"))
                       .andExpect(status().isOk())
                       .andExpect(jsonPath("$.data.preserved_samples").isEmpty())
                       .andExpect(jsonPath("$.data.unverified_samples[0]").value("hlm"))
                       .andExpect(jsonPath("$.data.incomplete_samples[0]").value("covid19"));

        Assert.assertEquals(List.of("hlm", "covid19"), fixture.graphs);
        Mockito.verifyNoInteractions(fixture.query);
        Mockito.verify(fixture.loader).startCovid19(Mockito.any(), Mockito.eq(Constant.BUILT_IN),
                                                    Mockito.eq("covid19"), Mockito.eq(fixture.client));
    }

    @Test
    public void testMarkerWriteFailureBeforeSeedLeavesExistingSampleUnverified() throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(Constant.BUILT_IN);
        VariablesManager variables = BuiltInFixture.variables();
        IllegalStateException failure = new IllegalStateException("sample marker unavailable");
        Mockito.doThrow(failure).when(variables).set(Mockito.anyString(), Mockito.any());
        fixture.graphVariables.put("hlm", variables);
        BuiltInEntity request = new BuiltInEntity();
        request.initCovid19 = false;

        Assert.assertSame(failure, Assert.assertThrows(IllegalStateException.class,
                () -> fixture.controller.initBuiltIn(request)));
        Assert.assertEquals(List.of("hlm"), fixture.graphs);
        Mockito.verifyNoInteractions(fixture.query, fixture.loader);
        fixture.recreateGraphService();

        Assert.assertEquals(Map.of("preserved_samples", List.of(),
                                   "missing_templates", List.of("hlm", "covid19"),
                                   "unverified_samples", List.of("hlm")),
                            fixture.controller.initBuiltIn(request));
        Mockito.verify(fixture.graphManager).createGraph(Mockito.eq("hlm"), Mockito.anyString());
        Mockito.verifyNoInteractions(fixture.query, fixture.loader);
    }

    @Test
    public void testUnsupportedSampleMarkerValueIsUnverified() throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(Constant.BUILT_IN);
        fixture.graphs.add("hlm");
        VariablesManager variables = Mockito.mock(VariablesManager.class);
        Mockito.when(variables.get(Mockito.anyString()))
               .thenAnswer(call -> Map.of(call.getArgument(0), "future-version"));
        fixture.graphVariables.put("hlm", variables);
        BuiltInEntity request = new BuiltInEntity();
        request.initCovid19 = false;

        Assert.assertEquals(Map.of("preserved_samples", List.of(),
                                   "missing_templates", List.of("hlm", "covid19"),
                                   "unverified_samples", List.of("hlm")),
                            fixture.controller.initBuiltIn(request));
        Mockito.verifyNoInteractions(fixture.query, fixture.loader);
        Mockito.verify(fixture.graphManager).listGraph();
        Mockito.verifyNoMoreInteractions(fixture.graphManager);
    }

    @Test
    public void testUnrecognizedSampleMarkerFailureIsNotReportedAsPreserved() throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(Constant.BUILT_IN);
        fixture.graphs.add("hlm");
        ServerException failure = new ServerException("Variables route unavailable");
        failure.status(404);
        VariablesManager variables = Mockito.mock(VariablesManager.class);
        Mockito.when(variables.get(Mockito.anyString())).thenThrow(failure);
        fixture.graphVariables.put("hlm", variables);

        Assert.assertSame(failure, Assert.assertThrows(ServerException.class,
                () -> fixture.controller.initBuiltIn(new BuiltInEntity())));
        Mockito.verifyNoInteractions(fixture.query, fixture.loader);
        Mockito.verify(fixture.graphManager).listGraph();
        Mockito.verifyNoMoreInteractions(fixture.graphManager);
    }

    @Test
    public void testBuiltInInitializationSkipsUnselectedResources()
            throws Exception {
        BuiltInFixture fixture = new BuiltInFixture();
        fixture.spaces.add(Constant.BUILT_IN);
        BuiltInEntity request = new BuiltInEntity();
        request.initSpace = false;
        request.initHlm = false;

        fixture.controller.initBuiltIn(request);

        Assert.assertEquals(List.of("covid19"), fixture.graphs);
        Mockito.verifyNoInteractions(fixture.spaceManager, fixture.templateManager, fixture.query);
    }

    private static void assertInitializationFailure(BuiltInFixture fixture,
                                                    IllegalStateException expected) {
        try {
            fixture.controller.initBuiltIn(new BuiltInEntity());
            Assert.fail("Expected initialization to stop after failure");
        } catch (IllegalStateException e) {
            Assert.assertSame(expected, e);
        }
    }

    private static class BuiltInFixture {

        private final HugeClient client = Mockito.mock(HugeClient.class);
        private final GraphSpaceManager spaceManager = Mockito.mock(GraphSpaceManager.class);
        private final SchemaTemplateManager templateManager = Mockito.mock(SchemaTemplateManager.class);
        private final GraphsManager graphManager = Mockito.mock(GraphsManager.class);
        private final Map<String, VariablesManager> graphVariables = new HashMap<>();
        private String assignedGraph;
        private final QueryService query = Mockito.mock(QueryService.class);
        private final LoadTaskService loader = Mockito.mock(LoadTaskService.class);
        private final List<String> spaces = new ArrayList<>();
        private final List<String> templates = new ArrayList<>();
        private final List<String> graphs = new ArrayList<>();
        private final Map<String, String> nicknames = new HashMap<>();
        private final TestGraphSpaceController controller;

        BuiltInFixture() throws Exception {
            Mockito.when(this.loader.covid19InputsAvailable()).thenReturn(true);
            UserService users = Mockito.mock(UserService.class);
            Mockito.when(users.isSuperAdmin(this.client)).thenReturn(true);
            Mockito.when(this.client.graphSpace()).thenReturn(this.spaceManager);
            Mockito.when(this.client.schemaTemplateManager()).thenReturn(this.templateManager);
            Mockito.when(this.client.graphs()).thenReturn(this.graphManager);
            Mockito.doAnswer(call -> {
                this.assignedGraph = call.getArgument(1);
                return null;
            }).when(this.client).assignGraph(Mockito.anyString(), Mockito.nullable(String.class));
            Mockito.when(this.client.variables()).thenAnswer(call -> {
                Assert.assertNotNull(this.assignedGraph);
                return this.graphVariables.computeIfAbsent(this.assignedGraph, name -> variables());
            });
            Mockito.when(this.spaceManager.listGraphSpace()).thenAnswer(call -> List.copyOf(this.spaces));
            Mockito.when(this.spaceManager.createGraphSpace(Mockito.any())).thenAnswer(call -> {
                GraphSpace space = call.getArgument(0);
                Assert.assertFalse(this.spaces.contains(space.getName()));
                this.spaces.add(space.getName());
                return space;
            });
            Mockito.when(this.templateManager.listSchemTemplate()).thenAnswer(
                    call -> List.copyOf(this.templates));
            Mockito.when(this.graphManager.listGraph()).thenAnswer(call -> List.copyOf(this.graphs));
            Mockito.when(this.graphManager.listProfile("")).thenAnswer(call -> this.graphs.stream()
                    .map(name -> Map.<String, Object>of("name", name,
                                                        "nickname", this.nicknames.getOrDefault(name, name)))
                    .toList());
            Mockito.when(this.graphManager.createGraph(Mockito.anyString(), Mockito.anyString()))
                   .thenAnswer(this::createGraph);

            this.controller = controller(this.client, users, new GraphSpaceService());
            this.recreateGraphService();
        }

        private void recreateGraphService() {
            GraphsService graphService = new GraphsService();
            ReflectionTestUtils.setField(graphService, "config", this.controller.config);
            ReflectionTestUtils.setField(graphService, "authModeService", Mockito.mock(AuthModeService.class));
            ReflectionTestUtils.setField(graphService, "queryService", this.query);
            ReflectionTestUtils.setField(graphService, "loadTaskService", this.loader);
            ReflectionTestUtils.setField(this.controller, "graphsService", graphService);
        }

        private static VariablesManager variables() {
            VariablesManager variables = Mockito.mock(VariablesManager.class);
            Map<String, Object> data = new HashMap<>();
            Mockito.when(variables.get(Mockito.anyString())).thenAnswer(call -> {
                String key = call.getArgument(0);
                if (!data.containsKey(key)) {
                    ServerException missing = new ServerException("Variable '%s' does not exist", key);
                    missing.status(404);
                    throw missing;
                }
                return Map.of(key, data.get(key));
            });
            Mockito.when(variables.set(Mockito.anyString(), Mockito.any())).thenAnswer(call -> {
                String key = call.getArgument(0);
                Object value = call.getArgument(1);
                data.put(key, value);
                return Map.of(key, value);
            });
            return variables;
        }

        private Map<String, String> createGraph(InvocationOnMock call) {
            String name = call.getArgument(0);
            Map<?, ?> config = JsonUtil.fromJson(call.<String>getArgument(1), Map.class);
            Assert.assertFalse(config.containsKey("schema.init_template"));
            Assert.assertFalse(this.graphs.contains(name));
            String nickname = (String) config.get("nickname");
            Assert.assertFalse(this.nicknames.containsValue(nickname));
            this.graphs.add(name);
            this.nicknames.put(name, nickname);
            return Map.of("name", name);
        }
    }

    private static TestGraphSpaceController controller(
            HugeClient client, UserService userService,
            GraphSpaceService graphSpaceService) throws Exception {
        TestGraphSpaceController controller =
                new TestGraphSpaceController(client);
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        controller.config = config;
        ReflectionTestUtils.setField(controller, "graphSpaceService",
                                     graphSpaceService);
        ReflectionTestUtils.setField(controller, "userService", userService);
        Field baseUserService = BaseController.class.getDeclaredField(
                                "userService");
        baseUserService.setAccessible(true);
        baseUserService.set(controller, userService);
        return controller;
    }

    private static ForbiddenException assertForbidden(Action action) {
        try {
            action.run();
            Assert.fail("Expected ForbiddenException");
            return null;
        } catch (ForbiddenException e) {
            return e;
        }
    }

    private static class TestGraphSpaceController
            extends GraphSpaceController {

        private final HugeClient client;

        TestGraphSpaceController(HugeClient client) {
            this.client = client;
        }

        @Override
        protected HugeClient authClient(String graphSpace, String graph) {
            return this.client;
        }

        @Override
        public String getUrl() {
            return "http://127.0.0.1:8080";
        }

        @Override
        protected String getToken() {
            return "fixture-token";
        }

        private HugeClient requireGlobalManager() {
            return this.requireGraphSpaceAdministrator();
        }
    }

    @FunctionalInterface
    private interface Action {

        void run();
    }
}
