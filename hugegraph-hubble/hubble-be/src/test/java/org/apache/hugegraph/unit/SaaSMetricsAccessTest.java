/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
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

import java.net.URI;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.api.graph.GraphMetricsAPI;
import org.apache.hugegraph.common.AppType;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.query.ApplicationInfoController;
import org.apache.hugegraph.controller.saas.GraphMetricsController;
import org.apache.hugegraph.controller.saas.SaaSMetricsController;
import org.apache.hugegraph.driver.AuthManager;
import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.query.ApplicationInfo;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.handler.CustomInterceptor;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.LoginInterceptor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.HugeClientPoolService;
import org.apache.hugegraph.service.auth.AuthModeService;
import org.apache.hugegraph.service.auth.UserService;
import org.apache.hugegraph.service.query.ApplicationInfoService;
import org.apache.hugegraph.service.saas.PrometheusService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.junit.Before;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.mock.web.MockHttpSession;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.ResultActions;
import org.springframework.test.web.servlet.request.MockHttpServletRequestBuilder;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.delete;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

public class SaaSMetricsAccessTest {

    private static final String METRICS = Constant.API_VERSION + "saas/metrics";
    private static final String GRAPH_ROUTE = "graphspaces/team/graphs/sample";
    private static final String SAAS_GRAPH = Constant.API_VERSION + "saas/" + GRAPH_ROUTE;
    private static final String APPLICATIONS = Constant.API_VERSION + GRAPH_ROUTE + "/applications";
    private static final String CONFIGURED_APP = APPLICATIONS + "/configured-app/CUSTOMIZED";
    private static final String EXAMPLE_QUERY = "example_graph_requests";

    private MockMvc mvc;
    private AuthManager adminAuthorization;
    private AuthModeService authMode;
    private HugeConfig config;
    private HugeClient adminClient;
    private HugeClient ordinaryClient;
    private HugeClient anonymousClient;
    private GraphSpaceService graphSpaces;
    private PrometheusService prometheus;
    private ApplicationInfoService applications;
    private GraphManager graph;

