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

import org.apache.hugegraph.entity.query.ApplicationInfo;
import org.apache.ibatis.annotations.Options;
import org.apache.ibatis.annotations.Param;
import org.apache.ibatis.annotations.Select;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;

public interface ApplicationInfoMapper extends BaseMapper<ApplicationInfo> {

    @Select(value = {
        "<script>",
        "SELECT * FROM FINAL TABLE (",
        "    MERGE INTO app_info (graph_name, app_name, app_type, count_query, distribution_query",
        "    <if test='descriptionPresent'>, description</if>",
        "    ) KEY (graph_name, app_name, app_type)",
        "    VALUES (#{app.graphName}, #{app.appName}, #{app.appType}, #{app.countQuery}, #{app.distributionQuery}",
        "    <if test='descriptionPresent'>, #{app.description,jdbcType=VARCHAR}</if>",
        "    )",
        ")",
        "</script>"
    }, affectData = true)
    @Options(flushCache = Options.FlushCachePolicy.TRUE, useCache = false)
    ApplicationInfo insertOrUpdateAppInfo(@Param("app") ApplicationInfo appInfo,
                                          @Param("descriptionPresent") boolean descriptionPresent);

    @Select("SELECT * FROM `app_info` WHERE graph_name = #{graphName}")
    List<ApplicationInfo> queryByGraph(@Param("graphName") String graphName);

    @Select("SELECT * FROM `app_info` WHERE graph_name = #{graphName} AND " +
            "app_name = #{appName} AND app_type = #{appType}")
    List<ApplicationInfo> query(@Param("graphName") String graphName,
                                @Param("appName") String appName,
                                @Param("appType") String appType);
}
