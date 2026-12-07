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

package org.apache.hugegraph.mapper.query;

import java.util.List;

import org.apache.ibatis.annotations.Delete;
import org.apache.ibatis.annotations.Insert;
import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;
import org.springframework.stereotype.Component;

import org.apache.hugegraph.entity.query.ExecuteHistory;
import com.baomidou.mybatisplus.core.mapper.BaseMapper;

@Mapper
@Component
public interface ExecuteHistoryMapper extends BaseMapper<ExecuteHistory> {

    // 单条 DELETE 最多删除 500 条记录，避免长时间持有行锁
    int DELETE_BATCH_SIZE = 500;

    // A submission with no recorded task ID has an unknown outcome.
    String ELIGIBLE_FOR_RETENTION = " AND CASE WHEN `execute_type` IN (#{gremlinAsync}, #{cypherAsync})" +
                                    " AND `execute_status` = #{submitting}" +
                                    " AND COALESCE(`async_id`, #{noTaskId}) <= #{noTaskId}" +
                                    " THEN FALSE ELSE TRUE END";

    // 查询所有出现过的 (graphspace, graph) 组合
    @Select("SELECT `graphspace`, `graph` FROM `execute_history` " +
            "GROUP BY `graphspace`, `graph`")
    List<ExecuteHistory> findScopes();

    // Create the guard on first use and hold the graph's row lock until commit.
    @Insert("MERGE INTO `execute_history_delete_scope` (`graphspace`, `graph`) " +
            "KEY (`graphspace`, `graph`) VALUES (#{graphspace}, #{graph})")
    void lockDeleteScope(@Param("graphspace") String graphspace,
                         @Param("graph") String graph);

    // Count and choose candidates in the same statement that deletes them.
    @Delete("DELETE FROM `execute_history` WHERE `id` IN (" +
            "  SELECT `id` FROM `execute_history` " +
            "  WHERE `graphspace` = #{graphspace} AND `graph` = #{graph}" +
            ELIGIBLE_FOR_RETENTION +
            "  ORDER BY `create_time` ASC, `id` ASC " +
            "  LIMIT LEAST(#{batchSize}, GREATEST((" +
            "    SELECT COUNT(*) FROM `execute_history` " +
            "    WHERE `graphspace` = #{graphspace} AND `graph` = #{graph}" +
            ELIGIBLE_FOR_RETENTION +
            "  ) - #{limit}, 0))" +
            ")")
    int deleteScopeBatch(@Param("graphspace") String graphspace,
                         @Param("graph") String graph,
                         @Param("limit") int limit,
                         @Param("batchSize") int batchSize,
                         @Param("gremlinAsync") byte gremlinAsync,
                         @Param("cypherAsync") byte cypherAsync,
                         @Param("submitting") byte submitting,
                         @Param("noTaskId") long noTaskId);
}
