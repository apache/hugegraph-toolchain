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

package org.apache.hugegraph.service.query;

import com.google.common.collect.ImmutableMap;
import com.google.common.collect.ImmutableSet;
import com.google.common.collect.Iterables;
import lombok.extern.log4j.Log4j2;
import org.apache.commons.lang3.StringUtils;
import org.apache.hugegraph.api.gremlin.GremlinRequest;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.query.AdjacentQuery;
import org.apache.hugegraph.entity.query.GraphView;
import org.apache.hugegraph.entity.query.GremlinQuery;
import org.apache.hugegraph.entity.query.GremlinResult;
import org.apache.hugegraph.entity.query.JsonView;
import org.apache.hugegraph.entity.query.TableView;
import org.apache.hugegraph.entity.query.TypedResult;
import org.apache.hugegraph.entity.query.GremlinResult.Type;
import org.apache.hugegraph.entity.schema.VertexLabelEntity;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.IllegalGremlinException;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.rest.ClientException;
import org.apache.hugegraph.service.schema.VertexLabelService;
import org.apache.hugegraph.structure.GraphElement;
import org.apache.hugegraph.structure.constant.Direction;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Path;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.gremlin.Result;
import org.apache.hugegraph.structure.gremlin.ResultSet;
import org.apache.hugegraph.util.E;
import org.apache.hugegraph.util.Ex;
import org.apache.hugegraph.util.GremlinUtil;
import org.apache.hugegraph.util.ReadOnlyCypher;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.http.HttpStatus;
import org.springframework.stereotype.Service;
import org.springframework.util.CollectionUtils;

import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.HashMap;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.stream.Collectors;

@Log4j2
@Service
public class QueryService {

    private static final Set<String> ILLEGAL_GREMLIN_EXCEPTIONS = ImmutableSet.of(
            "groovy.lang.MissingPropertyException",
            "groovy.lang.MissingMethodException",
            "groovy.lang.MissingFieldException",
            "groovy.lang.MissingClassException",
            "groovy.lang.IncorrectClosureArgumentsException",
            "org.codehaus.groovy.control.CompilationFailedException",
            "org.codehaus.groovy.control.MultipleCompilationErrorsException",
            "org.codehaus.groovy.runtime.metaclass.MethodSelectionException"
    );

    public static final Set<String> CONDITION_OPERATORS = ImmutableSet.of(
            "eq", "gt", "gte", "lt", "lte", "neq"
    );

    public static final int GRAPH_VERTEX_LIMIT = 1000;

    private static final String CONN_REFUSED_MSG = "Connection refused";

    @Autowired
    private HugeConfig config;
    @Autowired
    private VertexLabelService vlService;

    public ResultSet executeQueryCount(HugeClient client, String query) {

        log.debug("Execute Gremlin count query");
        // Execute gremlin query
        ResultSet resultSet = this.executeGremlin(query, client);
        return resultSet;
    }

    public GremlinResult executeGremlinQuery(HugeClient client, GremlinQuery query) {

        log.debug("Execute Gremlin query");
        String gremlin = this.optimize(query.getContent());
        boolean defaultLimitApplied = !gremlin.equals(query.getContent());
        if (query.isPreview()) {
            // Stop ordinary read traversals upstream. The extra row tells the
            // browser whether its bounded preview omits further results.
            gremlin = GremlinUtil.optimizePreviewLimit(gremlin, GRAPH_VERTEX_LIMIT + 1);
        }
        log.debug("Gremlin query optimized");
        // Execute gremlin query
        ResultSet resultSet = this.executeGremlin(gremlin, client);
        GremlinResult result = this.buildQueryResult(resultSet, client, query.isPreview());
        result.setDefaultLimitApplied(defaultLimitApplied);
        int defaultLimit = this.config.get(HubbleOptions.GREMLIN_SUFFIX_LIMIT);
        result.setDefaultLimit(query.isPreview() ? Math.min(defaultLimit, GRAPH_VERTEX_LIMIT) : defaultLimit);
        return result;
    }

    public JsonView executeSingleGremlinQuery(HugeClient client, GremlinQuery query) {

        log.debug("Execute single Gremlin query");
        String gremlin = this.optimize(query.getContent());
        log.debug("Single Gremlin query optimized");
        // Execute gremlin query
        ResultSet resultSet = this.executeGremlin(gremlin, client);
        // Scan data, vote the result type
        TypedResult typedResult = this.parseResults(resultSet);
        // Build json view
        JsonView jsonView = new JsonView(typedResult.getData());
        return jsonView;
    }

