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

package org.apache.hugegraph.service.space;

import com.baomidou.mybatisplus.core.metadata.IPage;
import com.baomidou.mybatisplus.extension.plugins.pagination.Page;
import org.apache.hugegraph.api.task.TasksWithPage;
// TODO fix import
//import org.apache.hugegraph.client.api.task.TasksWithPage;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaTemplateManager;
import org.apache.hugegraph.entity.space.GraphSpaceEntity;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.service.auth.UserService;
import org.apache.hugegraph.service.graphs.GraphsService;
import org.apache.hugegraph.structure.Task;
import org.apache.hugegraph.structure.space.GraphSpace;
import org.apache.hugegraph.structure.space.SchemaTemplate;
import org.apache.hugegraph.util.GremlinUtil;
import org.apache.hugegraph.util.HubbleUtil;
import org.apache.hugegraph.util.JsonUtil;
import org.apache.hugegraph.util.Log;
import org.apache.hugegraph.util.PageUtil;
import org.slf4j.Logger;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.http.HttpStatus;
import org.springframework.stereotype.Service;

import java.time.LocalDate;
import java.util.Comparator;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.function.Function;
import java.util.stream.Collectors;

@Service
public class GraphSpaceService {

    private static final Logger LOG = Log.logger(GraphSpaceService.class);

    @Autowired
    private UserService userService;

    @Autowired
    private GraphsService graphsService;

    /**
     * 统计所有图空间总数、图总数 统计顶点总数和边总数、顶点类型及边类型总数、前一天执行任务个数
     *
     * @param client hugegraph-client
     * @return 统计结果集
     */
    public Map<String, Long> metrics(HugeClient client) {
        long gsCount = 0L;
        long gCount = 0L;
        Long vCount = 0L;
        Long eCount = 0L;
        long vlCount = 0L;
        long elCount = 0L;
        long preDayTaskCount = 0L;
        try {
            List<String> graphSpaces = this.listAll(client);
            gsCount = graphSpaces.size();

            for (String gs : graphSpaces) {
                Map<String, Object> ev = evCount(client, gs);
                Map<String, Object> elVl = elAndVlCount(client, gs);
                Map<String, Object> task = preDayTaskCount(client, gs);

                vCount = addAvailableCount(vCount,
                                           (Number) ev.get("vertex"));
                eCount = addAvailableCount(eCount,
                                           (Number) ev.get("edge"));
                vlCount += ((Number) elVl.get("vertexlabel")).longValue();
                elCount += ((Number) elVl.get("edgelabel")).longValue();
                preDayTaskCount += ((Number) task.get("task")).longValue();

                gCount += Long.valueOf(
                        graphsService.listGraphNames(client, gs, "").size());
            }
        } catch (Exception e) {
            LOG.error("Failed to get SaaS metrics", e);
            throw e;
        }

        HashMap<String, Long> res = new HashMap<>();
        res.put("gsCount", gsCount);
        res.put("gCount", gCount);
        res.put("vCount", vCount);
        res.put("eCount", eCount);
        res.put("vlCount", vlCount);
        res.put("elCount", elCount);
        res.put("preDayTaskCount", preDayTaskCount);
        return res;
    }

    public IPage<Map<String, Object>> queryPage(HugeClient client, String query,
                                                String createTime, int pageNo,
                                                int pageSize) {
        return pageAndMap(queryAllGsMetadata(client, query, createTime),
                          pageNo, pageSize,
                          info -> graphSpaceView(client, info));
    }

    public List<Map<String, Object>> queryAllGs(HugeClient client, String query,
                                                String createTime) {
        return queryAllGsMetadata(client, query, createTime).stream()
                .map(info -> graphSpaceView(client, info))
                .collect(Collectors.toList());
    }

    public Map<String, Object> queryBriefPage(
            HugeClient client, String query, String createTime,
            int pageNo, int pageSize, boolean anonymous, boolean administrator,
            String selected) {
        PageUtil.checkPositivePage(pageNo, pageSize);
        if (administrator && !anonymous) {
            return briefPage(queryAllGsMetadata(client, "", createTime),
                             query, pageNo, pageSize, selected,
                             info -> info.get("name").toString(),
                             info -> (String) info.get("nickname"));
        }
        List<GraphSpace> spaces = anonymous ?
                queryAnonymousSpaces(client, "", createTime) :
                queryAccessibleSpaces(client, "", createTime);
        return briefPage(spaces, query, pageNo, pageSize, selected,
                         GraphSpace::getName, GraphSpace::getNickname);
    }