    @Before
    public void setup() {
        this.adminClient = Mockito.mock(HugeClient.class);
        this.ordinaryClient = Mockito.mock(HugeClient.class);
        this.anonymousClient = Mockito.mock(HugeClient.class);
        this.adminAuthorization = Mockito.mock(AuthManager.class);
        AuthManager ordinaryAuthorization = Mockito.mock(AuthManager.class);
        Mockito.when(this.adminClient.auth()).thenReturn(this.adminAuthorization);
        Mockito.when(this.ordinaryClient.auth()).thenReturn(ordinaryAuthorization);
        Mockito.when(this.adminAuthorization.isSuperAdmin()).thenReturn(true);

        this.config = Mockito.mock(HugeConfig.class);
        Mockito.when(this.config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        Mockito.when(this.config.get(HubbleOptions.IDC)).thenReturn("test");
        HugeClientPoolService clients = Mockito.mock(HugeClientPoolService.class);
        Mockito.when(clients.createAuthClient(null, null, "admin-token")).thenReturn(this.adminClient);
        Mockito.when(clients.createAuthClient(null, null, "user-token")).thenReturn(this.ordinaryClient);
        Mockito.when(clients.createUnauthClient(null, null)).thenReturn(this.anonymousClient);
        Mockito.when(clients.createAuthClient("team", "sample", "admin-token")).thenReturn(this.adminClient);
        Mockito.when(clients.createAuthClient("team", "sample", "user-token")).thenReturn(this.ordinaryClient);
        Mockito.when(clients.createUnauthClient("team", "sample")).thenReturn(this.anonymousClient);
        this.authMode = Mockito.mock(AuthModeService.class);
        UserService users = new UserService();
        ReflectionTestUtils.setField(users, "config", this.config);
        this.graphSpaces = Mockito.mock(GraphSpaceService.class);
        this.prometheus = Mockito.mock(PrometheusService.class);
        Mockito.when(this.graphSpaces.metrics(this.adminClient)).thenReturn(metrics(7L));
        Mockito.when(this.graphSpaces.metrics(this.ordinaryClient)).thenReturn(metrics(2L));
        Mockito.when(this.graphSpaces.metrics(this.anonymousClient)).thenReturn(metrics(1L));
        Mockito.when(this.prometheus.queryCountOffSet1Day(Mockito.anyString())).thenReturn(42L);
        this.applications = Mockito.mock(ApplicationInfoService.class);
        Mockito.when(this.applications.insertOrUpdateAppInfo(Mockito.any(ApplicationInfo.class),
                                                             Mockito.anyBoolean()))
               .thenAnswer(invocation -> invocation.getArgument(0));
        Mockito.when(this.applications.query("test-team-sample")).thenAnswer(invocation -> new ArrayList<>(List.of(
                ApplicationInfo.builder().appType(AppType.CUSTOMIZED).appName("configured-app")
                               .countQuery(EXAMPLE_QUERY).distributionQuery(EXAMPLE_QUERY).build())));
        this.graph = Mockito.mock(GraphManager.class);
        Mockito.when(this.ordinaryClient.graph()).thenReturn(this.graph);
        GraphMetricsAPI.TypeCounts counts = new GraphMetricsAPI.TypeCounts();
        counts.setTypeCounts(Map.of());
        Mockito.when(this.graph.getTypeCountsOrThrow("20260101", "20260102")).thenReturn(counts);

        SaaSMetricsController endpoint = new SaaSMetricsController();
        ReflectionTestUtils.setField(endpoint, "userService", users);
        ReflectionTestUtils.setField(endpoint, "graphSpaceService", this.graphSpaces);
        ReflectionTestUtils.setField(endpoint, "prometheusService", this.prometheus);
        ReflectionTestUtils.setField(endpoint, "authMode", this.authMode);
        ReflectionTestUtils.setField(endpoint, "appInfoService", this.applications);
        ReflectionTestUtils.setField(endpoint, "config", this.config);

        ApplicationInfoController registration = new ApplicationInfoController();
        ReflectionTestUtils.setField(registration, "userService", users);
        ReflectionTestUtils.setField(registration, "authMode", this.authMode);
        ReflectionTestUtils.setField(registration, "appInfoService", this.applications);
        ReflectionTestUtils.setField(registration, "config", this.config);

        GraphMetricsController typedMetrics = new GraphMetricsController();
        ReflectionTestUtils.setField(typedMetrics, "authMode", this.authMode);
        ReflectionTestUtils.setField(typedMetrics, "config", this.config);

        CustomInterceptor custom = new CustomInterceptor();
        ReflectionTestUtils.setField(custom, "authMode", this.authMode);
        ReflectionTestUtils.setField(custom, "hugeClientPoolService", clients);
        ReflectionTestUtils.setField(custom, "config", this.config);
        ReflectionTestUtils.setField(custom, "graphSpaceService", this.graphSpaces);
        LoginInterceptor login = new LoginInterceptor();
        ReflectionTestUtils.setField(login, "authMode", this.authMode);
        MessageSourceHandler messages = Mockito.mock(MessageSourceHandler.class);
        Mockito.when(messages.getMessage(Mockito.anyString(), Mockito.nullable(Object[].class)))
               .thenAnswer(invocation -> invocation.getArgument(0));
        ExceptionAdvisor exceptions = new ExceptionAdvisor();
        ReflectionTestUtils.setField(exceptions, "messageSourceHandler", messages);

        this.mvc = MockMvcBuilders.standaloneSetup(endpoint, registration, typedMetrics)
                .addInterceptors(custom, login)
                .setControllerAdvice(exceptions, new ResponseAdvisor())
                .build();
    }

    @Test
    public void onlySuperAdminCanWarmAndReadCacheRegardlessOfRequestOrder() throws Exception {
        this.assertForbidden(this.request("user"));
        Mockito.verifyNoInteractions(this.graphSpaces, this.prometheus);

        this.assertAdminMetrics(this.request("admin"));
        this.assertForbidden(this.request("user"));
        this.assertAdminMetrics(this.request("admin"));

        Mockito.verify(this.graphSpaces).metrics(this.adminClient);
        Mockito.verifyNoMoreInteractions(this.graphSpaces);
        Mockito.verify(this.prometheus).queryCountOffSet1Day(Mockito.anyString());
        Mockito.verify(this.adminAuthorization, Mockito.times(2)).isSuperAdmin();
    }

    @Test
    public void revokedSuperAdminCannotReadCachedMetricsWithExistingSession() throws Exception {
        MockHttpSession admin = session("admin");
        this.assertAdminMetrics(this.mvc.perform(get(METRICS).session(admin)));
        Mockito.when(this.adminAuthorization.isSuperAdmin()).thenReturn(false);

        this.assertForbidden(this.mvc.perform(get(METRICS).session(admin)));
        Mockito.verify(this.adminAuthorization, Mockito.times(2)).isSuperAdmin();
        Mockito.verify(this.graphSpaces).metrics(this.adminClient);
        Mockito.verify(this.prometheus).queryCountOffSet1Day(Mockito.anyString());
    }

    @Test
    public void anonymousModeAndMissingAuthenticationCannotReadMetrics() throws Exception {
        this.mvc.perform(get(METRICS))
                .andExpect(status().isUnauthorized())
                .andExpect(jsonPath("$.status").value(401))
                .andExpect(jsonPath("$.data").doesNotExist());
        Mockito.when(this.authMode.anonymous()).thenReturn(true);

        this.assertForbidden(this.mvc.perform(get(METRICS)));
        this.assertForbidden(this.request("admin"));
        Mockito.verifyNoInteractions(this.graphSpaces, this.prometheus, this.adminAuthorization);
    }

    @Test
    public void graphMemberCannotExecuteAnArbitraryRangeQuery() throws Exception {
        this.assertForbidden(this.mvc.perform(distribution().session(session("user"))));

        Mockito.verify(this.graphSpaces).requireAccessibleSpace(this.ordinaryClient, "team");
        Mockito.verifyNoInteractions(this.prometheus);
    }

    @Test
    public void graphMemberCannotExecuteStoredApplicationQueries() throws Exception {
        this.assertForbidden(this.mvc.perform(get(SAAS_GRAPH + "/request-details").session(session("user"))));

        Mockito.verify(this.graphSpaces).requireAccessibleSpace(this.ordinaryClient, "team");
        Mockito.verifyNoInteractions(this.applications, this.prometheus);
    }

    @Test
    public void graphMemberCannotRegisterApplicationQueries() throws Exception {
        this.assertForbidden(this.mvc.perform(registration().session(session("user"))));

        Mockito.verify(this.graphSpaces).requireAccessibleSpace(this.ordinaryClient, "team");
        Mockito.verifyNoInteractions(this.applications, this.prometheus);
    }

    @Test
    public void graphMemberCannotDeleteApplicationQueries() throws Exception {
        this.assertForbidden(this.mvc.perform(delete(CONFIGURED_APP).session(session("user"))));

        Mockito.verify(this.graphSpaces).requireAccessibleSpace(this.ordinaryClient, "team");
        Mockito.verifyNoInteractions(this.applications, this.prometheus);
    }

    @Test
    public void rawQueryRoutesEnforceLoginAndDenyAnonymousMode() throws Exception {
        for (MockHttpServletRequestBuilder request : rawQueryRoutes()) {
            this.mvc.perform(request).andExpect(status().isUnauthorized());
        }
        Mockito.when(this.authMode.anonymous()).thenReturn(true);
        for (MockHttpServletRequestBuilder request : rawQueryRoutes()) {
            this.assertForbidden(this.mvc.perform(request));
        }
        Mockito.verifyNoInteractions(this.applications, this.prometheus);
    }

    @Test
    public void unavailableAnonymousGraphSpaceReturnsNotFoundBeforeSaasAuthorization() throws Exception {
        Mockito.when(this.authMode.anonymous()).thenReturn(true);
        Mockito.when(this.graphSpaces.requirePublicSpace(this.anonymousClient, "team"))
               .thenThrow(new ExternalException(HttpStatus.NOT_FOUND.value(),
                                                "GraphSpace is unavailable"));

        for (MockHttpServletRequestBuilder request : rawQueryRoutes()) {
            this.mvc.perform(request).andExpect(status().isNotFound())
                    .andExpect(jsonPath("$.status").value(404));
        }
        Mockito.verifyNoInteractions(this.applications, this.prometheus, this.adminAuthorization);
    }

    @Test
    public void standaloneDeploymentsDoNotExposeSharedPrometheusQueries() throws Exception {
        Mockito.when(this.config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        for (MockHttpServletRequestBuilder request : rawQueryRoutes()) {
            this.assertForbidden(this.mvc.perform(request.session(session("admin"))));
        }
        Mockito.verifyNoInteractions(this.applications, this.prometheus, this.adminAuthorization);
    }

    @Test
    public void serverSuperAdminCanConfigureAndExecuteCustomQueries() throws Exception {
        MockHttpSession admin = session("admin");
        this.mvc.perform(registration().session(admin)).andExpect(status().isOk())
                .andExpect(jsonPath("$.data.graph_name").value("test-team-sample"));
        Mockito.verify(this.applications).insertOrUpdateAppInfo(
                Mockito.argThat(app -> EXAMPLE_QUERY.equals(app.getCountQuery()) &&
                                       EXAMPLE_QUERY.equals(app.getDistributionQuery())),
                Mockito.eq(false));
        this.mvc.perform(distribution().session(admin)).andExpect(status().isOk());
        Mockito.verify(this.prometheus).queryByRange(EXAMPLE_QUERY, 10L, 20L, 5L);
        this.mvc.perform(get(SAAS_GRAPH + "/request-details").session(admin)).andExpect(status().isOk());
        Mockito.verify(this.prometheus).queryRequestDetailsCount(
                Mockito.eq(EXAMPLE_QUERY), Mockito.anyLong(), Mockito.anyLong());
        Mockito.verify(this.prometheus).queryByRange(Mockito.eq(EXAMPLE_QUERY), Mockito.anyLong(),
                                                     Mockito.anyLong(), Mockito.eq(900L));
        this.mvc.perform(delete(CONFIGURED_APP).session(admin)).andExpect(status().isOk());
        Mockito.verify(this.applications).delete("test-team-sample", "configured-app", "CUSTOMIZED");
    }

    @Test
    public void graphMembersCanReadAppMetadataAndTypedGraphMetrics() throws Exception {
        MockHttpSession ordinary = session("user");
        this.mvc.perform(get(APPLICATIONS).session(ordinary)).andExpect(status().isOk())
                .andExpect(jsonPath("$.data[0].app_name").value("configured-app"));
        this.mvc.perform(get(URI.create(Constant.API_VERSION + "/" + GRAPH_ROUTE + "/metrics/element"))
                        .param("from", "20260101").param("to", "20260102").session(ordinary))
                .andExpect(status().isOk()).andExpect(jsonPath("$.data").isArray());
        Mockito.verify(this.graph).getTypeCountsOrThrow("20260101", "20260102");
        Mockito.verifyNoInteractions(this.prometheus);
    }

    private static List<MockHttpServletRequestBuilder> rawQueryRoutes() {
        return List.of(distribution(), get(SAAS_GRAPH + "/request-details"), registration(), delete(CONFIGURED_APP));
    }

    private static MockHttpServletRequestBuilder distribution() {
        return get(SAAS_GRAPH + "/request-distribution")
                .param("query", EXAMPLE_QUERY).param("start", "10").param("end", "20").param("step", "5");
    }

    private static MockHttpServletRequestBuilder registration() {
        return post(APPLICATIONS).contentType(MediaType.APPLICATION_JSON).content("""
                {"app_name":"configured-app","app_type":"CUSTOMIZED",
                 "count_query":"example_graph_requests","distribution_query":"example_graph_requests"}
                """);
    }

    private ResultActions request(String user) throws Exception {
        return this.mvc.perform(get(METRICS).session(session(user)));
    }

    private static MockHttpSession session(String user) {
        MockHttpSession session = new MockHttpSession();
        session.setAttribute(Constant.USERNAME_KEY, user);
        session.setAttribute(Constant.TOKEN_KEY, user + "-token");
        return session;
    }

    private void assertAdminMetrics(ResultActions response) throws Exception {
        response.andExpect(status().isOk())
                .andExpect(jsonPath("$.data.graph-count").value(7))
                .andExpect(jsonPath("$.data.pre-day-query-count").value(42));
    }

    private void assertForbidden(ResultActions response) throws Exception {
        response.andExpect(status().isForbidden())
                .andExpect(jsonPath("$.status").value(403))
                .andExpect(jsonPath("$.data").doesNotExist());
    }

    private static Map<String, Long> metrics(long graphCount) {
        return Map.of("gCount", graphCount, "gsCount", 1L, "eCount", 0L,
                      "elCount", 0L, "vCount", 0L, "vlCount", 0L, "preDayTaskCount", 0L);
    }
}