    public GremlinResult executeCypherQuery(HugeClient client, String query) {
        return this.executeCypherQuery(client, query, false);
    }

    public GremlinResult executeCypherQuery(HugeClient client, String query, boolean preview) {
        int defaultLimit = preview ? this.config.get(HubbleOptions.GREMLIN_SUFFIX_LIMIT) : 0;
        ReadOnlyCypher.PreviewQuery limited = preview ?
                ReadOnlyCypher.preview(query, defaultLimit, GRAPH_VERTEX_LIMIT + 1) : null;
        ResultSet resultSet = this.executeCypher(limited == null ? query : limited.query(), client);
        GremlinResult result = this.buildCypherResult(resultSet, client, preview);
        if (limited != null) {
            result.setDefaultLimitApplied(limited.defaultLimitApplied());
            result.setDefaultLimit(Math.min(defaultLimit, GRAPH_VERTEX_LIMIT));
        }
        return result;
    }

    private GremlinResult buildQueryResult(ResultSet resultSet, HugeClient client, boolean preview) {
        // Scan data, vote the result type
        TypedResult typedResult = this.parseResults(resultSet,
                                  preview ? GRAPH_VERTEX_LIMIT : Integer.MAX_VALUE);
        QueryPropertyPreview propertyPreview = preview ? new QueryPropertyPreview() : null;
        if (propertyPreview != null) {
            typedResult = propertyPreview.project(typedResult);
        }
        boolean resultTruncated = typedResult.isTruncated();
        GraphView graphView = typedResult.getType().isGraph() ?
                              this.buildGraphView(typedResult.getData(), client, resultTruncated, preview) :
                              new GraphView();
        return this.queryResult(graphView, resultTruncated, propertyPreview)
                   .type(typedResult.getType())
                   .jsonView(new JsonView(typedResult.getData()))
                   .tableView(this.buildTableView(typedResult))
                   .build();
    }

    private GremlinResult buildCypherResult(ResultSet resultSet, HugeClient client, boolean preview) {
        // Cypher returns records. The SDK's Gremlin iterator interprets some
        // valid column names (such as "type" and "labels") as element metadata.
        List<Object> data = resultSet == null ? Collections.emptyList() : resultSet.data();
        // Match the SDK iterator's validation of the response envelope.
        E.checkState(data != null, "Invalid response from server");
        if (data.isEmpty()) {
            return this.queryResult(new GraphView(), false, preview ? new QueryPropertyPreview() : null)
                       .type(Type.EMPTY).jsonView(new JsonView()).tableView(new TableView()).build();
        }

        boolean truncated = preview && data.size() > GRAPH_VERTEX_LIMIT;
        List<Object> records = truncated ? data.subList(0, GRAPH_VERTEX_LIMIT) : data;
        Type type = this.cypherResultType(records);
        GraphView graphView = this.buildCypherGraphView(records, client, truncated, preview);
        // Rows and the canvas project different objects from the Cypher response.
        // Bound each preview without charging the canvas again for the rows.
        QueryPropertyPreview rowPreview = preview ? new QueryPropertyPreview() : null;
        QueryPropertyPreview graphPreview = preview ? new QueryPropertyPreview() : null;
        List<Object> rows = preview ? rowPreview.projectRecords(records) : records;
        return this.queryResult(graphView, truncated || rows.size() < records.size(), graphPreview)
                   .propertiesTruncated(preview && (rowPreview.truncated() || graphPreview.truncated()))
                   .type(type)
                   .jsonView(new JsonView(rows))
                   .tableView(this.buildCypherTable(rows))
                   .build();
    }

    private GremlinResult.GremlinResultBuilder queryResult(GraphView graphView, boolean resultTruncated,
                                                           QueryPropertyPreview propertyPreview) {
        boolean preview = propertyPreview != null;
        if (preview) {
            graphView = propertyPreview.project(graphView);
        }
        return GremlinResult.builder()
                            .graphView(graphView)
                            .propertiesTruncated(preview && propertyPreview.truncated())
                            .propertyPreviewLimit(preview ? QueryPropertyPreview.STRING_LIMIT : 0)
                            .propertyPreviewVertexIds(preview ?
                                                      propertyPreview.partialElementIds(graphView.getVertices()) :
                                                      null)
                            .propertyPreviewEdgeIds(preview ?
                                                    propertyPreview.partialElementIds(graphView.getEdges()) :
                                                    null)
                            .resultTruncated(resultTruncated)
                            .resultLimit(preview ? GRAPH_VERTEX_LIMIT : 0)
                            .graphTruncated(graphView.isTruncated())
                            .graphVertexLimit(preview ? GRAPH_VERTEX_LIMIT : 0)
                            .graphEdgeLimit(preview ? this.config.get(HubbleOptions.GREMLIN_EDGES_TOTAL_LIMIT) : 0);
    }

