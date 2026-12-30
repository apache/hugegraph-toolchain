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

package org.apache.hugegraph.structure.traverser;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

import org.apache.hugegraph.api.API;
import org.apache.hugegraph.api.traverser.TraversersAPI;
import org.apache.hugegraph.structure.constant.Direction;
import org.apache.hugegraph.structure.constant.Traverser;
import org.apache.hugegraph.util.E;

import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.annotation.JsonProperty;

public class CustomizedPathsRequest {

    // Supported targets can enforce a smaller limit.
    private static final long MAX_SKIP_DEGREE = 10_000_000L;

    @JsonProperty("sources")
    private VerticesArgs sources;
    @JsonProperty("steps")
    private List<Step> steps;
    @JsonProperty("sort_by")
    private SortBy sortBy;
    @JsonProperty("capacity")
    private long capacity;
    @JsonProperty("limit")
    private long limit;
    @JsonProperty("with_vertex")
    public boolean withVertex;
    @JsonProperty("with_edge")
    private boolean withEdge;

    private CustomizedPathsRequest() {
        this.sources = null;
        this.steps = new ArrayList<>();
        this.sortBy = SortBy.NONE;
        this.capacity = Traverser.DEFAULT_CAPACITY;
        this.limit = Traverser.DEFAULT_PATHS_LIMIT;
        this.withVertex = false;
        this.withEdge = false;
    }

    public static Builder builder() {
        return new Builder();
    }

    public void validateSkipDegrees() {
        if (this.steps == null) {
            return;
        }
        for (Step step : this.steps) {
            if (step != null) {
                step.validateSkipDegree();
            }
        }
    }

    @Override
    public String toString() {
        return String.format("CustomizedPathsRequest{sourceVertex=%s,steps=%s," +
                             "sortBy=%s,capacity=%s,limit=%s," +
                             "withVertex=%s,withEdge=%s}", this.sources, this.steps,
                             this.sortBy, this.capacity, this.limit,
                             this.withVertex, this.withEdge);
    }

    public static class Builder {

        private final CustomizedPathsRequest request;
        private final VerticesArgs.Builder sourcesBuilder;
        private final List<Step.Builder> stepBuilders;

        private Builder() {
            this.request = new CustomizedPathsRequest();
            this.sourcesBuilder = VerticesArgs.builder();
            this.stepBuilders = new ArrayList<>();
        }

        public VerticesArgs.Builder sources() {
            return this.sourcesBuilder;
        }

        public Step.Builder steps() {
            Step.Builder builder = new Step.Builder();
            this.stepBuilders.add(builder);
            return builder;
        }

        public Builder sortBy(SortBy sortBy) {
            this.request.sortBy = sortBy;
            return this;
        }

        public Builder capacity(long capacity) {
            TraversersAPI.checkCapacity(capacity);
            this.request.capacity = capacity;
            return this;
        }

        public Builder limit(long limit) {
            TraversersAPI.checkLimit(limit);
            this.request.limit = limit;
            return this;
        }

        public Builder withVertex(boolean withVertex) {
            this.request.withVertex = withVertex;
            return this;
        }

        public Builder withEdge(boolean withEdge) {
            this.request.withEdge = withEdge;
            return this;
        }

        public CustomizedPathsRequest build() {
            CustomizedPathsRequest built = new CustomizedPathsRequest();
            built.sources = new VerticesArgs(this.sourcesBuilder.build());
            built.sortBy = this.request.sortBy;
            built.capacity = this.request.capacity;
            built.limit = this.request.limit;
            built.withVertex = this.request.withVertex;
            built.withEdge = this.request.withEdge;
            for (Step.Builder builder : this.stepBuilders) {
                built.steps.add(builder.build());
            }
            E.checkArgument(!built.steps.isEmpty(),
                            "Steps can't be null or empty");
            TraversersAPI.checkCapacity(built.capacity);
            TraversersAPI.checkLimit(built.limit);
            return built;
        }
    }

    public static class Step {

