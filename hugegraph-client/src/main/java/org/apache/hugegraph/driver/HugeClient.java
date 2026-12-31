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

package org.apache.hugegraph.driver;

import java.io.Closeable;
import java.util.Arrays;
import java.util.Collections;
import java.util.IdentityHashMap;
import java.util.Set;

import lombok.Getter;

import org.apache.hugegraph.api.graphs.GraphsAPI;
import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.rest.ClientException;
import org.apache.hugegraph.rest.RestClientConfig;
import org.apache.hugegraph.structure.auth.TokenPayload;
import org.apache.hugegraph.structure.auth.User;
import org.apache.hugegraph.structure.version.Versions;
import org.apache.hugegraph.util.E;
import org.apache.hugegraph.util.VersionUtil;
import org.apache.hugegraph.version.ClientVersion;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

import com.google.common.base.Strings;

/**
 * Main entry point for HugeGraph server operations.
 * Use {@link #builder(String, String, String)} to create an instance.
 */
public class HugeClient implements Closeable {

    private static final int DEFAULT_MAX_IDLE_CONNECTIONS = 5; // OkHttp default
    private static final Logger LOG = LoggerFactory.getLogger(RestClient.class);
    private static final int MAX_DIAGNOSTIC_CAUSES = 8;
    private static final int MAX_DIAGNOSTIC_FRAMES = 64;
    private static final String MIN_SERVER_API_VERSION = "0.38";
    private static final String MAX_SERVER_API_VERSION = "0.81";

    static {
        ClientVersion.check();
    }

    @Getter
    protected String graphSpaceName;
    @Getter
    protected String graphName;

    private final boolean borrowedClient;
    private final RestClient client;
    private final String url;
    private final RestClientConfig unauthProbeConfig;
    private final boolean hasConfiguredAuth;
    /*
     * Whether the server api-version handshake has been performed for
     * this client instance, so that it runs only once instead of on
     * every assignGraph() call
     */
    private volatile boolean apiVersionChecked;
    private final Object apiVersionLock = new Object();
    private ServerCompatibility.Profile compatibility =
            ServerCompatibility.Profile.LEGACY;
    private VersionManager version;
    private GraphsManager graphs;
    private SchemaManager schema;
    private GraphManager graph;
    private GremlinManager gremlin;
    private CypherManager cypher;
    private TraverserManager traverser;
    private VariablesManager variable;
    private JobManager job;
    private TaskManager task;
    private ComputerManager computer;
    private AuthManager auth;
    private MetricsManager metrics;
    private GraphSpaceManager graphSpace;
    private ServiceManager serviceManager;
    private SchemaTemplateManager schemaTemplageManager;
    private PDManager pdManager;
    private HStoreManager hStoreManager;
    private WhiteIpListManager whiteIpListManager;
    private VermeerManager vermeerManager;

    public HugeClient(HugeClientBuilder builder) {
        this.borrowedClient = false;
        this.graphSpaceName = builder.graphSpace();
        this.graphName = builder.graph();
        this.url = builder.url();
        this.unauthProbeConfig = unauthProbeConfig(builder);
        this.hasConfiguredAuth = hasConfiguredAuth(builder);
        try {
            this.client = new RestClient(builder.url(), restClientConfig(builder));
        } catch (Exception e) {
            Set<Throwable> seen = Collections.newSetFromMap(new IdentityHashMap<>());
            LOG.warn("Failed to create RestClient instance", safeDiagnostic(e, seen));
            throw new ClientException("Failed to initialize HTTP client");
        }

        try {
            this.initManagers(this.client, builder.graphSpace(), builder.graph());
        } catch (Throwable e) {
            // TODO: catch some exception(like IO/Network related) rather than throw Throwable
            this.client.close();
            throw e;
        }
    }