    private ResultSet executeCypher(String cypher, HugeClient client) {
        try {
            return client.cypher().cypher(cypher);
        } catch (ServerException e) {
            String exception = e.exception();
            log.error("Cypher execute failed with HTTP status {}", e.status());
            if (ILLEGAL_GREMLIN_EXCEPTIONS.contains(exception)) {
                throw new IllegalGremlinException("gremlin.illegal-statemnt", e,
                        e.message());
            }
            throw this.serverQueryException(e);
        } catch (ClientException e) {
            throwIfTimeout(e, "cypher.execute.timeout");
            Throwable cause = e.getCause();
            if (cause != null) {
                String message = cause.getMessage();
                if (message != null && message.contains(CONN_REFUSED_MSG)) {
                    throw new InternalException("gremlin.connection.refused", e,
                            message);
                }
            }
            throw e;
        } catch (Exception e) {
            throwIfTimeout(e, "cypher.execute.timeout");
            log.error("Cypher execute failed with {}",
                      e.getClass().getSimpleName());
            throw new ExternalException("gremlin.execute.failed", e,
                    e.getMessage());
        }
    }

    public Long executeGremlinAsyncTask(HugeClient client, GremlinQuery query) {

        log.debug("Execute asynchronous Gremlin query");
        // Execute optimized gremlin query
        GremlinRequest request = new GremlinRequest(query.getContent());
        try {
            return client.gremlin().executeAsTask(request);
        } catch (ServerException e) {
            throw this.serverQueryException(e);
        }
    }

    public Long executeCypherAsyncTask(HugeClient client, String query) {

        log.debug("Execute asynchronous Cypher query");
        // Execute optimized gremlin query
        try {
            return client.cypher().executeAsTask(query);
        } catch (ServerException e) {
            throw this.serverQueryException(e);
        }
    }

    public GremlinResult expandVertex(HugeClient client, AdjacentQuery query) {

        // Build gremlin query
        String gremlin = this.buildGremlinQuery(client, query);
        log.debug("Execute vertex expansion query");
        // Execute gremlin query
        ResultSet resultSet = this.executeGremlin(gremlin, client);

        Map<Object, Vertex> vertices = new LinkedHashMap<>();
        List<Edge> edges = new ArrayList<>(resultSet.size());
        for (Iterator<Result> iter = resultSet.iterator(); iter.hasNext();) {
            Path path = iter.next().getPath();
            List<Object> objects = path.objects();
            Ex.check(objects.size() == 3,
                     "The expanded vertex path must contain 3 objects, " +
                     "but got %s", objects.size());
            Edge edge = (Edge) objects.get(1);
            Vertex vertex = (Vertex) objects.get(2);
            // Filter vertices and edges that existed in query
            if (query.retainEdge(edge)) {
                edges.add(edge);
            }
            if (query.retainVertex(vertex)) {
                vertices.putIfAbsent(vertex.id(), vertex);
            }
        }
        // Parallel edges share a neighbor; spend its property budget only once.
        QueryPropertyPreview propertyPreview = new QueryPropertyPreview();
        GraphView graphView = propertyPreview.project(new GraphView(vertices.values(), edges));
        return GremlinResult.builder()
                            .type(Type.PATH)
                            .graphView(graphView)
                            .propertiesTruncated(propertyPreview.truncated())
                            .propertyPreviewLimit(QueryPropertyPreview.STRING_LIMIT)
                            .propertyPreviewVertexIds(propertyPreview.partialElementIds(graphView.getVertices()))
                            .propertyPreviewEdgeIds(propertyPreview.partialElementIds(graphView.getEdges()))
                            .build();
    }

    private String optimize(String content) {
        // Optimize each gremlin statemnts
        int limit = this.config.get(HubbleOptions.GREMLIN_SUFFIX_LIMIT);
        // The statement splitting is quote-aware, see GremlinUtil
        return GremlinUtil.optimizeLimit(content, limit);
    }