    private static <S> Map<String, Object> briefPage(
            List<S> spaces, String query, int pageNo, int pageSize, String selected,
            Function<S, String> name, Function<S, String> nickname) {
        // Resolve the selected option from the same authorized list, even when
        // it is outside the page or search. Only project the requested page.
        Map<String, Object> selectedSpace = spaces.stream()
                .filter(space -> name.apply(space).equals(selected)).findFirst()
                .map(space -> briefView(name.apply(space), nickname.apply(space)))
                .orElse(null);
        String search = query == null ? "" : query.toLowerCase(Locale.ROOT);
        List<S> matching = spaces.stream().filter(space ->
                name.apply(space).toLowerCase(Locale.ROOT).contains(search) ||
                nickname.apply(space) != null &&
                nickname.apply(space).toLowerCase(Locale.ROOT).contains(search))
                .collect(Collectors.toList());
        IPage<Map<String, Object>> page = pageAndMap(matching, pageNo, pageSize,
                space -> briefView(name.apply(space), nickname.apply(space)));
        Map<String, Object> result = new HashMap<>();
        result.put("records", page.getRecords());
        result.put("total", page.getTotal());
        result.put("current", page.getCurrent());
        result.put("size", page.getSize());
        result.put("pages", page.getPages());
        result.put("selected", selectedSpace);
        return result;
    }

    private static Map<String, Object> briefView(Object name, Object nickname) {
        Map<String, Object> info = new HashMap<>();
        info.put("name", name);
        info.put("nickname", nickname == null ? name : nickname);
        return info;
    }

    private List<Map<String, Object>> queryAllGsMetadata(
            HugeClient client, String query, String createTime) {
        List<Map<String, Object>> results = client.graphSpace()
                .listProfile(query).stream()
                .filter(info -> info.get("create_time").toString()
                                    .compareTo(createTime) > 0)
                .collect(Collectors.toList());
        Collections.sort(results, (a, b) -> new BuiltInFirst().compare(
                a.get("name").toString(), b.get("name").toString()));
        return results;
    }

    private Map<String, Object> graphSpaceView(
            HugeClient client, Map<String, Object> source) {
        Map<String, Object> info = new HashMap<>(source);
        removeSensitiveFields(info);
        String name = info.get("name").toString();
        info.put("graphspace_admin",
                 userService.listGraphSpaceAdmin(client, name));
        info.put("statistic", Collections.emptyMap());
        return info;
    }

    public List<Map<String, Object>> queryAccessibleGs(HugeClient client,
                                                       String query,
                                                       String createTime) {
        return queryAccessibleSpaces(client, query, createTime).stream()
                .map(space -> accessibleView(client, space))
                .collect(Collectors.toList());
    }

    public IPage<Map<String, Object>> queryAccessibleGsPage(
            HugeClient client, String query, String createTime,
            int pageNo, int pageSize) {
        return pageAndMap(queryAccessibleSpaces(client, query, createTime),
                          pageNo, pageSize,
                          space -> accessibleView(client, space));
    }

    private List<GraphSpace> queryAccessibleSpaces(HugeClient client,
                                                   String query,
                                                   String createTime) {
        String prefix = query == null ? "" : query;
        String after = createTime == null ? "" : createTime;
        List<GraphSpace> results = client.graphSpace()
                .listGraphSpace().stream()
                .map(client.graphSpace()::getGraphSpace)
                .filter(space -> space != null &&
                                 (space.getName().contains(prefix) ||
                                  space.getNickname() != null &&
                                  space.getNickname().contains(prefix)))
                .filter(space -> space.getCreateTime() == null ||
                                 space.getCreateTime().compareTo(after) > 0)
                .filter(space -> canCurrentUserAccess(client, space))
                .collect(Collectors.toList());
        Collections.sort(results, (a, b) -> new BuiltInFirst().compare(
                a.getName(), b.getName()));
        return results;
    }

    private Map<String, Object> accessibleView(HugeClient client,
                                               GraphSpace space) {
        GraphSpaceEntity entity = GraphSpaceEntity.fromGraphSpace(space);
        Map<String, Object> info = toView(entity);
        info.put("authed", true);
        info.put("default", false);
        return info;
    }

    private static boolean hasCurrentUserAccess(HugeClient client,
                                                String graphSpace) {
        if (!client.supportsDefaultRole()) {
            return client.auth().isSpaceMember(graphSpace);
        }
        if (client.auth().checkDefaultRole(graphSpace, "analyst")) {
            return true;
        }
        if (client.auth().checkDefaultRole(graphSpace, "observer")) {
            return true;
        }
        return client.auth().isSpaceMember(graphSpace);
    }