    private static RuntimeException safeDiagnostic(Throwable failure, Set<Throwable> seen) {
        // Copy exception types and locations only. Messages and suppressed failures may contain credentials.
        RuntimeException diagnostic = new RuntimeException(failure.getClass().getName());
        StackTraceElement[] frames = failure.getStackTrace();
        diagnostic.setStackTrace(frames.length <= MAX_DIAGNOSTIC_FRAMES ?
                                 frames : Arrays.copyOf(frames, MAX_DIAGNOSTIC_FRAMES));
        seen.add(failure);
        Throwable cause = failure.getCause();
        if (cause != null && seen.size() < MAX_DIAGNOSTIC_CAUSES && !seen.contains(cause)) {
            diagnostic.initCause(safeDiagnostic(cause, seen));
        }
        return diagnostic;
    }

    public HugeClient(HugeClient client, String graphSpace, String graph) {
        this.borrowedClient = true;
        this.client = client.client;
        this.url = client.url;
        this.unauthProbeConfig = client.unauthProbeConfig;
        this.hasConfiguredAuth = client.hasConfiguredAuth;
        this.graphSpaceName = (graphSpace == null || graphSpace.isEmpty()) ? 
                              HugeClientBuilder.DEFAULT_GRAPHSPACE : graphSpace;
        this.graphName = graph;
        this.initManagers(this.client, this.graphSpaceName, this.graphName);
    }

    public static HugeClientBuilder builder(String url, String graphSpace, String graph) {
        return new HugeClientBuilder(url, graphSpace, graph);
    }

    public static HugeClientBuilder builder(String url, String graph) {
        return new HugeClientBuilder(url, HugeClientBuilder.DEFAULT_GRAPHSPACE, graph);
    }

    public static HugeClientBuilder builder(String url, String graphSpace, String graph,
                                            boolean skipRequiredChecks) {
        return new HugeClientBuilder(url, graphSpace, graph).graphRequired(!skipRequiredChecks);
    }

    public HugeClient assignGraph(String graphSpace, String graph) {
        this.graphSpaceName = (graphSpace == null || graphSpace.isEmpty()) ? 
                              HugeClientBuilder.DEFAULT_GRAPHSPACE : graphSpace;
        this.graphName = graph;
        this.initManagers(this.client, this.graphSpaceName, this.graphName);
        return this;
    }

    @Override
    public void close() {
        if (!this.borrowedClient) {
            this.client.close();
        }
    }

    public void initManagers(RestClient client, String graphSpace,
                             String graph) {
        assert client != null;
        // Check hugegraph-server api version (once per client instance)
        this.version = new VersionManager(client);
        if (!this.apiVersionChecked) {
            synchronized (this.apiVersionLock) {
                if (!this.apiVersionChecked) {
                    this.checkServerApiVersion();
                    // Failed handshakes leave the flag false so a later
                    // assignment can retry.
                    this.apiVersionChecked = true;
                }
            }
        }

        this.graphs = new GraphsManager(client, graphSpace);
        this.auth = new AuthManager(client, graphSpace, graph);
        this.metrics = new MetricsManager(client);
        this.graphSpace = new GraphSpaceManager(client);
        this.schemaTemplageManager = new SchemaTemplateManager(client, graphSpace);
        this.serviceManager = new ServiceManager(client, graphSpace);
        this.pdManager = new PDManager(client);
        this.hStoreManager = new HStoreManager(client);
        this.whiteIpListManager = new WhiteIpListManager(client);
        this.vermeerManager = new VermeerManager(client);

        if (!Strings.isNullOrEmpty(graph)) {
            this.schema = new SchemaManager(client, graphSpace, graph);
            this.graph = new GraphManager(client, graphSpace, graph);
            this.gremlin = new GremlinManager(client, graphSpace,
                                              graph, this.graph);
            this.cypher = new CypherManager(client, graphSpace,
                                            graph, this.graph);
            this.traverser = new TraverserManager(client, this.graph);
            this.variable = new VariablesManager(client, graphSpace, graph);
            this.job = new JobManager(client, graphSpace, graph);
            this.computer = new ComputerManager(client, graphSpace, graph);
            this.task = new TaskManager(client, graphSpace, graph);
        } else {
            /*
             * No graph is assigned: reset all graph-scoped managers so
             * that stale managers from a previous graph cannot be used
             */
            this.schema = null;
            this.graph = null;
            this.gremlin = null;
            this.cypher = null;
            this.traverser = null;
            this.variable = null;
            this.job = null;
            this.computer = null;
            this.task = null;
        }
    }