    private ResultSet executeGremlin(String gremlin, HugeClient client) {
        try {
            return client.gremlin().gremlin(gremlin).execute();
        } catch (ServerException e) {
            String exception = e.exception();
            log.error("Gremlin execute failed with HTTP status {}", e.status());
            if (ILLEGAL_GREMLIN_EXCEPTIONS.contains(exception)) {
                throw new IllegalGremlinException("gremlin.illegal-statemnt", e,
                                                  e.message());
            }
            throw this.serverQueryException(e);
        } catch (ClientException e) {
            throwIfTimeout(e, "gremlin.execute.timeout");
            Throwable cause = e.getCause();
            if (cause != null) {
                String message = cause.getMessage();
                if (message != null && message.contains(CONN_REFUSED_MSG)) {
                    throw new InternalException("gremlin.connection.refused", e,
                                                message);
                }
            }
            throw e;
        } catch (Exception e) {
            throwIfTimeout(e, "gremlin.execute.timeout");
            log.error("Gremlin execute failed with {}",
                      e.getClass().getSimpleName());
            throw new ExternalException("gremlin.execute.failed", e,
                                        e.getMessage());
        }
    }

    private static void throwIfTimeout(Exception error, String messageKey) {
        for (Throwable cause : org.apache.commons.lang3.exception.ExceptionUtils.getThrowables(error)) {
            if (cause instanceof java.net.SocketTimeoutException ||
                cause instanceof java.net.http.HttpTimeoutException ||
                cause instanceof java.util.concurrent.TimeoutException) {
                throw new ExternalException(HttpStatus.GATEWAY_TIMEOUT.value(), messageKey, error);
            }
        }
    }

    private ExternalException serverQueryException(ServerException exception) {
        int status = exception.status() > 0 ? exception.status() : 400;
        if (status == HttpStatus.UNAUTHORIZED.value()) {
            return new ExternalException(HttpStatus.BAD_GATEWAY.value(),
                                         "gremlin.server.authentication-failed",
                                         exception);
        }
        if (status == 503) {
            return new ExternalException(status, "gremlin.server.unavailable",
                                         exception);
        }
        String detail = exception.message();
        if (StringUtils.isBlank(detail)) {
            detail = exception.cause();
        }
        if (StringUtils.isBlank(detail)) {
            detail = exception.exception();
        }
        if (StringUtils.isBlank(detail)) {
            detail = "HTTP " + status;
        }
        return new ExternalException(status, "gremlin.execute.failed",
                                     exception, detail);
    }

    private TypedResult parseResults(ResultSet resultSet) {
        return this.parseResults(resultSet, Integer.MAX_VALUE);
    }

    private TypedResult parseResults(ResultSet resultSet, int limit) {
        if (resultSet == null) {
            return new TypedResult(Type.EMPTY, null);
        }
        Iterator<Result> iter = resultSet.iterator();
        if (!iter.hasNext()) {
            return new TypedResult(Type.EMPTY, null);
        }

        Map<Type, Integer> typeVotes = new HashMap<>();
        List<Object> typedData = new ArrayList<>(Math.min(resultSet.size(), limit));
        int rows = 0;
        boolean truncated = false;
        while (iter.hasNext() && rows++ < limit && typedData.size() < limit) {
            Result result = iter.next();
            if (result == null) {
                // NOTE: null value doesn't vote
                continue;
            }
            Object object = result.getObject();
            if (object instanceof Map<?, ?> row) {
                List<Object> elements = unwrapCypherElements(row);
                if (elements != null) {
                    for (Object element : elements) {
                        if (typedData.size() >= limit) {
                            truncated = true;
                            break;
                        }
                        Type elementType = element instanceof Vertex ?
                                           Type.VERTEX : Type.EDGE;
                        typeVotes.compute(elementType,
                                          (k, v) -> v == null ? 1 : v + 1);
                        typedData.add(element);
                    }
                    continue;
                }
            }
            Type type;
            if (object instanceof Vertex) {
                type = Type.VERTEX;
            } else if (object instanceof Edge) {
                type = Type.EDGE;
            } else if (object instanceof Path) {
                type = Type.PATH;
            } else {
                type = Type.GENERAL;
            }
            typeVotes.compute(type, (k, v) -> v == null ? 1 : v + 1);
            typedData.add(object);
        }

        return new TypedResult(this.resultType(typeVotes), typedData, truncated || iter.hasNext());
    }

    private Type resultType(Map<Type, Integer> votes) {
        return votes.isEmpty() ? Type.EMPTY :
               Collections.max(votes.entrySet(), Comparator.comparingInt(Map.Entry::getValue)).getKey();
    }

