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

import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;
import org.springframework.stereotype.Component;

import org.apache.hugegraph.entity.query.GremlinCollection;
import org.apache.hugegraph.util.SQLUtil;
import com.baomidou.mybatisplus.core.mapper.BaseMapper;
import com.baomidou.mybatisplus.core.metadata.IPage;

@Mapper
@Component
public interface GremlinCollectionMapper extends BaseMapper<GremlinCollection> {

    String MATCH_NAME = "`name` LIKE #{pattern}" + SQLUtil.LIKE_ESCAPE_CLAUSE;
    String MATCH_CONTENT = "`content` LIKE #{pattern}" + SQLUtil.LIKE_ESCAPE_CLAUSE;

    @Select("SELECT *, " +
            "(CASE WHEN " + MATCH_NAME + " AND " + MATCH_CONTENT + " THEN 0 " +
            "      WHEN " + MATCH_NAME + " THEN 1 " +
            "      WHEN " + MATCH_CONTENT + " THEN 2 " +
            "END) as relation_sort " +
            "FROM `gremlin_collection` " +
            "WHERE `graphspace` = #{graphspace} AND " +
            "`graph` = #{graph} AND `type` = #{type} AND " +
            "(" + MATCH_NAME + " OR " + MATCH_CONTENT + ") " +
            "ORDER BY relation_sort ASC, `create_time` DESC")
    IPage<GremlinCollection> selectByContentInPage(IPage<GremlinCollection> page,
                                                   @Param("graphspace") String graphSpace,
                                                   @Param("graph") String graph,
                                                   @Param("pattern") String pattern,
                                                   @Param("type") String type);
}