    private static boolean canCurrentUserAccess(HugeClient client,
                                                GraphSpace graphSpace) {
        return !graphSpace.isAuth() ||
               client.auth().isSuperAdmin() ||
               client.auth().isSpaceAdmin(graphSpace.getName()) ||
               hasCurrentUserAccess(client, graphSpace.getName());
    }

    public List<Map<String, Object>> queryAnonymousGs(HugeClient client,
                                                      String query,
                                                      String createTime) {
        return queryAnonymousSpaces(client, query, createTime).stream()
                .map(space -> anonymousView(client, space))
                .collect(Collectors.toList());
    }

    public List<String> listAnonymous(HugeClient client) {
        return queryAnonymousSpaces(client, "", "").stream()
                .map(GraphSpace::getName)
                .collect(Collectors.toList());
    }

    public List<String> listAccessible(HugeClient client) {
        return queryAccessibleSpaces(client, "", "").stream()
                .map(GraphSpace::getName)
                .collect(Collectors.toList());
    }

    public Map<String, Object> getAnonymous(HugeClient client,
                                            String graphSpace) {
        return anonymousView(client, requirePublicSpace(client, graphSpace));
    }

    public boolean isAuthForAnonymous(HugeClient client, String graphSpace) {
        return requirePublicSpace(client, graphSpace).isAuth();
    }

    public IPage<Map<String, Object>> queryAnonymousGsPage(
            HugeClient client, String query, String createTime,
            int pageNo, int pageSize) {
        List<GraphSpace> spaces =
                queryAnonymousSpaces(client, query, createTime);
        return pageAndMap(spaces, pageNo, pageSize,
                          space -> anonymousView(client, space));
    }

    static <S, T> IPage<T> pageAndMap(
            List<S> sourceRecords, int pageNo, int pageSize,
            Function<S, T> mapper) {
        int boundedSize = PageUtil.boundedSize(pageSize);
        if (pageSize == -1 && sourceRecords.size() > boundedSize) {
            throw new IllegalArgumentException(
                      "GraphSpace list exceeds the maximum all-record limit of " +
                      boundedSize);
        }
        IPage<S> source = PageUtil.page(sourceRecords, pageNo, pageSize);
        List<T> records = source.getRecords().stream()
                .map(mapper)
                .collect(Collectors.toList());
        Page<T> result =
                new Page<>(source.getCurrent(), source.getSize(),
                           sourceRecords.size(), true);
        result.setRecords(records);
        result.setOrders(Collections.emptyList());
        result.setPages(source.getPages());
        return result;
    }

    private List<GraphSpace> queryAnonymousSpaces(HugeClient client,
                                                  String query,
                                                  String createTime) {
        String prefix = query == null ? "" : query;
        String after = createTime == null ? "" : createTime;
        List<GraphSpace> results = client.graphSpace()
                .listGraphSpace().stream()
                .map(client.graphSpace()::getGraphSpace)
                .filter(space -> space != null &&
                                 (space.getName().contains(prefix) ||
                                  space.getNickname() != null &&
                                  space.getNickname().contains(prefix)))
                .filter(space -> space.getCreateTime() == null || space.getCreateTime().compareTo(after) > 0)
                .filter(space -> !space.isAuth())
                .collect(Collectors.toList());
        Collections.sort(results, (a, b) -> new BuiltInFirst().compare(
                a.getName(), b.getName()));
        return results;
    }

    private Map<String, Object> anonymousView(HugeClient client,
                                              GraphSpace space) {
        GraphSpaceEntity entity = GraphSpaceEntity.fromGraphSpace(space);
        Map<String, Object> info = toView(entity);
        info.put("authed", true);
        info.put("default", false);
        return info;
    }

    public GraphSpace requirePublicSpace(HugeClient client,
                                        String graphSpace) {
        GraphSpace space = graphSpaceOrUnavailable(client, graphSpace);
        if (space.isAuth()) {
            throw unavailableGraphSpace();
        }
        return space;
    }

    private static GraphSpace graphSpaceOrUnavailable(HugeClient client,
                                                      String graphSpace) {
        GraphSpace space;
        try {
            space = client.graphSpace().getGraphSpace(graphSpace);
        } catch (ServerException e) {
            if (e.status() == 400 || e.status() == 401 ||
                e.status() == 403 || e.status() == 404) {
                throw unavailableGraphSpace();
            }
            throw e;
        }
        if (space == null) {
            throw unavailableGraphSpace();
        }
        return space;
    }