        @JsonProperty("direction")
        private String direction;
        @JsonProperty("labels")
        private List<String> labels;
        @JsonProperty("properties")
        private Map<String, Object> properties;
        @JsonProperty("weight_by")
        private String weightBy;
        @JsonProperty("default_weight")
        private double defaultWeight;
        @JsonProperty("degree")
        private long degree;
        @JsonInclude(JsonInclude.Include.NON_DEFAULT)
        @JsonProperty("skip_degree")
        private long skipDegree;
        @JsonProperty("sample")
        private long sample;

        private Step() {
            this.direction = null;
            this.labels = new ArrayList<>();
            this.properties = new HashMap<>();
            this.weightBy = null;
            this.defaultWeight = Traverser.DEFAULT_WEIGHT;
            this.degree = Traverser.DEFAULT_MAX_DEGREE;
            this.skipDegree = 0L;
            this.sample = Traverser.DEFAULT_SAMPLE;
        }

        private void validateSkipDegree() {
            TraversersAPI.checkSkipDegree(this.skipDegree, this.degree, API.NO_LIMIT);
            E.checkArgument(this.skipDegree <= MAX_SKIP_DEGREE,
                            "The skipped degree must be <= %s, but got '%s'",
                            MAX_SKIP_DEGREE, this.skipDegree);
        }

        @Override
        public String toString() {
            return String.format("Step{direction=%s,labels=%s,properties=%s," +
                                 "weightBy=%s,defaultWeight=%s,degree=%s," +
                                 "skipDegree=%s,sample=%s}", this.direction, this.labels,
                                 this.properties, this.weightBy,
                                 this.defaultWeight, this.degree, this.skipDegree,
                                 this.sample);
        }

        public static class Builder {

            private final Step step;

            private Builder() {
                this.step = new Step();
            }

            public Builder direction(Direction direction) {
                this.step.direction = direction.toString();
                return this;
            }

            public Builder labels(List<String> labels) {
                this.step.labels.addAll(labels);
                return this;
            }

            public Builder labels(String... labels) {
                this.step.labels.addAll(Arrays.asList(labels));
                return this;
            }

            public Builder properties(Map<String, Object> properties) {
                this.step.properties = properties;
                return this;
            }

            public Builder properties(String key, Object value) {
                this.step.properties.put(key, value);
                return this;
            }

            public Builder weightBy(String property) {
                this.step.weightBy = property;
                return this;
            }

            public Builder defaultWeight(double weight) {
                this.step.defaultWeight = weight;
                return this;
            }

            public Builder degree(long degree) {
                TraversersAPI.checkDegree(degree);
                this.step.degree = degree;
                return this;
            }

            public Builder skipDegree(long skipDegree) {
                this.step.skipDegree = skipDegree;
                return this;
            }

            public Builder sample(int sample) {
                E.checkArgument(sample == API.NO_LIMIT || sample > 0,
                                "The sample must be > 0 or == -1, but got: %s",
                                sample);
                this.step.sample = sample;
                return this;
            }

            private Step build() {
                TraversersAPI.checkDegree(this.step.degree);
                this.step.validateSkipDegree();
                E.checkArgument(this.step.sample > 0 ||
                                this.step.sample == API.NO_LIMIT,
                                "The sample must be > 0 or == -1, but got: %s",
                                this.step.sample);
                E.checkArgument(this.step.degree == API.NO_LIMIT ||
                                this.step.degree >= this.step.sample,
                                "Degree must be greater than or equal to " +
                                "sample, but got degree %s and sample %s",
                                this.step.degree, this.step.sample);
                Step built = new Step();
                built.direction = this.step.direction;
                built.labels.addAll(this.step.labels);
                built.properties = this.step.properties == null ? null : new LinkedHashMap<>(this.step.properties);
                built.weightBy = this.step.weightBy;
                built.defaultWeight = this.step.defaultWeight;
                built.degree = this.step.degree;
                built.skipDegree = this.step.skipDegree;
                built.sample = this.step.sample;
                return built;
            }
        }
    }

    public enum SortBy {
        INCR,
        DECR,
        NONE
    }
}
