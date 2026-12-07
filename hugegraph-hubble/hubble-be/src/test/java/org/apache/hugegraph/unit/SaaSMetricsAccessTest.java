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

import java.util.Map;

import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.saas.SaaSMetricsController;
import org.apache.hugegraph.driver.AuthManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.handler.CustomInterceptor;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.LoginInterceptor;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.HugeClientPoolService;
import org.apache.hugegraph.service.auth.AuthModeService;
import org.apache.hugegraph.service.auth.UserService;
import org.apache.hugegraph.service.saas.PrometheusService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.junit.Before;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.mock.web.MockHttpSession;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.ResultActions;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

public class SaaSMetricsAccessTest {

    private static final String METRICS = Constant.API_VERSION + "saas/metrics";

    private MockMvc mvc;
    private AuthManager adminAuthorization;
    private AuthModeService authMode;
    private HugeClient adminClient;
    private HugeClient ordinaryClient;
    private HugeClient anonymousClient;
    private GraphSpaceService graphSpaces;
    private PrometheusService prometheus;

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

        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(true);
        HugeClientPoolService clients = Mockito.mock(HugeClientPoolService.class);
        Mockito.when(clients.createAuthClient(null, null, "admin-token")).thenReturn(this.adminClient);
        Mockito.when(clients.createAuthClient(null, null, "user-token")).thenReturn(this.ordinaryClient);
        Mockito.when(clients.createUnauthClient(null, null)).thenReturn(this.anonymousClient);
        this.authMode = Mockito.mock(AuthModeService.class);
        UserService users = new UserService();
        ReflectionTestUtils.setField(users, "config", config);
        this.graphSpaces = Mockito.mock(GraphSpaceService.class);
        this.prometheus = Mockito.mock(PrometheusService.class);
        Mockito.when(this.graphSpaces.metrics(this.adminClient)).thenReturn(metrics(7L));
        Mockito.when(this.graphSpaces.metrics(this.ordinaryClient)).thenReturn(metrics(2L));
        Mockito.when(this.graphSpaces.metrics(this.anonymousClient)).thenReturn(metrics(1L));
        Mockito.when(this.prometheus.queryCountOffSet1Day(Mockito.anyString())).thenReturn(42L);

        SaaSMetricsController endpoint = new SaaSMetricsController();
        ReflectionTestUtils.setField(endpoint, "userService", users);
        ReflectionTestUtils.setField(endpoint, "graphSpaceService", this.graphSpaces);
        ReflectionTestUtils.setField(endpoint, "prometheusService", this.prometheus);
        ReflectionTestUtils.setField(endpoint, "authMode", this.authMode);

        CustomInterceptor custom = new CustomInterceptor();
        ReflectionTestUtils.setField(custom, "authMode", this.authMode);
        ReflectionTestUtils.setField(custom, "hugeClientPoolService", clients);
        LoginInterceptor login = new LoginInterceptor();
        ReflectionTestUtils.setField(login, "authMode", this.authMode);

        this.mvc = MockMvcBuilders.standaloneSetup(endpoint)
                .addInterceptors(custom, login)
                .setControllerAdvice(new ExceptionAdvisor(), new ResponseAdvisor())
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