    private static ExternalException unavailableGraphSpace() {
        return new ExternalException(HttpStatus.NOT_FOUND.value(),
                                     "GraphSpace is unavailable");
    }

    public Map<String, Object> toView(GraphSpaceEntity entity) {
        Map<String, Object> info = HubbleUtil.uncheckedCast(
                JsonUtil.fromJson(JsonUtil.toJson(entity), Map.class));
        removeSensitiveFields(info);
        return info;
    }

    private static void removeSensitiveFields(Map<String, Object> info) {
        info.keySet().removeIf(key -> {
            String normalized = key.replace("_", "")
                                   .toLowerCase(Locale.ROOT);
            return "dpusername".equals(normalized) ||
                   "dppassword".equals(normalized) ||
                   "configs".equals(normalized);
        });
    }

    /**
     * 统计指定图空间下的顶点总数和边总数
     * @param client
     * @param graphSpace
     * @return
     */
    public Map<String, Object> evCount(HugeClient client, String graphSpace) {
        Long vertexTotal = 0L;
        Long edgeTotal = 0L;
        Map<String, Object> statisticTotal = new HashMap<>();
        client.assignGraph(graphSpace, "");
        Set<String> graphs = graphsService.listGraphNames(client, graphSpace, "");
        String statisticDate = null;
        boolean statisticDateInitialized = false;
        for (String graph : graphs) {
            Map<String, Object> graphEvCount =
                    graphsService.evCount(client, graphSpace, graph);

            String graphStatisticDate = (String) graphEvCount.get("date");
            if (!statisticDateInitialized) {
                statisticDate = graphStatisticDate;
                statisticDateInitialized = true;
            } else if (!java.util.Objects.equals(statisticDate,
                                                  graphStatisticDate)) {
                statisticDate = null;
            }

            Number vertexCount = (Number) graphEvCount.get("vertex");
            Number edgeCount = (Number) graphEvCount.get("edge");
            vertexTotal = addAvailableCount(vertexTotal, vertexCount);
            edgeTotal = addAvailableCount(edgeTotal, edgeCount);
        }
        if (graphs.isEmpty()) {
            statisticDate = HubbleUtil.dateFormatDay(HubbleUtil.nowDate());
        }
        statisticTotal.put("date", statisticDate == null ? null :
                                   HubbleUtil.dateFormatDay(statisticDate));
        statisticTotal.put("vertex", vertexTotal);
        statisticTotal.put("edge", edgeTotal);
        return statisticTotal;
    }

    private static Long addAvailableCount(Long total, Number count) {
        if (total == null || count == null) {
            return null;
        }
        return Math.addExact(total, count.longValue());
    }

    /**
     * 统计指定图空间下的edgeLabel总数和vertexLabel边总数
     * @param client
     * @param graphSpace
     * @return
     */
    private Map<String, Object> elAndVlCount(HugeClient client,
                                             String graphSpace) {
        Map<String, Object> result = new HashMap<>();
        Set<String> graphs =
                graphsService.listGraphNames(client, graphSpace, "");
        long vlCount = 0L;
        long elCount = 0L;
        for (String graph : graphs) {
            client.assignGraph(graphSpace, graph);
            vlCount += client.schema().getVertexLabels().size();
            elCount += client.schema().getEdgeLabels().size();
        }

        result.put("vertexlabel", vlCount);
        result.put("edgelabel", elCount);
        return result;
    }

    /**
     * 前一天的执行任务数
     *
     * @param client
     * @param graphSpace
     * @return
     */
    private Map<String, Object> preDayTaskCount(HugeClient client,
                                                String graphSpace) {
        LOG.info("Task count in [{}]", graphSpace);
        LocalDate lastDay = LocalDate.now(HubbleUtil.TIME_ZONE).minusDays(1);
        long start = lastDay.atStartOfDay().toInstant(HubbleUtil.TIME_ZONE).toEpochMilli();
        long end = lastDay.plusDays(1).atStartOfDay().toInstant(HubbleUtil.TIME_ZONE).toEpochMilli();

        Map<String, Object> result = new HashMap<>();
        Set<String> graphs =
                graphsService.listGraphNames(client, graphSpace, "");
        long preDayTaskCount = 0L;
        for (String graph : graphs) {
            client.assignGraph(graphSpace, graph);
            String page = "";
            while (page != null) {
                TasksWithPage pageTask =
                        client.task().list(null, page, 1000);
                for (Task task : pageTask.tasks()) {
                    if (task.createTime() >= start && task.createTime() < end) {
                        preDayTaskCount += 1;
                    }
                }
                page = pageTask.page();
            }
        }
        result.put("task", preDayTaskCount);
        return result;
    }