    private void checkServerApiVersion() {
        Versions serverVersions = this.version.getVersions();
        VersionUtil.Version apiVersion = VersionUtil.Version.of(serverVersions.get("api"));
        // TODO: find a way to keep the range of api version correct automatically
        //       0.81 equals to the {latest_api_version} +10
        if (!VersionUtil.match(apiVersion, MIN_SERVER_API_VERSION, MAX_SERVER_API_VERSION)) {
            throw new UnsupportedServerApiVersionException(apiVersion);
        }
        this.client.apiVersion(apiVersion);
        this.compatibility = ServerCompatibility.profile(
                             serverVersions.get("core"), apiVersion.get());
        this.client.setSupportGs(this.compatibility.supportsGraphSpace());
    }

    public static final class UnsupportedServerApiVersionException extends IllegalStateException {

        private UnsupportedServerApiVersionException(VersionUtil.Version version) {
            super("The version " + version + " of 'hugegraph-api in server' is not in " + supportedRange());
        }

        public static String supportedRange() {
            return "[" + MIN_SERVER_API_VERSION + ", " + MAX_SERVER_API_VERSION + ")";
        }
    }

    public GraphsManager graphs() {
        return this.graphs;
    }

    public SchemaManager schema() {
        return this.schema;
    }

    public GraphManager graph() {
        return this.graph;
    }

    public GremlinManager gremlin() {
        return this.gremlin;
    }

    public CypherManager cypher() {
        return this.cypher;
    }

    public TraverserManager traverser() {
        return this.traverser;
    }

    public VariablesManager variables() {
        return this.variable;
    }

    public JobManager job() {
        return this.job;
    }

    public ComputerManager computer() {
        return this.computer;
    }

    public TaskManager task() {
        return this.task;
    }

    public AuthManager auth() {
        return this.auth;
    }

    public boolean supportsDefaultRole() {
        return this.compatibility.supportsDefaultRole();
    }

    public boolean supportsGraphSpace() {
        return this.compatibility.supportsGraphSpace();
    }

    public boolean supportsGraphCreate() {
        return ServerCompatibility.supportsGraphCreate(
               this.version.getApiVersion());
    }

    public boolean supportsSchemaClone() {
        return ServerCompatibility.supportsSchemaClone(
               this.version.getApiVersion());
    }

    public boolean supportsCypher() {
        return this.compatibility.supportsCypher();
    }

    public boolean supportsPersonalProfileUpdate() {
        return this.compatibility.supportsPersonalProfileUpdate();
    }

    public boolean requiresBasicGremlinAuth() {
        return this.compatibility.requiresBasicGremlinAuth();
    }

    public boolean isServerAuthEnabled() {
        boolean sendUnauthProbe = this.hasConfiguredAuth ||
                                  !Strings.isNullOrEmpty(this.client.getAuthContext());
        if (!sendUnauthProbe) {
            try {
                this.graphs.listGraph();
                return false;
            } catch (ServerException e) {
                if (e.status() == 401) {
                    return true;
                }
                throw e;
            }
        }
        RestClient probe = new RestClient(this.url, this.unauthProbeConfig);
        try {
            probe.apiVersion(this.client.apiVersion());
            probe.setSupportGs(this.client.isSupportGs());
            new GraphsAPI(probe, this.graphSpaceName).list();
            return false;
        } catch (ServerException e) {
            if (e.status() == 401) {
                return true;
            }
            throw e;
        } finally {
            probe.close();
        }
    }