    private Type cypherResultType(List<Object> rows) {
        // Retain the result summary for clients without using it to filter any view.
        Map<Type, Integer> votes = new HashMap<>();
        for (Object row : rows) {
            if (!(row instanceof Map<?, ?> cells) || cells.isEmpty()) {
                votes.merge(Type.GENERAL, 1, Integer::sum);
                continue;
            }
            int vertices = 0;
            int edges = 0;
            for (Object value : cells.values()) {
                Type type = cypherElementType(value);
                if (type == Type.VERTEX) {
                    vertices++;
                } else if (type == Type.EDGE) {
                    edges++;
                }
            }
            if (vertices + edges == cells.size()) {
                if (vertices > 0) {
                    votes.merge(Type.VERTEX, vertices, Integer::sum);
                }
                if (edges > 0) {
                    votes.merge(Type.EDGE, edges, Integer::sum);
                }
            } else {
                votes.merge(Type.GENERAL, 1, Integer::sum);
            }
        }
        return this.resultType(votes);
    }

    private TableView buildCypherTable(List<Object> rows) {
        Set<String> columns = new LinkedHashSet<>();
        for (Object row : rows) {
            if (!(row instanceof Map<?, ?> cells)) {
                List<Object> wrapped = new ArrayList<>(rows.size());
                for (Object value : rows) {
                    wrapped.add(Collections.singletonMap(TableView.GENERAL_HEADER.get(0), value));
                }
                return new TableView(TableView.GENERAL_HEADER, wrapped);
            }
            cells.keySet().forEach(key -> columns.add(String.valueOf(key)));
        }
        return new TableView(new ArrayList<>(columns), rows);
    }

    private TableView buildTableView(TypedResult typedResult) {
        List<Object> data = typedResult.getData();
        if (CollectionUtils.isEmpty(data)) {
            return new TableView();
        }

        return switch (typedResult.getType()) {
            case EMPTY -> new TableView();
            case GENERAL -> new TableView(TableView.GENERAL_HEADER,
                    data.stream().map(object -> ImmutableMap.of("result", object))
                        .collect(Collectors.toCollection(ArrayList::new)));
            case VERTEX -> new TableView(TableView.VERTEX_HEADER,
                    data.stream().filter(Vertex.class::isInstance)
                        .collect(Collectors.toCollection(ArrayList::new)));
            case EDGE -> new TableView(TableView.EDGE_HEADER,
                    data.stream().filter(Edge.class::isInstance)
                        .collect(Collectors.toCollection(ArrayList::new)));
            case PATH -> this.buildPathTableView(data);
        };
    }

    private TableView buildPathTableView(List<Object> data) {
        List<Object> paths = new ArrayList<>(data.size());
        for (Object object : data) {
            if (object instanceof Path path) {
                List<Object> ids = new ArrayList<>(path.size());
                for (Object element : path.objects()) {
                    if (element instanceof Vertex vertex) {
                        ids.add(vertex.id());
                    } else if (element instanceof Edge edge) {
                        ids.add(edge.id());
                    } else {
                        ids.add(element);
                    }
                }
                paths.add(ImmutableMap.of("path", ids));
            }
        }
        return new TableView(TableView.PATH_HEADER, paths);
    }

    /**
     * Cypher rows arrive as a map keyed by the RETURN variables whose values
     * are _type-tagged node/relationship maps. Unwrap them into detached
     * Vertex/Edge instances so such results can render as a graph; return
     * null when the row is not purely graph elements.
     */
    private static List<Object> unwrapCypherElements(Map<?, ?> row) {
        if (row.isEmpty()) {
            return null;
        }
        List<Object> elements = new ArrayList<>(row.size());
        for (Object value : row.values()) {
            Object element = toGraphElement(value);
            if (element == null) {
                return null;
            }
            elements.add(element);
        }
        return elements;
    }

    private static Type cypherElementType(Object value) {
        if (!(value instanceof Map<?, ?> map) ||
            !(map.get("_label") instanceof String) || !isGraphId(map.get("_id"))) {
            return Type.GENERAL;
        }
        if ("node".equals(map.get("_type"))) {
            return Type.VERTEX;
        }
        if ("relationship".equals(map.get("_type")) &&
            isGraphId(map.get("_outV")) && isGraphId(map.get("_inV"))) {
            return Type.EDGE;
        }
        return Type.GENERAL;
    }

    private static boolean isGraphId(Object id) {
        return id instanceof String || id instanceof Number;
    }

    private static Object toGraphElement(Object value) {
        return switch (cypherElementType(value)) {
            case VERTEX -> toCypherVertex((Map<?, ?>) value);
            case EDGE -> toCypherEdge((Map<?, ?>) value);
            default -> null;
        };
    }