    public boolean isAuth(HugeClient client, String graphSpace) {
        GraphSpace space = getWithoutAdmins(client, graphSpace);

        return space.isAuth();
    }

    public boolean isAuthForAccessible(HugeClient client,
                                       String graphSpace) {
        return requireAccessibleSpace(client, graphSpace).isAuth();
    }

    public List<String> listAll(HugeClient client) {
        List<String> result = client.graphSpace().listGraphSpace().stream()
                                    .collect(Collectors.toList());
        Collections.sort(result, (a, b) -> new BuiltInFirst().compare(a, b));
        return result;
    }

    public GraphSpace getWithoutAdmins(HugeClient authClient,
                                       String graphspace) {
        GraphSpace space = authClient.graphSpace().getGraphSpace(graphspace);
        if (space == null) {
            throw new InternalException("graphspace.get.{} Not Exits",
                                        graphspace);
        }

        return space;
    }

    public GraphSpaceEntity getWithAdmins(HugeClient authClient, String graphspace) {
        GraphSpace space = authClient.graphSpace().getGraphSpace(graphspace);
        if (space == null) {
            throw new InternalException("graphspace.get.{} Not Exits",
                                        graphspace);
        }
        return this.withAdmins(authClient, space);
    }

    public GraphSpaceEntity getAccessibleWithAdmins(HugeClient client,
                                                    String graphSpace) {
        return this.withAdmins(client, requireAccessibleSpace(client,
                                                              graphSpace));
    }

    private GraphSpaceEntity withAdmins(HugeClient client,
                                        GraphSpace graphSpace) {
        GraphSpaceEntity entity = GraphSpaceEntity.fromGraphSpace(graphSpace);
        if (client.auth().isSuperAdmin()) {
            String name = graphSpace.getName();
            entity.graphspaceAdmin =
                    userService.listGraphSpaceAdmin(client, name);
        }
        return entity;
    }

    public GraphSpace requireAccessibleSpace(HugeClient client,
                                             String graphSpace) {
        GraphSpace space = graphSpaceOrUnavailable(client, graphSpace);
        if (!canCurrentUserAccess(client, space)) {
            throw unavailableGraphSpace();
        }
        return space;
    }

    public void delete(HugeClient authClient, String graphspace) {
        authClient.graphSpace()
                  .deleteGraphSpace(graphspace);
    }

    public Object create(HugeClient authClient, GraphSpace graphSpace) {
        return authClient.graphSpace().createGraphSpace(graphSpace);
    }

    public GraphSpace update(HugeClient authClient, GraphSpace graphSpace) {
        return authClient.graphSpace().updateGraphSpace(graphSpace);
    }

    public List<String> initBuiltIn(HugeClient client) {
        String space = Constant.BUILT_IN;
        boolean createSpace = !client.graphSpace().listGraphSpace().contains(space);
        if (createSpace) {
            GraphSpace builtIn = new GraphSpace(space);
            builtIn.setNickname("内置案例");
            builtIn.setDescription("内置案例");
            builtIn.setMaxGraphNumber(100);
            builtIn.setCpuLimit(1000);
            builtIn.setStorageLimit(1000);
            builtIn.setMemoryLimit(1024);
            builtIn.setOlapNamespace("built_in");
            builtIn.setOltpNamespace("built_in");
            client.graphSpace().createGraphSpace(builtIn);
        }

        client.assignGraph(space, null);
        SchemaTemplateManager templates = client.schemaTemplateManager();
        List<String> existing = templates.listSchemTemplate();
        if (!createSpace) {
            // Existing spaces can have other template writers. Server lacks atomic create-if-absent.
            return List.of("hlm", "covid19").stream()
                       .filter(name -> !existing.contains(name))
                       .toList();
        }
        if (!existing.contains("hlm")) {
            templates.createSchemaTemplate(new SchemaTemplate("hlm", GremlinUtil.GREMLIN_HLM_SCHEMA));
        }
        if (!existing.contains("covid19")) {
            templates.createSchemaTemplate(new SchemaTemplate("covid19", GremlinUtil.GREMLIN_COVID19_SCHEMA));
        }
        return List.of();
    }

    private class BuiltInFirst implements Comparator<String> {
        @Override
        public int compare(String o1, String o2) {
            if (Constant.BUILT_IN.equals(o2)) {
                return 1;
            } else if (Constant.BUILT_IN.equals(o1)) {
                return -1;
            }
            return o1.compareTo(o2);
        }
    }
}