    public User findUserByName(String name) {
        if (this.supportsDefaultRole()) {
            return this.auth.getUserByName(name);
        }
        return this.auth.listUsers().stream()
                        .filter(user -> name.equals(user.name()))
                        .findFirst()
                        .orElse(null);
    }

    public User findCurrentUser(String expectedUsername) {
        TokenPayload payload = this.auth.verifyToken();
        E.checkState(payload != null &&
                     !Strings.isNullOrEmpty(payload.userId()) &&
                     !Strings.isNullOrEmpty(payload.username()),
                     "Invalid current-user identity");
        E.checkState(payload.username().equals(expectedUsername),
                     "Authenticated user does not match the expected user");

        User user;
        try {
            user = this.auth.getUser(payload.userId());
        } catch (ServerException e) {
            if (e.status() != 403 ||
                this.supportsPersonalProfileUpdate()) {
                throw e;
            }
            user = new User();
            user.setId(payload.userId());
            user.name(payload.username());
        }
        E.checkState(user != null && expectedUsername.equals(user.name()),
                     "Current-user record does not match the token identity");
        return user;
    }

    public MetricsManager metrics() {
        return this.metrics;
    }

    public GraphSpaceManager graphSpace() {
        return this.graphSpace;
    }

    public WhiteIpListManager whiteIpListManager() {
        return this.whiteIpListManager;
    }

    public VermeerManager vermeer() {
        return this.vermeerManager;
    }

    public SchemaTemplateManager schemaTemplateManager() {
        return this.schemaTemplageManager;
    }

    public ServiceManager serviceManager() {
        return this.serviceManager;
    }

    public PDManager pdManager() {
        return pdManager;
    }

    @SuppressWarnings("checkstyle:MethodName")
    public HStoreManager hStoreManager() {
        return hStoreManager;
    }

    public VersionManager versionManager() {
        return version;
    }

    public String getAuthContext() {
        return this.client.getAuthContext();
    }

    public void setAuthContext(String auth) {
        this.client.setAuthContext(auth);
    }

    public void resetAuthContext() {
        this.client.resetAuthContext();
    }

    private static boolean hasConfiguredAuth(HugeClientBuilder builder) {
        return !Strings.isNullOrEmpty(builder.token()) ||
               !Strings.isNullOrEmpty(builder.username()) ||
               !Strings.isNullOrEmpty(builder.password());
    }

    private static RestClientConfig unauthProbeConfig(HugeClientBuilder builder) {
        return RestClientConfig.builder()
                               .token("")
                               .user("")
                               .password("")
                               .timeout(builder.timeout())
                               .connectTimeout(builder.connectTimeout())
                               .readTimeout(builder.readTimeout())
                               .maxConns(builder.maxConns())
                               .maxConnsPerRoute(builder.maxConnsPerRoute())
                               .idleTime(builder.idleTime())
                               .maxIdleConns(DEFAULT_MAX_IDLE_CONNECTIONS)
                               .trustStoreFile(builder.trustStoreFile())
                               .trustStorePassword(builder.trustStorePassword())
                               .builderCallback(builder.httpBuilderConsumer())
                               .build();
    }

    static RestClientConfig restClientConfig(HugeClientBuilder builder) {
        return RestClientConfig.builder()
                               .token(builder.token())
                               .user(builder.username())
                               .password(builder.password())
                               .timeout(builder.timeout())
                               .connectTimeout(builder.connectTimeout())
                               .readTimeout(builder.readTimeout())
                               .maxConns(builder.maxConns())
                               .maxConnsPerRoute(builder.maxConnsPerRoute())
                               .idleTime(builder.idleTime())
                               .maxIdleConns(DEFAULT_MAX_IDLE_CONNECTIONS)
                               .trustStoreFile(builder.trustStoreFile())
                               .trustStorePassword(builder.trustStorePassword())
                               .builderCallback(builder.httpBuilderConsumer())
                               .build();
    }
}