    private static Vertex toCypherVertex(Map<?, ?> value) {
        Vertex vertex = new Vertex((String) value.get("_label"));
        vertex.id(value.get("_id"));
        copyElementProperties(value, vertex);
        return vertex;
    }

    private static Edge toCypherEdge(Map<?, ?> value) {
        Edge edge = new Edge((String) value.get("_label"));
        edge.id(String.valueOf(value.get("_id")));
        edge.sourceId(value.get("_outV"));
        edge.targetId(value.get("_inV"));
        copyElementProperties(value, edge);
        return edge;
    }

    private static void copyElementProperties(Map<?, ?> map, GraphElement element) {
        for (Map.Entry<?, ?> entry : map.entrySet()) {
            if (entry.getKey() instanceof String key &&
                !key.startsWith("_") && entry.getValue() != null) {
                // This is detached result data. It can contain Cypher maps
                // that the SDK's mutation-oriented property() rejects.
                element.properties().put(key, entry.getValue());
            }
        }
    }

    private GraphView buildCypherGraphView(List<Object> rows, HugeClient client,
                                           boolean resultTruncated, boolean preview) {
        GraphElements graph = this.newGraphElements(preview);
        int remaining = QueryPropertyPreview.VALUE_LIMIT;
        for (Object row : rows) {
            if (!(row instanceof Map<?, ?> cells)) {
                continue;
            }
            for (Object cell : cells.values()) {
                if (preview && remaining-- == 0) {
                    graph.truncated = true;
                    return this.enrichGraphView(graph, client, resultTruncated, preview);
                }
                if (cell instanceof List<?> list) {
                    // The server encodes a returned path as a list of graph
                    // elements. Bound its scan independently of table values.
                    int limit = preview ? Math.min(remaining, QueryPropertyPreview.PATH_LIMIT) : list.size();
                    int size = Math.min(list.size(), limit);
                    list.subList(0, size).forEach(graph::addCypher);
                    if (preview) {
                        remaining -= size;
                        graph.truncated |= size < list.size();
                    }
                } else {
                    graph.addCypher(cell);
                }
            }
        }
        return this.enrichGraphView(graph, client, resultTruncated, preview);
    }

    private GraphView buildGraphView(List<Object> data, HugeClient client,
                                     boolean resultTruncated, boolean preview) {
        GraphElements graph = this.newGraphElements(preview);
        for (Object object : data) {
            List<?> elements = object instanceof Path path ?
                               path.objects() :
                               Collections.singletonList(object);
            for (Object element : elements) {
                if (element instanceof Vertex vertex) {
                    if (graph.canAddVertex(vertex.id())) {
                        graph.vertices.put(vertex.id(), vertex);
                    }
                } else if (element instanceof Edge edge) {
                    if (graph.canAddEdge(edge.id())) {
                        graph.edges.put(edge.id(), edge);
                    }
                } else if (object instanceof Path) {
                    return new GraphView();
                }
            }
        }
        return this.enrichGraphView(graph, client, resultTruncated, preview);
    }

    private GraphElements newGraphElements(boolean preview) {
        int vertexLimit = preview ? GRAPH_VERTEX_LIMIT : Integer.MAX_VALUE;
        int edgeLimit = preview ? this.config.get(HubbleOptions.GREMLIN_EDGES_TOTAL_LIMIT) : Integer.MAX_VALUE;
        return new GraphElements(vertexLimit, edgeLimit);
    }

    private GraphView enrichGraphView(GraphElements graph, HugeClient client,
                                      boolean resultTruncated, boolean preview) {
        Map<Object, Vertex> vertices = graph.vertices;
        Map<String, Edge> edges = graph.edges;
        if (vertices.isEmpty() && edges.isEmpty()) {
            GraphView view = new GraphView();
            // An incomplete graph scan can hide every graph element. The
            // record limit alone does not imply an empty canvas was clipped.
            view.setTruncated(graph.truncated);
            return view;
        }
        boolean truncated = resultTruncated || graph.truncated;

        try {
            if (!edges.isEmpty()) {
                // Paths already contain most or all endpoints. Fetch only the
                // missing endpoints, within the requested graph view budget.
                vertices.putAll(this.verticesOfEdge(edges, vertices, client, graph.vertexLimit));
            } else if (!vertices.isEmpty() && !truncated) {
                // Preserve full raw query data without decorating oversized
                // vertex-only results through additional graph scans.
                if (vertices.size() > GRAPH_VERTEX_LIMIT) {
                    truncated = true;
                } else {
                    EdgePreview linked = this.edgesOfVertex(vertices, client);
                    edges = linked.edges();
                    truncated = linked.truncated();
                }
            }
        } catch (Exception e) {
            // Decoration must not discard the result of the user's query.
            log.warn("Failed to enrich graph view with linked elements", e);
            truncated = true;
        }

        int previousEdges = edges.size();
        if (preview) {
            final Map<Object, Vertex> previewVertices = vertices;
            edges.values().removeIf(edge -> !previewVertices.containsKey(edge.sourceId()) ||
                                            !previewVertices.containsKey(edge.targetId()));
        }
        GraphView view = new GraphView(vertices.values(), edges.values());
        view.setTruncated(truncated || previousEdges != edges.size());
        return view;
    }

