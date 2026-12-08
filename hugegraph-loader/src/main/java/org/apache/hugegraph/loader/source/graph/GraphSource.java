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

package org.apache.hugegraph.loader.source.graph;

import java.util.List;
import java.util.Map;

import org.apache.commons.lang3.StringUtils;
import org.apache.commons.lang3.exception.ExceptionUtils;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.factory.PDHugeClientFactory;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.source.AbstractSource;
import org.apache.hugegraph.loader.source.SourceEndpoint;
import org.apache.hugegraph.loader.source.SourceType;
import org.apache.hugegraph.loader.source.file.FileSource;
import org.apache.hugegraph.util.E;

import com.fasterxml.jackson.annotation.JsonProperty;

import lombok.Data;

@Data
public class GraphSource extends AbstractSource {
    @JsonProperty("pd-peers")
    private String pdPeers;

    @JsonProperty("meta-endpoints")
    private String metaEndPoints;

    @JsonProperty("cluster")
    private String cluster;

    @JsonProperty("graphspace")
    private String graphSpace;

    @JsonProperty("graph")
    private String graph;

    @JsonProperty("username")
    private String username;

    @JsonProperty("password")
    private String password;

    @JsonProperty("selected_vertices")
    private List<SelectedLabelDes> selectedVertices;

    @JsonProperty("ignored_vertices")
    private List<IgnoredLabelDes> ignoredVertices;

    @JsonProperty("selected_edges")
    private List<SelectedLabelDes> selectedEdges;

    @JsonProperty("ignored_edges")
    private List<IgnoredLabelDes> ignoredEdges;

    @JsonProperty("batch_size")
    private int batchSize = 500;

    @Override
    public SourceType type() {
        return SourceType.GRAPH;
    }

    @Override
    public String description() {
        return String.format("%s(cluster=%s, graphspace=%s, graph=%s, pd=%s)", this.type(),
                             this.cluster, this.graphSpace, this.graph, SourceEndpoint.peers(this.pdPeers));
    }

    @Override
    public String toString() {
        return this.description();
    }

    @Override
    public void check() throws IllegalArgumentException {
        super.check();

        E.checkArgument(!StringUtils.isEmpty(this.graphSpace),
                        "graphspace of GraphInput must be not empty");

        E.checkArgument(!StringUtils.isEmpty(this.graph),
                        "graph of GraphInput must be not empty");
    }

    @Override
    public FileSource asFileSource() {
        FileSource source = new FileSource();
        source.header(this.header());
        source.charset(this.charset());
        source.listFormat(this.listFormat());

        return source;
    }

    @Data
    public static class SelectedLabelDes {
        @JsonProperty("query")
        private Map<String, Object> query;

        @JsonProperty("label")
        private String label;

        @JsonProperty("properties")
        private List<String> properties;
    }

    @Data
    public static class IgnoredLabelDes {
        @JsonProperty("label")
        private String label;

        @JsonProperty("properties")
        private List<String> properties;
    }

    public HugeClient createHugeClient() {
        try {
            PDHugeClientFactory factory = new PDHugeClientFactory(this.pdPeers);
            try {
                return factory.createAuthClient(this.cluster, this.graphSpace, this.graph, null,
                                                this.username, this.password);
            } finally {
                factory.close();
            }
        } catch (RuntimeException e) {
            String detail = e.getClass().getSimpleName();
            for (Throwable cause : ExceptionUtils.getThrowableList(e)) {
                if (cause instanceof ServerException server && server.status() > 0) {
                    detail = "HTTP " + server.status() + ", " + server.getClass().getSimpleName();
                    break;
                }
            }
            throw new ConnectionFailure(this.description(), detail);
        }
    }

    public static final class ConnectionFailure extends LoadException {
        private static final long serialVersionUID = 1L;

        private final String detail;

        private ConnectionFailure(String source, String detail) {
            super("Failed to connect to %s (%s)", source, detail);
            this.detail = detail;
        }

        public String detail() {
            return this.detail;
        }
    }
}