    private static final class GraphElements {

        private final Map<Object, Vertex> vertices = new LinkedHashMap<>();
        private final Map<String, Edge> edges = new LinkedHashMap<>();
        private final int vertexLimit;
        private final int edgeLimit;
        private boolean truncated;

        private GraphElements(int vertexLimit, int edgeLimit) {
            this.vertexLimit = vertexLimit;
            this.edgeLimit = edgeLimit;
        }

        private boolean canAddVertex(Object id) {
            return this.canAdd(this.vertices, id, this.vertexLimit);
        }

        private boolean canAddEdge(String id) {
            return this.canAdd(this.edges, id, this.edgeLimit);
        }

        private boolean canAdd(Map<?, ?> elements, Object id, int limit) {
            if (elements.containsKey(id)) {
                return false;
            }
            if (elements.size() < limit) {
                return true;
            }
            this.truncated = true;
            return false;
        }

        private void addCypher(Object cell) {
            Type type = cypherElementType(cell);
            if (type == Type.VERTEX) {
                Map<?, ?> data = (Map<?, ?>) cell;
                Object id = data.get("_id");
                if (this.canAddVertex(id)) {
                    this.vertices.put(id, toCypherVertex(data));
                }
            } else if (type == Type.EDGE) {
                Map<?, ?> data = (Map<?, ?>) cell;
                String id = String.valueOf(data.get("_id"));
                if (this.canAddEdge(id)) {
                    this.edges.put(id, toCypherEdge(data));
                }
            }
        }
    }

    private String buildGremlinQuery(HugeClient client, AdjacentQuery query) {
        int degreeLimit = this.config.get(
                          HubbleOptions.GREMLIN_VERTEX_DEGREE_LIMIT);

        Object id = this.getRealVertexId(client, query);
        StringBuilder sb = new StringBuilder("g.V(");
        // vertex id
        sb.append(GremlinUtil.escapeId(id)).append(")");
        // direction
        String direction = query.getDirection() != null ?
                           query.getDirection().name() :
                           Direction.BOTH.name();
        sb.append(".toE(").append(direction);
        // edge label
        if (query.getEdgeLabel() != null) {
            sb.append(", ").append(GremlinUtil.escape(query.getEdgeLabel()))
              .append(")");
        } else {
            sb.append(")");
        }
        if (query.getConditions() != null) {
            // properties
            for (AdjacentQuery.Condition condition : query.getConditions()) {
                // key
                sb.append(".has(").append(GremlinUtil.escape(condition.getKey()))
                  .append(", ");
                // value
                sb.append(this.checkConditionOperator(condition.getOperator()))
                  .append("(")
                  .append(GremlinUtil.escape(this.checkConditionValue(
                          condition.getValue())))
                    .append(")");
                sb.append(")");
            }
        }
        // limit
        sb.append(".limit(").append(degreeLimit).append(")");
        // other vertex
        sb.append(".otherV().path()");
        return sb.toString();
    }

    private String checkConditionOperator(String operator) {
        Ex.check(CONDITION_OPERATORS.contains(operator),
                 "common.param.should-belong-to", "condition.operator",
                 CONDITION_OPERATORS);
        return operator;
    }

    private Object checkConditionValue(Object value) {
        Ex.check(value instanceof String || value instanceof Number ||
                 value instanceof Boolean,
                 "common.param.should-belong-to", "condition.value",
                 "String/Number/Boolean");
        return value;
    }

    private Object getRealVertexId(HugeClient client, AdjacentQuery query) {
        VertexLabelEntity entity = this.vlService.get(query.getVertexLabel(),
                                                      client);
        IdStrategy idStrategy = entity.getIdStrategy();
        String rawVertexId = query.getVertexId();
        try {
            if (idStrategy == IdStrategy.AUTOMATIC ||
                idStrategy == IdStrategy.CUSTOMIZE_NUMBER) {
                return Long.parseLong(rawVertexId);
            } else if (idStrategy == IdStrategy.CUSTOMIZE_UUID) {
                return UUID.fromString(rawVertexId);
            }
        } catch (Exception e) {
            throw new ExternalException("gremlin.convert-vertex-id.failed", e,
                                        rawVertexId, idStrategy);
        }

        Ex.check(idStrategy == IdStrategy.PRIMARY_KEY ||
                 idStrategy == IdStrategy.CUSTOMIZE_STRING,
                 "Unsupported vertex id strategy: %s", idStrategy);
        return rawVertexId;
    }

    private record EdgePreview(Map<String, Edge> edges, boolean truncated) {
    }

    private EdgePreview edgesOfVertex(Map<Object, Vertex> vertices,
                                            HugeClient client) {
        final HugeConfig config = this.config;
        int batchSize = config.get(HubbleOptions.GREMLIN_BATCH_QUERY_IDS);
        int edgeLimit = config.get(HubbleOptions.GREMLIN_EDGES_TOTAL_LIMIT);
        int degreeLimit = config.get(HubbleOptions.GREMLIN_VERTEX_DEGREE_LIMIT);

        Set<Object> vertexIds = vertices.keySet();
        Map<String, Edge> edges = new LinkedHashMap<>();
        Map<Object, Integer> degrees = new HashMap<>();
        boolean truncated = false;
        for (List<Object> batch : Iterables.partition(vertexIds, batchSize)) {
            if (edges.size() >= edgeLimit) {
                // Do not query further batches just to prove completeness.
                truncated = true;
                break;
            }
            List<String> escapedIds = batch.stream()
                                          .map(GremlinUtil::escapeId)
                                          .collect(Collectors.toList());
            String ids = StringUtils.join(escapedIds, ",");
            int batchLimit = edgeLimit - edges.size();
            String gremlin = String.format("g.V(%s).bothE().dedup().limit(%s)",
                                           ids, batchLimit + 1);
            ResultSet resultSet = client.gremlin().gremlin(gremlin).execute();
            truncated |= resultSet.size() > batchLimit;
            for (Iterator<Result> iter = resultSet.iterator();
                 iter.hasNext() && edges.size() < edgeLimit;) {
                Object object = iter.next().getObject();
                if (!(object instanceof Edge)) {
                    continue;
                }
                Edge edge = (Edge) object;
                Object source = edge.sourceId();
                Object target = edge.targetId();
                if (edges.containsKey(edge.id()) || !vertexIds.contains(source) ||
                    !vertexIds.contains(target)) {
                    continue;
                }
                int sourceDegree = degrees.getOrDefault(source, 0);
                int targetDegree = degrees.getOrDefault(target, 0);
                int sourceIncrement = source.equals(target) ? 2 : 1;
                if (sourceDegree + sourceIncrement > degreeLimit ||
                    targetDegree + 1 > degreeLimit) {
                    truncated = true;
                    continue;
                }
                edges.put(edge.id(), edge);
                degrees.put(source, sourceDegree + 1);
                degrees.merge(target, 1, Integer::sum);
            }
        }
        return new EdgePreview(edges, truncated);
    }

    private Map<Object, Vertex> verticesOfEdge(Map<String, Edge> edges,
                                               Map<Object, Vertex> existing,
                                               HugeClient client, int vertexLimit) {
        int batchSize = this.config.get(HubbleOptions.GREMLIN_BATCH_QUERY_IDS);
        int remaining = vertexLimit - existing.size();
        Set<Object> vertexIds = new LinkedHashSet<>();
        for (Edge edge : edges.values()) {
            for (Object id : new Object[]{edge.sourceId(), edge.targetId()}) {
                if (!existing.containsKey(id) && vertexIds.size() < remaining) {
                    vertexIds.add(id);
                }
            }
        }

        Map<Object, Vertex> vertices = new LinkedHashMap<>();
        for (List<Object> batch : Iterables.partition(vertexIds, batchSize)) {
            List<String> escapedIds = batch.stream()
                                          .map(GremlinUtil::escapeId)
                                          .collect(Collectors.toList());
            String ids = StringUtils.join(escapedIds, ",");
            ResultSet resultSet = client.gremlin().gremlin("g.V(" + ids + ")").execute();
            for (Iterator<Result> iter = resultSet.iterator(); iter.hasNext();) {
                Vertex vertex = iter.next().getVertex();
                if (vertexIds.contains(vertex.id()) && vertices.size() < remaining) {
                    vertices.put(vertex.id(), vertex);
                }
            }
        }
        return vertices;
    }
}
